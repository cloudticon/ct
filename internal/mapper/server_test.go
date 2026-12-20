package mapper_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudticon/ct/internal/mapper"
	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawResponse keeps the result undecoded so tests can compare bytes.
type rawResponse struct {
	ID     json.RawMessage       `json:"id"`
	Result json.RawMessage       `json:"result"`
	Error  *mapper.ResponseError `json:"error"`
}

type client struct {
	t      *testing.T
	in     *io.PipeWriter
	out    *bufio.Reader
	nextID int
	done   chan error
	stamp  string

	closeOnce sync.Once
	drain     func()
	err       error
}

// startServer runs Serve over pipes. Closing the client's input ends it.
func startServer(t *testing.T, opts mapper.Options) *client {
	t.Helper()
	if opts.StampPath == "" {
		opts.StampPath = filepath.Join(t.TempDir(), "ct-content-mapper.stamp")
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{t: t, in: inW, out: bufio.NewReader(outR), done: make(chan error, 1), stamp: opts.StampPath}
	go func() {
		err := mapper.Serve(context.Background(), inR, outW, opts)
		outW.Close()
		c.done <- err
	}()
	c.drain = func() { go io.Copy(io.Discard, outR) } // let a pending write finish
	t.Cleanup(func() { c.close() })
	return c
}

// close ends the client's input and waits (bounded) for Serve to return,
// once; it returns Serve's error.
func (c *client) close() error {
	c.closeOnce.Do(func() {
		c.in.Close()
		c.drain()
		select {
		case c.err = <-c.done:
		case <-time.After(10 * time.Second):
			c.t.Error("Serve did not return after its input closed")
		}
	})
	return c.err
}

func (c *client) send(v any) {
	c.t.Helper()
	require.NoError(c.t, mapper.WriteMessage(c.in, v))
}

func (c *client) read() rawResponse {
	c.t.Helper()
	body, err := mapper.ReadMessage(c.out)
	require.NoError(c.t, err)
	var r rawResponse
	require.NoError(c.t, json.Unmarshal(body, &r))
	return r
}

func (c *client) call(method string, params any) rawResponse {
	c.t.Helper()
	c.nextID++
	id := json.RawMessage(strconv.Quote("api" + strconv.Itoa(c.nextID)))
	p, err := json.Marshal(params)
	require.NoError(c.t, err)
	c.send(mapper.Request{JSONRPC: "2.0", ID: id, Method: method, Params: p})
	r := c.read()
	require.Equal(c.t, string(id), string(r.ID))
	return r
}

func (c *client) open(handle string) mapper.OpenProjectResult {
	c.t.Helper()
	r := c.call("openProject", mapper.OpenProjectParams{ConfigFileName: "/inferred", ProjectHandle: handle, CompilerOptions: json.RawMessage("{}")})
	require.Nil(c.t, r.Error)
	var res mapper.OpenProjectResult
	require.NoError(c.t, json.Unmarshal(r.Result, &res))
	return res
}

func (c *client) transformRaw(file, content string) json.RawMessage {
	c.t.Helper()
	r := c.call("transform", mapper.TransformParams{FileName: file, Content: content, ProjectHandle: "p1"})
	require.Nil(c.t, r.Error)
	return r.Result
}

func (c *client) transform(file, content string) mapper.TransformResult {
	c.t.Helper()
	var res mapper.TransformResult
	require.NoError(c.t, json.Unmarshal(c.transformRaw(file, content), &res))
	return res
}

func modTime(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.ModTime()
}

// waitStampAfter polls (bounded) until the stamp's mtime is after since.
func waitStampAfter(t *testing.T, stamp string, since time.Time) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if info, err := os.Stat(stamp); err == nil && info.ModTime().After(since) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("stamp %s was not touched", stamp)
}

