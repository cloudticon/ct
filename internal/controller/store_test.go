package controller

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/rendercontract"
)

// tarballFiles reads the files of a stored tarball.
func tarballFiles(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = string(b)
	}
}

func files(content string) []rendercontract.File {
	return []rendercontract.File{{Name: "b.yaml", Content: content}, {Name: "a.yaml", Content: "a"}}
}

func countTarballs(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func get(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestStoreDeterministic(t *testing.T) {
	s := NewStore(t.TempDir(), "http://ct:9090/")
	a1, err := s.Put("ns", "app", "r1", files("x"))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s.Put("ns", "app", "r1", files("x"))
	if err != nil {
		t.Fatal(err)
	}
	if a1 != a2 {
		t.Fatalf("not deterministic: %+v vs %+v", a1, a2)
	}
	if !strings.HasPrefix(a1.Digest, "sha256:") || a1.Path != "ns/app/"+strings.TrimPrefix(a1.Digest, "sha256:")+".tar.gz" {
		t.Fatalf("bad digest/path: %+v", a1)
	}
	if a1.URL != "http://ct:9090/"+a1.Path || a1.Size <= 0 || !a1.LastUpdate.IsZero() {
		t.Fatalf("bad artifact: %+v", a1)
	}
	// Input order must not matter; the tarball is sorted, with fixed metadata.
	rev := []rendercontract.File{{Name: "a.yaml", Content: "a"}, {Name: "b.yaml", Content: "x"}}
	a3, _ := s.Put("ns", "app", "r1", rev)
	if a3.Digest != a1.Digest {
		t.Fatal("file order changed the digest")
	}
	f, err := os.Open(filepath.Join(s.dir, filepath.FromSlash(a1.Path)))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.ModTime.Unix() != 0 || h.Mode != 0o644 {
			t.Fatalf("bad header %+v", h)
		}
		names = append(names, h.Name)
	}
	if strings.Join(names, ",") != "a.yaml,b.yaml" {
		t.Fatalf("names %v", names)
	}
}

func TestStoreKeepsTwo(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, "http://x")
	var arts []Artifact
	for _, c := range []string{"1", "2", "3"} {
		a, err := s.Put("ns", "app", "r"+c, files(c))
		if err != nil {
			t.Fatal(err)
		}
		arts = append(arts, a)
	}
	if n := countTarballs(t, dir); n != 2 {
		t.Fatalf("want 2 files, got %d", n)
	}
	if get(s.Handler(), "GET", "/"+arts[0].Path).Code != 404 {
		t.Fatal("oldest should be gone")
	}
	if get(s.Handler(), "GET", "/"+arts[1].Path).Code != 200 || get(s.Handler(), "GET", "/"+arts[2].Path).Code != 200 {
		t.Fatal("two newest should be served")
	}
	// Re-putting the previous content makes it current without evicting it.
	if _, err := s.Put("ns", "app", "r2", files("2")); err != nil {
		t.Fatal(err)
	}
	if n := countTarballs(t, dir); n != 2 {
		t.Fatalf("want 2 files, got %d", n)
	}
	if _, err := s.Put("ns", "app", "r4", files("4")); err != nil {
		t.Fatal(err)
	}
	if get(s.Handler(), "GET", "/"+arts[1].Path).Code != 200 {
		t.Fatal("re-put content should be the previous one and survive")
	}
	if get(s.Handler(), "GET", "/"+arts[2].Path).Code != 404 {
		t.Fatal("untouched artifact should be evicted")
	}
}

func TestStoreNamespaces(t *testing.T) {
	s := NewStore(t.TempDir(), "http://x")
	a, _ := s.Put("a", "x", "r", files("one"))
	b, _ := s.Put("b", "x", "r", files("two"))
	if a.URL == b.URL {
		t.Fatal("URLs collide")
	}
	h := s.Handler()
	if get(h, "GET", "/"+a.Path).Code != 200 || get(h, "GET", "/"+b.Path).Code != 200 {
		t.Fatal("both should be served")
	}
	// Same content under another key must not be served from the wrong one.
	if get(h, "GET", "/b/x/"+strings.TrimPrefix(a.Digest, "sha256:")+".tar.gz").Code != 404 {
		t.Fatal("cross-namespace digest served")
	}
}

