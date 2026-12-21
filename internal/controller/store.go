package controller

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cloudticon/ct/pkg/rendercontract"
)

// keepArtifacts is how many distinct artifacts the store keeps per CtRelease:
// the current one and the previous one, so a Flux download that started
// before an update still finds its file.
const keepArtifacts = 2

var (
	hexName     = regexp.MustCompile(`^[0-9a-f]{64}\.tar\.gz$`)
	segmentName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)
)

// Artifact describes a stored tarball in the form Flux expects in
// status.artifact. LastUpdate is left zero by Put; the caller sets it.
type Artifact struct {
	// Path is relative to the store root: <namespace>/<name>/<hex>.tar.gz.
	Path string
	// URL is baseURL + "/" + Path.
	URL      string
	Revision string
	// Digest is "sha256:<hex>" of the tarball bytes.
	Digest     string
	Size       int64
	LastUpdate metav1.Time
}

// Store keeps deterministic tar.gz artifacts on disk and serves them
// read-only. It is safe for concurrent use.
type Store struct {
	dir     string
	baseURL string

	mu sync.Mutex
	// tracked maps "<namespace>/<name>" to the hex digests kept, newest first.
	tracked map[string][]string
}

// NewStore returns a store rooted at dir; artifact URLs start with baseURL.
func NewStore(dir, baseURL string) *Store {
	return &Store{dir: dir, baseURL: strings.TrimRight(baseURL, "/"), tracked: map[string][]string{}}
}

// Put stores files as a deterministic tar.gz for namespace/name and returns
// its description. Equal content gives an equal digest and path; putting it
// again keeps it as the current artifact. Only the two most recent distinct
// artifacts of a CtRelease stay on disk.
func (s *Store) Put(namespace, name, revision string, files []rendercontract.File) (Artifact, error) {
	if !segmentName.MatchString(namespace) || !segmentName.MatchString(name) {
		return Artifact{}, fmt.Errorf("invalid artifact key %q/%q", namespace, name)
	}
	data, err := buildTarball(files)
	if err != nil {
		return Artifact{}, err
	}
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	rel := namespace + "/" + name + "/" + hexSum + ".tar.gz"
	art := Artifact{
		Path:     rel,
		URL:      s.baseURL + "/" + rel,
		Revision: revision,
		Digest:   "sha256:" + hexSum,
		Size:     int64(len(data)),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeAtomic(filepath.Join(s.dir, filepath.FromSlash(rel)), data); err != nil {
		return Artifact{}, err
	}
	key := namespace + "/" + name
	list := []string{hexSum}
	for _, h := range s.tracked[key] {
		if h != hexSum {
			list = append(list, h)
		}
	}
	for len(list) > keepArtifacts {
		old := list[len(list)-1]
		list = list[:len(list)-1]
		_ = os.Remove(filepath.Join(s.dir, namespace, name, old+".tar.gz"))
	}
	s.tracked[key] = list
	return art, nil
}

// Delete removes every artifact of namespace/name.
func (s *Store) Delete(namespace, name string) {
	if !segmentName.MatchString(namespace) || !segmentName.MatchString(name) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tracked, namespace+"/"+name)
	_ = os.RemoveAll(filepath.Join(s.dir, namespace, name))
}

// Handler serves stored artifacts at /<namespace>/<name>/<hex>.tar.gz over
// GET and HEAD. Anything that is not a currently tracked artifact is a 404.
func (s *Store) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		ns, name, file, ok := splitArtifactPath(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		found := false
		for _, h := range s.tracked[ns+"/"+name] {
			if h+".tar.gz" == file {
				found = true
			}
		}
		var data []byte
		var err error
		if found {
			data, err = os.ReadFile(filepath.Join(s.dir, ns, name, file))
		}
		s.mu.Unlock()
		if !found || err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	})
}

// splitArtifactPath validates the request path shape after path.Clean.
func splitArtifactPath(p string) (ns, name, file string, ok bool) {
	clean := path.Clean("/" + p)
	if clean != p {
		return "", "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	if len(parts) != 3 || !segmentName.MatchString(parts[0]) || !segmentName.MatchString(parts[1]) || !hexName.MatchString(parts[2]) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// writeAtomic writes data to a temp file next to target and renames it.
func (s *Store) writeAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// buildTarball packs files into a deterministic tar.gz: sorted by name,
// mtime 0, mode 0644, no owner, no gzip header metadata.
func buildTarball(files []rendercontract.File) ([]byte, error) {
	sorted := append([]rendercontract.File(nil), files...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].Name < sorted[j-1].Name; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	seen := map[string]bool{}
	for _, f := range sorted {
		if !artifactFileName.MatchString(f.Name) {
			return nil, fmt.Errorf("invalid artifact file name %q", f.Name)
		}
		if seen[f.Name] {
			return nil, errors.New("artifact file names must be unique")
		}
		seen[f.Name] = true
		hdr := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     f.Name,
			Mode:     0o644,
			Size:     int64(len(f.Content)),
			ModTime:  time.Unix(0, 0),
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(f.Content)); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