func TestServer_InitializeAndTransformIdentity(t *testing.T) {
	c, _ := newCache(t)
	cl := startServer(t, mapper.Options{Cache: c})

	r := cl.call("initialize", mapper.InitializeParams{PositionEncodings: []string{"utf-16", "utf-8"}})
	require.Nil(t, r.Error)
	assert.JSONEq(t, `{"positionEncoding":"utf-8","diagnosticSource":"ct"}`, string(r.Result))

	dir := newProject(t)
	file := filepath.Join(dir, "main.ct")
	content := "const x = Values.image;\n"
	res := cl.transform(file, content)

	c2, _ := newCache(t)
	p, err := mapper.LoadProject(dir, c2)
	require.NoError(t, err)
	prelude, err := mapper.Prelude(file, p)
	require.NoError(t, err)

	assert.Equal(t, prelude+content, res.Text)
	assert.Equal(t, ".ts", res.Extension)
	assert.Equal(t, [][]int{{len(prelude), len(content), 0, len(content), mapper.SpanVerbatim}}, res.Mappings)
	assert.Empty(t, res.Diagnostics)
}

func TestServer_MissingPackageDownloadsAndTouchesStamp(t *testing.T) {
	c, _ := newCache(t)
	release := make(chan struct{})
	started := make(chan string, 10)
	cl := startServer(t, mapper.Options{Cache: c, Fetch: func(p *mapper.Project, url string) error {
		started <- url
		<-release
		return p.Download(url)
	}})
	cl.open("p1")
	before := modTime(t, cl.stamp)

	dir := newProject(t)
	file := filepath.Join(dir, "main.ct")
	content := "// zażółć\nimport { v } from \"" + pkgURL + "\";\n"
	start := strings.Index(content, pkgURL)

	res := cl.transform(file, content)
	require.Len(t, res.Diagnostics, 1)
	assert.Equal(t, mapper.Diagnostic{
		MessageText: "downloading github.com/o/r@v1\u2026",
		Start:       start, Length: len(pkgURL), Code: 99001,
	}, res.Diagnostics[0])
	assert.Equal(t, pkgURL, <-started)

	// A second transform while the download runs joins it.
	res = cl.transform(file, content)
	require.Len(t, res.Diagnostics, 1)
	assert.Equal(t, 99001, res.Diagnostics[0].Code)

	close(release)
	waitStampAfter(t, cl.stamp, before)

	res = cl.transform(file, content)
	assert.Empty(t, res.Diagnostics)
	want := filepath.ToSlash(filepath.Join(c.Dir, "github.com", "o", "r@v1", "index"))
	assert.Contains(t, res.Text, `from "`+want+`";`)
	var alias []int
	for _, m := range res.Mappings {
		if m[4] == mapper.SpanAlias {
			alias = m
		}
	}
	require.NotNil(t, alias, "an Alias mapping over the specifier")
	assert.Equal(t, []int{start, len(pkgURL)}, alias[2:4])
	assert.Equal(t, want, res.Text[alias[0]:alias[0]+alias[1]])
	assert.Empty(t, started, "one download per package")
}

// fakeClock is Options.Now for tests; safe to advance from the test goroutine.
type fakeClock struct{ ns atomic.Int64 }

