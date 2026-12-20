package mapper

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
)

// Options configure Serve.
type Options struct {
	// Cache is the package cache.
	Cache *cache.Cache
	// Fetch downloads a missing package for project p (nil for a file
	// outside any project). nil means (*Project).Download, or a cache
	// download without a project.
	Fetch func(p *Project, url string) error
	// StampPath is the file touched to make TypeScript reopen projects.
	// Serve creates it and removes it on return. "" means DefaultStampPath.
	// At start Serve also removes, from the stamp's directory, the stamps
	// named like DefaultStampPath of processes that no longer run.
	StampPath string
	// RenderNames returns the workload names of the project in projectDir,
	// for the CtResource type of dev.ct. nil leaves the type empty. It must
	// resolve every package through resolve, which never downloads and
	// fails for a package not available offline; Serve downloads those in
	// the background and asks again once they arrive.
	RenderNames func(projectDir string, resolve func(url string) (string, error)) []string
	// Now is the clock, for retrying failed downloads; nil means time.Now.
	Now func() time.Time
	// AfterFunc runs f after d, in its own goroutine, and returns a function
	// that stops the timer (true if it stopped it before f ran), like
	// time.AfterFunc and (*time.Timer).Stop; it times the stamp re-touches.
	// nil means time.AfterFunc.
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
}

// DefaultStampPath is the stamp file of this process.
func DefaultStampPath() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("ct-content-mapper-%d.stamp", os.Getpid()))
}

// JSON-RPC error codes.
const (
	codeParseError     = -32700
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

type server struct {
	opts  Options
	stamp string

	writeMu sync.Mutex
	out     io.Writer

	// The fields below belong to the serve loop.
	projects map[string]*loadedProject // by project dir, until openProject
	watched  map[string]bool           // watched files besides the stamp
	fetches  map[fetchKey]*fetchState
	// owners maps a package directory to the dir of the first project
	// whose import resolved to it. Package directories of one version or
	// commit do not change, so this outlives openProject.
	owners   map[string]string
	names    map[string]namesEntry // by project dir, across openProject
	stampAt  time.Time             // mtime last given to the stamp
	stampGen int
	retouch  retouchState

	results  chan fetchResult
	retouchC chan int      // a re-touch timer fired; carries its generation
	done     chan struct{} // closed when Serve returns
}

type loadedProject struct {
	p     *Project // nil when err is set
	err   error
	named bool // ResourceNames filled
}

// Serve runs the content mapper protocol on in and out until in ends or ctx
// is cancelled, which both return nil. Requests are handled in order;
// downloads run in the background and never write to out. When Serve
// returns, nothing it started touches the stamp or out any more.
func Serve(ctx context.Context, in io.Reader, out io.Writer, opts Options) error {
	s := &server{
		opts:     opts,
		stamp:    opts.StampPath,
		out:      out,
		projects: map[string]*loadedProject{},
		watched:  map[string]bool{},
		fetches:  map[fetchKey]*fetchState{},
		owners:   map[string]string{},
		names:    map[string]namesEntry{},
		results:  make(chan fetchResult),
		retouchC: make(chan int),
		done:     make(chan struct{}),
	}
	if s.stamp == "" {
		s.stamp = DefaultStampPath()
	}
	if abs, err := filepath.Abs(s.stamp); err == nil {
		s.stamp = abs
	}
	if err := s.touchStamp(); err != nil {
		return fmt.Errorf("creating stamp file: %w", err)
	}
	defer os.Remove(s.stamp)
	defer close(s.done)
	removeStaleStamps(filepath.Dir(s.stamp))
	defer s.cancelRetouch()

	msgs := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		r := bufio.NewReader(in)
		for {
			body, err := ReadMessage(r)
			if err != nil {
				readErr <- err
				return
			}
			select {
			case msgs <- body:
			case <-s.done:
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		case body := <-msgs:
			if err := s.handle(body); err != nil {
				return err
			}
		case r := <-s.results:
			s.finishFetch(r)
		case gen := <-s.retouchC:
			s.fireRetouch(gen)
		}
	}
}

// handle answers one message. Notifications (no id) get no response.
func (s *server) handle(body []byte) error {
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		return s.write(Response{JSONRPC: "2.0", Error: &ResponseError{Code: codeParseError, Message: err.Error()}})
	}
	result, rerr := s.dispatch(req)
	if len(req.ID) == 0 {
		return nil
	}
	return s.write(Response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr})
}

func (s *server) write(r Response) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return WriteMessage(s.out, r)
}

func (s *server) dispatch(req Request) (any, *ResponseError) {
	switch req.Method {
	case "initialize":
		return InitializeResult{PositionEncoding: "utf-8", DiagnosticSource: "ct"}, nil
	case "openProject":
		var p OpenProjectParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		return s.openProject(p), nil
	case "closeProject":
		var p CloseProjectParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		// Nothing is kept per handle: openProject starts afresh.
		return nil, nil
	case "transform":
		var p TransformParams
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		return s.transform(p), nil
	}
	return nil, &ResponseError{Code: codeMethodNotFound, Message: "method not found: " + req.Method}
}

func decodeParams(raw json.RawMessage, v any) *ResponseError {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return &ResponseError{Code: codeInvalidParams, Message: err.Error()}
	}
	return nil
}