func TestStoreDelete(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, "http://x")
	a, _ := s.Put("ns", "app", "r", files("1"))
	other, _ := s.Put("ns", "other", "r", files("1"))
	s.Delete("ns", "app")
	if get(s.Handler(), "GET", "/"+a.Path).Code != 404 {
		t.Fatal("deleted artifact still served")
	}
	if _, err := os.Stat(filepath.Join(dir, "ns", "app")); !os.IsNotExist(err) {
		t.Fatal("directory not removed")
	}
	if get(s.Handler(), "GET", "/"+other.Path).Code != 200 {
		t.Fatal("other release affected")
	}
	s.Delete("ns", "missing") // no-op
}

func TestHandlerRejects(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, "http://x")
	a, _ := s.Put("ns", "app", "r", files("1"))
	_ = os.WriteFile(filepath.Join(dir, "secret.tar.gz"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "ns", "app", strings.Repeat("0", 64)+".tar.gz"), []byte("x"), 0o644)
	h := s.Handler()
	cases := []struct {
		method, target string
		code           int
	}{
		{"POST", "/" + a.Path, 405},
		{"DELETE", "/" + a.Path, 405},
		{"GET", "/ns/app/../../secret.tar.gz", 404},
		{"GET", "/ns/app/..%2F..%2Fsecret.tar.gz", 404},
		{"GET", "/secret.tar.gz", 404},
		{"GET", "/ns/app/" + strings.Repeat("0", 64) + ".tar.gz", 404}, // on disk, untracked
		{"GET", "/ns/app/", 404},
		{"GET", "/ns", 404},
		{"GET", "/", 404},
		{"GET", "//" + a.Path, 404},
		{"HEAD", "/" + a.Path, 200},
		{"GET", "/" + a.Path, 200},
	}
	for _, c := range cases {
		if rec := get(h, c.method, c.target); rec.Code != c.code {
			t.Errorf("%s %s = %d, want %d", c.method, c.target, rec.Code, c.code)
		}
	}
	rec := get(h, "GET", "/"+a.Path)
	if ct := rec.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("content type %q", ct)
	}
	if int64(rec.Body.Len()) != a.Size {
		t.Fatalf("body %d bytes, want %d", rec.Body.Len(), a.Size)
	}
}

func TestStoreRejectsBadKeys(t *testing.T) {
	s := NewStore(t.TempDir(), "http://x")
	for _, k := range [][2]string{{"..", "x"}, {"a", "b/c"}, {"", "x"}} {
		if _, err := s.Put(k[0], k[1], "r", files("1")); err == nil {
			t.Errorf("Put(%q,%q) should fail", k[0], k[1])
		}
	}
}

func TestStoreRejectsBadFileNames(t *testing.T) {
	s := NewStore(t.TempDir(), "http://x")
	for _, name := range []string{"../x.yaml", "../../etc/x.yaml", "a/b.yaml", "/abs.yaml", ".hidden.yaml", "x.yml", "x"} {
		if _, err := s.Put("ns", "app", "r", []rendercontract.File{{Name: name, Content: "c"}}); err == nil {
			t.Errorf("Put with file %q should fail", name)
		}
	}
	if n := countTarballs(t, s.dir); n != 0 {
		t.Fatalf("%d tarballs written", n)
	}
}

func TestStoreConcurrent(t *testing.T) {
	s := NewStore(t.TempDir(), "http://x")
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func(i int) {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 20; j++ {
				a, err := s.Put("ns", "app", "r", files(string(rune('a'+(i+j)%5))))
				if err != nil {
					t.Error(err)
					return
				}
				get(s.Handler(), "GET", "/"+a.Path)
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