func newFakeClock() *fakeClock {
	c := &fakeClock{}
	c.ns.Store(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func (c *fakeClock) Now() time.Time          { return time.Unix(0, c.ns.Load()) }
func (c *fakeClock) Advance(d time.Duration) { c.ns.Add(int64(d)) }

func TestServer_FetchErrorReported(t *testing.T) {
	c, _ := newCache(t)
	clock := newFakeClock()
	started := make(chan struct{}, 10)
	proceed := make(chan struct{})
	cl := startServer(t, mapper.Options{Cache: c, Now: clock.Now, Fetch: func(*mapper.Project, string) error {
		started <- struct{}{}
		<-proceed
		return errors.New("boom")
	}})
	cl.open("p1")

	dir := newProject(t)
	values := filepath.Join(dir, "values.json")
	writeFile(t, values, `{"a": 1}`)
	file := filepath.Join(dir, "main.ct")
	content := "import \"" + pkgURL + "\";\n"
	start := strings.Index(content, pkgURL)
	want := mapper.Diagnostic{MessageText: "cannot download github.com/o/r@v1: boom", Start: start, Length: len(pkgURL), Code: 99002}

	// fail runs one download attempt to its failure and its stamp touch.
	fail := func(msg string) {
		t.Helper()
		res := cl.transform(file, content)
		require.Len(t, res.Diagnostics, 1)
		assert.Equal(t, 99001, res.Diagnostics[0].Code, msg)
		<-started
		before := modTime(t, cl.stamp)
		proceed <- struct{}{}
		waitStampAfter(t, cl.stamp, before)
	}
	// kept checks that reopening (twice, as for two projects) neither
	// retries nor touches the stamp.
	kept := func(msg string) {
		t.Helper()
		cl.open("p1")
		cl.open("p2")
		touched := modTime(t, cl.stamp)
		res := cl.transform(file, content)
		assert.Equal(t, []mapper.Diagnostic{want}, res.Diagnostics, msg)
		res = cl.transform(file, content)
		assert.Equal(t, []mapper.Diagnostic{want}, res.Diagnostics, msg)
		assert.Equal(t, touched, modTime(t, cl.stamp), "no new stamp touch: "+msg)
		assert.Empty(t, started, "no second download: "+msg)
	}

	fail("first attempt")
	kept("the reopens caused by the failure's own touch do not retry")

	writeFile(t, values, `{"a": 2}`)
	cl.open("p1")
	fail("a values change retries once")
	kept("after the retry failed")

	clock.Advance(4 * time.Minute)
	kept("before five minutes")
	clock.Advance(time.Minute)
	cl.open("p1")
	fail("five minutes later openProject retries once")
	kept("after the late retry failed")
}

func TestServer_UnresolvedDownloadDoesNotLoop(t *testing.T) {
	c, _ := newCache(t)
	clock := newFakeClock()
	started := make(chan struct{}, 10)
	cl := startServer(t, mapper.Options{Cache: c, Now: clock.Now, Fetch: func(*mapper.Project, string) error {
		started <- struct{}{}
		return nil // claims success but installs nothing
	}})
	cl.open("p1")
	file := filepath.Join(newProject(t), "main.ct")
	content := "import \"" + pkgURL + "\";\n"

	before := modTime(t, cl.stamp)
	cl.transform(file, content)
	<-started
	waitStampAfter(t, cl.stamp, before)

	cl.open("p1")
	cl.open("p2")
	touched := modTime(t, cl.stamp)
	res := cl.transform(file, content)
	require.Len(t, res.Diagnostics, 1)
	assert.Equal(t, 99002, res.Diagnostics[0].Code)
	assert.Equal(t, touched, modTime(t, cl.stamp), "no new stamp touch")
	assert.Empty(t, started, "no second download")

	clock.Advance(5 * time.Minute)
	cl.open("p1")
	res = cl.transform(file, content)
	require.Len(t, res.Diagnostics, 1)
	assert.Equal(t, 99001, res.Diagnostics[0].Code, "retried after five minutes")
	<-started
}

func TestServer_InvalidProjectDoesNotFetch(t *testing.T) {
	c, _ := newCache(t)
	started := make(chan struct{}, 10)
	cl := startServer(t, mapper.Options{Cache: c, Fetch: func(*mapper.Project, string) error {
		started <- struct{}{}
		return nil
	}})
	dir := newProject(t)
	writeFile(t, filepath.Join(dir, "ct.lock"), "{")
	res := cl.transform(filepath.Join(dir, "main.ct"), "import \""+pkgURL+"\";\n")
	require.Len(t, res.Diagnostics, 1)
	assert.Equal(t, 99003, res.Diagnostics[0].Code, "only the project error is reported")
	cl.open("p1")
	assert.Empty(t, started, "no download for a project that cannot load")
}

func TestServer_DownloadedButUnresolved(t *testing.T) {
	c, _ := newCache(t)
	var calls atomic.Int32
	cl := startServer(t, mapper.Options{Cache: c, Fetch: func(*mapper.Project, string) error {
		calls.Add(1)
		return nil // claims success but installs nothing
	}})
	dir := newProject(t)
	file := filepath.Join(dir, "main.ct")
	content := "import \"" + pkgURL + "\";\n"

	cl.open("p1")
	before := modTime(t, cl.stamp)
	cl.transform(file, content)
	waitStampAfter(t, cl.stamp, before)
	res := cl.transform(file, content)
	require.Len(t, res.Diagnostics, 1)
	assert.Equal(t, 99002, res.Diagnostics[0].Code)
	assert.Equal(t, "github.com/o/r@v1 was downloaded but cannot be resolved", res.Diagnostics[0].MessageText)
	assert.Equal(t, int32(1), calls.Load())
}

func TestServer_ValuesFileChangeChangesIdentity(t *testing.T) {
	c, _ := newCache(t)
	cl := startServer(t, mapper.Options{Cache: c})
	dir := newProject(t)
	values := filepath.Join(dir, "values.json")
	writeFile(t, values, `{"image": "nginx"}`)
	writeFile(t, filepath.Join(dir, ".env"), "A=1\n")

	first := cl.open("p1")
	assert.Equal(t, []string{cl.stamp}, first.WatchedFiles)
	assert.Len(t, first.ConfigIdentity, 64)
	assert.Equal(t, first, cl.open("p1"), "identity is stable")

	before := modTime(t, cl.stamp)
	res := cl.transform(filepath.Join(dir, "main.ct"), "Values.image;\n")
	assert.Contains(t, res.Text, "image: string;")
	assert.True(t, modTime(t, cl.stamp).After(before), "a bigger watched set touches the stamp")

	second := cl.open("p2")
	want := []string{cl.stamp, filepath.Join(dir, ".env"), values}
	assert.ElementsMatch(t, want, second.WatchedFiles)
	assert.True(t, sortedStrings(second.WatchedFiles), "watchedFiles sorted")
	assert.NotEqual(t, first.ConfigIdentity, second.ConfigIdentity)

	writeFile(t, values, `{"image": "nginx", "replicas": 2}`)
	third := cl.open("p2")
	assert.Equal(t, second.WatchedFiles, third.WatchedFiles)
	assert.NotEqual(t, second.ConfigIdentity, third.ConfigIdentity)

	res = cl.transform(filepath.Join(dir, "main.ct"), "Values.replicas;\n")
	assert.Contains(t, res.Text, "replicas: number;", "openProject reloads the project")

	// The watched set is server-global: it survives closeProject.
	r := cl.call("closeProject", mapper.CloseProjectParams{ProjectHandle: "p2"})
	require.Nil(t, r.Error)
	assert.Equal(t, "null", string(r.Result))
	assert.Equal(t, third, cl.open("p3"))
}

func sortedStrings(s []string) bool {
	for i := 1; i < len(s); i++ {
		if s[i-1] > s[i] {
			return false
		}
	}
	return true
}

func TestServer_Deterministic(t *testing.T) {
	c, _ := newCache(t)
	_, err := c.Resolve(pkgURL)
	require.NoError(t, err)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	// The download of the missing package stays running: same state for both calls.
	cl := startServer(t, mapper.Options{Cache: c, Fetch: func(*mapper.Project, string) error { <-block; return nil }})
	dir := newProject(t)
	writeFile(t, filepath.Join(dir, "values.yaml"), "b: 1\na: x\nnested:\n  z: true\n  y: [1, 2]\n")
	writeFile(t, filepath.Join(dir, "lib.ct"), "export const l = 1;\n")
	file := filepath.Join(dir, "main.ct")
	content := "import { v } from \"" + pkgURL + "\";\nimport { l } from \"./lib\";\nimport \"https://github.com/o/missing@v2\";\n"

	first := cl.transformRaw(file, content)
	second := cl.transformRaw(file, content)
	assert.Equal(t, string(first), string(second))
}

func TestServer_InvalidValuesFallsBackWithDiagnostic(t *testing.T) {
	c, _ := newCache(t)
	cl := startServer(t, mapper.Options{Cache: c})
	dir := newProject(t)
	values := filepath.Join(dir, "values.json")
	writeFile(t, values, "{")
	file := filepath.Join(dir, "main.ct")

	res := cl.transform(file, "Values.x;\n")
	prelude, err := mapper.Prelude(file, nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(res.Text, prelude), res.Text)
	require.Len(t, res.Diagnostics, 1)
	d := res.Diagnostics[0]
	assert.Equal(t, 99003, d.Code)
	assert.True(t, strings.HasPrefix(d.MessageText, values+": "), d.MessageText)
	assert.Equal(t, 0, d.Start)
	assert.Equal(t, 0, d.Length)
}

func TestServer_DevCtGetsResourceNames(t *testing.T) {
	c, _ := newCache(t)
	var mu sync.Mutex
	var asked []string
	cl := startServer(t, mapper.Options{Cache: c, RenderNames: func(dir string, _ func(string) (string, error)) []string {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, dir)
		return []string{"api", "web"}
	}})
	dir := newProject(t)
	writeFile(t, filepath.Join(dir, "dev.ct"), "")
	values := filepath.Join(dir, "values.json")
	writeFile(t, values, `{"a": 1}`)
	renders := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(asked)
	}

	main := cl.transform(filepath.Join(dir, "main.ct"), "")
	assert.NotContains(t, main.Text, "CtResource")
	dev := cl.transform(filepath.Join(dir, "dev.ct"), "dev({});\n")
	assert.Contains(t, dev.Text, `type CtResource = "api" | "web";`)
	cl.transform(filepath.Join(dir, "dev.ct"), "dev({});\n")
	assert.Equal(t, 1, renders(), "once per loaded project")

	// Reopening for a stamp touch alone does not render again.
	cl.open("p1")
	cl.open("p2")
	dev = cl.transform(filepath.Join(dir, "dev.ct"), "dev({});\n")
	assert.Contains(t, dev.Text, `type CtResource = "api" | "web";`)
	assert.Equal(t, 1, renders(), "names reused while the configuration is unchanged")

	writeFile(t, values, `{"a": 2}`)
	cl.open("p1")
	cl.transform(filepath.Join(dir, "dev.ct"), "dev({});\n")
	assert.Equal(t, 2, renders(), "a values change renders again")

	writeFile(t, filepath.Join(dir, "main.ct"), "// changed\n")
	cl.open("p1")
	cl.transform(filepath.Join(dir, "dev.ct"), "dev({});\n")
	assert.Equal(t, 3, renders(), "a main.ct change renders again")
	mu.Lock()
	assert.Equal(t, []string{dir, dir, dir}, asked)
	mu.Unlock()
}