// openProject starts afresh: projects load again (ct.lock, vendor/ and
// values changes are seen) and failed downloads are retried.
func (s *server) openProject(p OpenProjectParams) OpenProjectResult {
	// TypeScript watches the stamp again and learns its current mtime.
	s.cancelRetouch()
	s.projects = map[string]*loadedProject{}
	s.retryFetches()
	files := []string{s.stamp}
	for path := range s.watched {
		files = append(files, path)
	}
	sort.Strings(files)
	return OpenProjectResult{ConfigIdentity: s.configIdentity(), WatchedFiles: files}
}

// configIdentity hashes the stamp's mtime and every other watched file's
// path and content (a missing file counts as empty).
func (s *server) configIdentity() string {
	h := sha256.New()
	var mtime int64
	if info, err := os.Stat(s.stamp); err == nil {
		mtime = info.ModTime().UnixNano()
	}
	fmt.Fprintf(h, "%s\n%d\n", s.stamp, mtime)
	s.hashWatched(h)
	return hex.EncodeToString(h.Sum(nil))
}

// watchedFingerprint hashes the watched files besides the stamp: it changes
// when the projects' configuration does.
func (s *server) watchedFingerprint() string {
	h := sha256.New()
	s.hashWatched(h)
	return hex.EncodeToString(h.Sum(nil))
}

// hashWatched writes each watched file besides the stamp, in sorted order,
// as its path, length and content.
func (s *server) hashWatched(h hash.Hash) {
	paths := make([]string, 0, len(s.watched))
	for path := range s.watched {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		content, _ := os.ReadFile(path)
		fmt.Fprintf(h, "%s\n%d\n", path, len(content))
		h.Write(content)
	}
}

func (s *server) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

func (s *server) transform(params TransformParams) TransformResult {
	file := params.FileName
	var diags []Diagnostic
	var p *Project
	loadFailed := false
	dir, inProject := FindProject(file)
	if inProject {
		lp := s.project(dir)
		if lp.err != nil {
			loadFailed = true
			diags = append(diags, Diagnostic{MessageText: fmt.Sprintf("%s: %v", dir, lp.err), Code: codeProjectInvalid})
		} else {
			p = lp.p
			if filepath.Base(file) == "dev.ct" && !lp.named {
				p.ResourceNames = s.resourceNames(p)
				lp.named = true
			}
		}
	}

	prelude, err := Prelude(file, p)
	if err != nil {
		diags = append(diags, Diagnostic{MessageText: fmt.Sprintf("%s: %v", p.ValuesFile, err), Code: codeProjectInvalid})
		prelude, _ = Prelude(file, nil)
	}

	// Imports resolve, and missing packages download, through the file's
	// project or, for a file inside a package, the project that imported
	// the package, as render does; otherwise through the cache by version.
	rp := p
	if !inProject {
		rp = s.owningProject(file)
	}
	fetchDir := ""
	resolve := func(url string) (string, bool) {
		if s.opts.Cache == nil {
			return "", false
		}
		return s.opts.Cache.Lookup(url)
	}
	if rp != nil {
		fetchDir = rp.Dir
		resolve = func(url string) (string, bool) {
			pkgDir, ok := rp.Resolve(url)
			if ok {
				s.rememberOwner(pkgDir, rp.Dir)
			}
			return pkgDir, ok
		}
	}
	text, segs, missing := Rewrite(file, []byte(params.Content), resolve)
	// A project that cannot load would not render either: its 99003
	// diagnostic explains, and its missing packages are not downloaded.
	if !loadFailed {
		for _, m := range missing {
			diags = append(diags, s.missingDiagnostic(fetchDir, rp, m))
		}
	}

	res := TransformResult{Text: prelude + text, Extension: ".ts", Diagnostics: diags}
	for _, seg := range segs {
		res.Mappings = append(res.Mappings, []int{seg[0] + len(prelude), seg[1], seg[2], seg[3], seg[4]})
	}
	return res
}

// project loads the project in dir once per openProject and watches its
// configuration files.
func (s *server) project(dir string) *loadedProject {
	if lp, ok := s.projects[dir]; ok {
		return lp
	}
	p, err := LoadProject(dir, s.opts.Cache)
	lp := &loadedProject{p: p, err: err}
	s.projects[dir] = lp
	s.watch(engine.DetectValuesFile(dir), filepath.Join(dir, lock.FileName), filepath.Join(dir, ".env"))
	return lp
}

// watch adds the existing files among paths to the watched set. When the
// set grows the stamp is touched, so TypeScript reopens the project and
// learns the bigger set.
func (s *server) watch(paths ...string) {
	grew := false
	for _, path := range paths {
		if path == "" || s.watched[path] || !isFile(path) {
			continue
		}
		s.watched[path] = true
		grew = true
	}
	if grew {
		_ = s.touchStamp()
	}
}

// touchStamp rewrites the stamp and gives it an mtime later than the last
// one by at least a second, so that filesystems with coarse timestamps see
// every touch.
func (s *server) touchStamp() error {
	s.stampGen++
	if err := os.WriteFile(s.stamp, []byte(strconv.Itoa(s.stampGen)+"\n"), 0o644); err != nil {
		return err
	}
	t := time.Now().Truncate(time.Second)
	if !t.After(s.stampAt) {
		t = s.stampAt.Add(time.Second)
	}
	s.stampAt = t
	return os.Chtimes(s.stamp, t, t)
}
