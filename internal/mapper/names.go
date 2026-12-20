package mapper

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// namesEntry is the CtResource names of a project and the configuration
// they were rendered from.
type namesEntry struct {
	names []string
	key   string
}

// resourceNames returns the workload names of p for dev.ct. Rendering runs
// in the request loop, so it resolves packages offline only: a package that
// is missing downloads in the background, the names are not kept, and the
// stamp touch at the end of the download makes TypeScript reopen and ask
// again. Names that rendered with every package are kept until the watched
// configuration or main.ct changes, so the reopens of other downloads do
// not render again.
func (s *server) resourceNames(p *Project) []string {
	if s.opts.RenderNames == nil {
		return nil
	}
	key := s.namesKey(p.Dir)
	if e, ok := s.names[p.Dir]; ok && e.key == key {
		return e.names
	}

	var mu sync.Mutex
	var missing []string
	// resolve may be called from several goroutines (esbuild resolves in
	// parallel); it touches no server state.
	resolve := func(url string) (string, error) {
		if dir, ok := p.Resolve(url); ok {
			return dir, nil
		}
		mu.Lock()
		missing = append(missing, url)
		mu.Unlock()
		return "", fmt.Errorf("%s is not available offline", url)
	}
	names := s.opts.RenderNames(p.Dir, resolve)

	if len(missing) == 0 {
		s.names[p.Dir] = namesEntry{names: names, key: key}
		return names
	}
	delete(s.names, p.Dir)
	sort.Strings(missing)
	for i, url := range missing {
		if i > 0 && url == missing[i-1] {
			continue
		}
		// A recorded download, running or finished, is joined: a failure is
		// retried when retryFetches forgets it, as for an import.
		if k := (fetchKey{p.Dir, url}); s.fetches[k] == nil {
			s.startFetch(k, p)
		}
	}
	return names
}

// namesKey identifies what a project's names are rendered from: the watched
// configuration files and the project's main.ct.
func (s *server) namesKey(dir string) string {
	h := sha256.New()
	s.hashWatched(h)
	main, _ := os.ReadFile(filepath.Join(dir, "main.ct"))
	fmt.Fprintf(h, "main.ct\n%d\n", len(main))
	h.Write(main)
	return hex.EncodeToString(h.Sum(nil))
}

// rememberOwner records that project dir imports the package in pkgDir; the
// first project wins.
func (s *server) rememberOwner(pkgDir, dir string) {
	if _, ok := s.owners[pkgDir]; !ok {
		s.owners[pkgDir] = dir
	}
}

// owningProject returns the project that imported the package file lies
// in, nil when no loaded project did or it no longer loads. The innermost
// package directory wins.
func (s *server) owningProject(file string) *Project {
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil
	}
	best := ""
	for pkgDir := range s.owners {
		if len(pkgDir) > len(best) && strings.HasPrefix(abs, pkgDir+string(filepath.Separator)) {
			best = pkgDir
		}
	}
	if best == "" {
		return nil
	}
	lp := s.project(s.owners[best])
	if lp.err != nil {
		return nil
	}
	return lp.p
}