func TestServer_RenderNamesNeverDownloadsInTransform(t *testing.T) {
	c, _ := newCache(t)
	started := make(chan string, 10)
	block := make(chan struct{})
	var renders atomic.Int32
	var resolveErr atomic.Value
	cl := startServer(t, mapper.Options{
		Cache: c,
		// A download that never ends: a transform waiting for it hangs.
		Fetch: func(_ *mapper.Project, url string) error {
			started <- url
			<-block
			return errors.New("stopped")
		},
		RenderNames: func(_ string, resolve func(string) (string, error)) []string {
			renders.Add(1)
			if _, err := resolve(pkgURL); err != nil {
				resolveErr.Store(err.Error())
				return nil
			}
			return []string{"web"}
		},
	})
	t.Cleanup(func() { close(block) })
	dir := newProject(t)
	devFile := filepath.Join(dir, "dev.ct")
	writeFile(t, devFile, "")

	// transform fails the test instead of hanging when the server waits.
	transform := func() mapper.TransformResult {
		t.Helper()
		done := make(chan mapper.TransformResult, 1)
		go func() { done <- cl.transform(devFile, "dev({});\n") }()
		select {
		case res := <-done:
			return res
		case <-time.After(10 * time.Second):
			t.Fatal("transform waited for a download")
			return mapper.TransformResult{}
		}
	}

	res := transform()
	assert.NotContains(t, res.Text, "type CtResource = \"web\"")
	assert.NotNil(t, resolveErr.Load(), "a package missing offline is an error, not a download")
	select {
	case url := <-started:
		assert.Equal(t, pkgURL, url, "the missing package downloads in the background")
	case <-time.After(10 * time.Second):
		t.Fatal("no background download for the missing package")
	}

	// Names that missed a package are not kept: the next open renders again,
	// and the running download is joined, not started twice.
	cl.open("p1")
	transform()
	assert.Equal(t, int32(2), renders.Load())
	assert.Empty(t, started, "one download per package")
}

func TestServer_PackageFileResolvesThroughOwningProjectLock(t *testing.T) {
	// Package a imports package b at @master; the project pins both.
	const (
		aURL = "https://github.com/o/a@v1"
		bURL = "https://github.com/o/b@master"
	)
	var mu sync.Mutex
	var fetched []string
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		mu.Lock()
		fetched = append(fetched, ref.Repo+"@"+commit)
		mu.Unlock()
		content := "export const b = 1;\n"
		if ref.Repo == "a" {
			content = "import { b } from \"github.com/o/b@master\";\nexport const a = b;\n"
		}
		if commit == "" {
			commit = commitC
		}
		return commit, os.WriteFile(filepath.Join(dir, "index.ct"), []byte(content), 0o644)
	}}
	dir := newProject(t)
	lf := &lock.File{CT: "v1"}
	pkgDirs := map[string]string{}
	for _, url := range []string{aURL, bURL} {
		pkgDir, commit, err := c.Fetch(url)
		require.NoError(t, err)
		hash, err := lock.HashDir(pkgDir)
		require.NoError(t, err)
		lf.Packages = append(lf.Packages, lock.Package{URL: url, Commit: commit, Hash: hash})
		pkgDirs[url] = pkgDir
	}
	require.NoError(t, lf.Write(dir))
	// b@master is cached, b's pinned commit is not.
	require.NoError(t, os.RemoveAll(pkgDirs[bURL]))
	masterDir, err := c.Resolve(bURL)
	require.NoError(t, err)
	mu.Lock()
	fetched = nil
	mu.Unlock()

	var fetchedFor []string
	cl := startServer(t, mapper.Options{Cache: c, Fetch: func(p *mapper.Project, url string) error {
		mu.Lock()
		if p == nil {
			fetchedFor = append(fetchedFor, "<none> "+url)
		} else {
			fetchedFor = append(fetchedFor, p.Dir+" "+url)
		}
		mu.Unlock()
		if p == nil {
			return errors.New("no project")
		}
		return p.Download(url)
	}})
	cl.open("p1")

	res := cl.transform(filepath.Join(dir, "main.ct"), "import { a } from \"github.com/o/a@v1\";\n")
	require.Empty(t, res.Diagnostics)

	aFile := filepath.Join(pkgDirs[aURL], "index.ct")
	aContent := "import { b } from \"github.com/o/b@master\";\nexport const a = b;\n"
	before := modTime(t, cl.stamp)
	res = cl.transform(aFile, aContent)
	require.Len(t, res.Diagnostics, 1, res.Text)
	assert.Equal(t, 99001, res.Diagnostics[0].Code)
	assert.NotContains(t, res.Text, filepath.ToSlash(masterDir))
	waitStampAfter(t, cl.stamp, before)

	res = cl.transform(aFile, aContent)
	assert.Empty(t, res.Diagnostics)
	assert.Contains(t, res.Text, `from "`+filepath.ToSlash(filepath.Join(pkgDirs[bURL], "index.ct"))+`";`)
	assert.Contains(t, res.Text, "declare const Values: Readonly<Record<string, unknown>>;", "a package file does not see the project's values")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{dir + " " + bURL}, fetchedFor, "downloaded for the owning project")
	assert.Equal(t, []string{"b@" + commitC}, fetched, "the pinned commit, not @master")
}

func TestServer_ProtocolErrorsAndNotifications(t *testing.T) {
	c, _ := newCache(t)
	cl := startServer(t, mapper.Options{Cache: c})

	// A notification gets no response: the next response read is the call's.
	cl.send(mapper.Request{JSONRPC: "2.0", Method: "initialized"})
	cl.send(mapper.Request{JSONRPC: "2.0", Method: "transform", Params: json.RawMessage(`{"fileName":"/x.ct","content":"","projectHandle":"p"}`)})

	r := cl.call("noSuchMethod", nil)
	require.NotNil(t, r.Error)
	assert.Equal(t, -32601, r.Error.Code)

	r = cl.call("transform", "not an object")
	require.NotNil(t, r.Error)
	assert.Equal(t, -32602, r.Error.Code)
}

func TestServer_FileWithoutProjectUsesCache(t *testing.T) {
	c, _ := newCache(t)
	_, err := c.Resolve(pkgURL)
	require.NoError(t, err)
	cl := startServer(t, mapper.Options{Cache: c})
	file := filepath.Join(t.TempDir(), "lib.ct")
	res := cl.transform(file, "import \""+pkgURL+"\";\n")
	assert.Empty(t, res.Diagnostics)
	assert.Contains(t, res.Text, "declare const Values: Readonly<Record<string, unknown>>;")
	assert.Contains(t, res.Text, filepath.ToSlash(filepath.Join(c.Dir, "github.com", "o", "r@v1", "index")))
}

func TestServe_EndsOnEOFWithFetchInFlight(t *testing.T) {
	c, _ := newCache(t)
	release := make(chan struct{})
	returned := make(chan struct{})
	stamp := filepath.Join(t.TempDir(), "s.stamp")
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- mapper.Serve(context.Background(), inR, outW, mapper.Options{Cache: c, StampPath: stamp, Fetch: func(*mapper.Project, string) error {
			<-release
			defer close(returned)
			return nil
		}})
	}()
	go io.Copy(io.Discard, outR)
	dir := newProject(t)
	require.NoError(t, mapper.WriteMessage(inW, mapper.Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "transform",
		Params: mustJSON(t, mapper.TransformParams{FileName: filepath.Join(dir, "main.ct"), Content: "import \"" + pkgURL + "\";", ProjectHandle: "p"})}))
	inW.Close()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return at EOF")
	}
	_, err := os.Stat(stamp)
	assert.True(t, os.IsNotExist(err), "Serve removes the stamp")
	close(release)
	<-returned
}

func TestServe_EndsOnContextCancel(t *testing.T) {
	c, _ := newCache(t)
	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- mapper.Serve(ctx, inR, io.Discard, mapper.Options{Cache: c, StampPath: filepath.Join(t.TempDir(), "s")})
	}()
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return on cancel")
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

func TestServer_InvalidLockReportedAndWatched(t *testing.T) {
	c, _ := newCache(t)
	cl := startServer(t, mapper.Options{Cache: c})
	dir := newProject(t)
	lockFile := filepath.Join(dir, "ct.lock")
	writeFile(t, lockFile, "{")

	res := cl.transform(filepath.Join(dir, "main.ct"), "")
	require.Len(t, res.Diagnostics, 1)
	assert.Equal(t, 99003, res.Diagnostics[0].Code)
	assert.True(t, strings.HasPrefix(res.Diagnostics[0].MessageText, dir+": "), res.Diagnostics[0].MessageText)
	assert.Contains(t, res.Text, "declare const Values: Readonly<Record<string, unknown>>;")
	assert.Contains(t, cl.open("p1").WatchedFiles, lockFile)
}

func TestServer_VendoredDownloadFailureMessage(t *testing.T) {
	c, _ := newCache(t)
	cl := startServer(t, mapper.Options{Cache: c})
	dir := newProject(t)
	lockProject(t, dir, c)
	writeFile(t, filepath.Join(dir, lock.VendorDir, lock.VendorMarker), "")
	file := filepath.Join(dir, "main.ct")
	content := "import \"" + pkgURL + "\";\nimport \"https://github.com/o/other@v1\";\n"

	cl.open("p1")
	before := modTime(t, cl.stamp)
	cl.transform(file, content)
	waitStampAfter(t, cl.stamp, before)
	// Both downloads fail at once; wait until neither is running.
	var res mapper.TransformResult
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		res = cl.transform(file, content)
		if len(res.Diagnostics) == 2 && res.Diagnostics[0].Code == 99002 && res.Diagnostics[1].Code == 99002 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	require.Len(t, res.Diagnostics, 2)
	assert.Equal(t, "github.com/o/r@v1 is not vendored: run ct vendor", res.Diagnostics[0].MessageText)
	assert.Equal(t, "github.com/o/other@v1 is not pinned in ct.lock: run ct lock, then ct vendor", res.Diagnostics[1].MessageText)
}

// fakeTimers is Options.AfterFunc for tests: timers fire only when the test
// calls fire.
type fakeTimers struct{ started chan *fakeTimer }

type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped atomic.Bool
}

func newFakeTimers() *fakeTimers { return &fakeTimers{started: make(chan *fakeTimer, 100)} }

func (ft *fakeTimers) AfterFunc(d time.Duration, f func()) func() bool {
	tm := &fakeTimer{d: d, f: f}
	ft.started <- tm
	return func() bool { return !tm.stopped.Swap(true) }
}

// next returns the next timer started, waiting (bounded) for it.
func (ft *fakeTimers) next(t *testing.T) *fakeTimer {
	t.Helper()
	select {
	case tm := <-ft.started:
		return tm
	case <-time.After(10 * time.Second):
		t.Fatal("no timer was started")
		return nil
	}
}

// none checks that no timer was started.
func (ft *fakeTimers) none(t *testing.T, msg string) {
	t.Helper()
	select {
	case tm := <-ft.started:
		t.Errorf("unexpected timer of %v: %s", tm.d, msg)
	default:
	}
}

// stampGen reads the touch counter the server writes into the stamp.
func stampGen(t *testing.T, stamp string) string {
	t.Helper()
	b, err := os.ReadFile(stamp)
	require.NoError(t, err)
	return string(b)
}

// startFinishedFetch opens a project, transforms a file with a missing
// package whose download succeeds at once, and returns the first re-touch
// timer, started when the download finished and touched the stamp.
func startFinishedFetch(t *testing.T, cl *client, timers *fakeTimers) *fakeTimer {
	t.Helper()
	cl.open("p1")
	res := cl.transform(filepath.Join(newProject(t), "main.ct"), "import \""+pkgURL+"\";\n")
	require.Len(t, res.Diagnostics, 1)
	require.Equal(t, 99001, res.Diagnostics[0].Code)
	return timers.next(t)
}

func TestServer_RetouchesStampUntilOpenProject(t *testing.T) {
	c, _ := newCache(t)
	timers := newFakeTimers()
	var fetches atomic.Int32
	cl := startServer(t, mapper.Options{Cache: c, AfterFunc: timers.AfterFunc, Fetch: func(*mapper.Project, string) error {
		fetches.Add(1)
		return nil
	}})
	tm := startFinishedFetch(t, cl, timers)

	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second} {
		if i > 0 {
			tm = timers.next(t)
		}
		assert.Equal(t, want, tm.d, "re-touch %d", i)
		before := modTime(t, cl.stamp)
		gen := stampGen(t, cl.stamp)
		tm.f()
		waitStampAfter(t, cl.stamp, before)
		assert.NotEqual(t, gen, stampGen(t, cl.stamp), "re-touch %d rewrites the stamp", i)
	}
	// The serve loop handles the last re-touch before this request.
	require.Nil(t, cl.call("initialize", mapper.InitializeParams{}).Error)
	timers.none(t, "re-touches stop after the last step")
	assert.Equal(t, int32(1), fetches.Load(), "re-touches never download")
}

func TestServer_OpenProjectCancelsRetouch(t *testing.T) {
	c, _ := newCache(t)
	timers := newFakeTimers()
	cl := startServer(t, mapper.Options{Cache: c, AfterFunc: timers.AfterFunc, Fetch: func(*mapper.Project, string) error { return nil }})
	tm := startFinishedFetch(t, cl, timers)

	cl.open("p1")
	assert.True(t, tm.stopped.Load(), "openProject stops the pending re-touch")
	gen := stampGen(t, cl.stamp)
	tm.f() // a timer that fired just before it was stopped
	require.Nil(t, cl.call("initialize", mapper.InitializeParams{}).Error)
	assert.Equal(t, gen, stampGen(t, cl.stamp), "no re-touch after openProject")
	timers.none(t, "no re-touch after openProject")
}

func TestServe_ShutdownCancelsRetouch(t *testing.T) {
	c, _ := newCache(t)
	timers := newFakeTimers()
	cl := startServer(t, mapper.Options{Cache: c, AfterFunc: timers.AfterFunc, Fetch: func(*mapper.Project, string) error { return nil }})
	tm := startFinishedFetch(t, cl, timers)

	require.NoError(t, cl.close())
	assert.True(t, tm.stopped.Load(), "Serve stops the pending re-touch")
	fired := make(chan struct{})
	go func() {
		tm.f() // a timer that fired as Serve returned
		close(fired)
	}()
	select {
	case <-fired:
	case <-time.After(10 * time.Second):
		t.Fatal("a re-touch firing after Serve returned blocks")
	}
	_, err := os.Stat(cl.stamp)
	assert.True(t, os.IsNotExist(err), "no stamp write after Serve returned")
}
