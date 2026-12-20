package mapper

import (
	"errors"
	"fmt"
	"time"

	"github.com/cloudticon/ct/pkg/cache"
)

// Mapper diagnostic codes (protocol diagnostics, not pkg/diag codes).
const (
	// codeDownloading marks an import whose package is being downloaded.
	codeDownloading = 99001
	// codeDownloadFailed marks an import whose package could not be made
	// available.
	codeDownloadFailed = 99002
	// codeProjectInvalid reports a project whose values file or ct.lock
	// cannot be read; the file is mapped as if it had no project.
	codeProjectInvalid = 99003
)

// fetchKey identifies a download: the same URL may resolve differently in
// two projects (ct.lock pins, vendor/). dir is "" for files outside any
// project.
type fetchKey struct{ dir, url string }

// fetchState is the progress of one download. A finished download stays
// recorded so a failure is reported, not retried on every transform; see
// retryFetches for when it is forgotten.
type fetchState struct {
	running bool
	err     error // the failure of a finished download
	// When a download finished: the time and the fingerprint of the
	// watched configuration files.
	finishedAt    time.Time
	finishedPrint string
}

// retryAfter is how long a finished download is kept when the project's
// configuration does not change.
const retryAfter = 5 * time.Minute

type fetchResult struct {
	key fetchKey
	err error
}

// startFetch downloads key.url in the background. The goroutine only hands
// its result to the serve loop, which records it and touches the stamp; it
// never touches server state itself, and it gives up once Serve returned.
func (s *server) startFetch(key fetchKey, p *Project) {
	s.fetches[key] = &fetchState{running: true}
	fetch := s.fetch
	go func() {
		err := fetch(p, key.url)
		select {
		case s.results <- fetchResult{key, err}:
		case <-s.done:
		}
	}()
}

// fetch runs Options.Fetch, by default the project's download policy, or a
// plain cache download for a file outside any project.
func (s *server) fetch(p *Project, url string) error {
	if s.opts.Fetch != nil {
		return s.opts.Fetch(p, url)
	}
	if p != nil {
		return p.Download(url)
	}
	if s.opts.Cache == nil {
		return errors.New("no package cache")
	}
	_, err := s.opts.Cache.Resolve(url)
	return err
}

// finishFetch records a finished download and touches the stamp so that
// TypeScript reopens the project and transforms its files again.
func (s *server) finishFetch(r fetchResult) {
	st, ok := s.fetches[r.key]
	if !ok {
		return
	}
	st.running = false
	st.err = r.err
	st.finishedAt = s.now()
	st.finishedPrint = s.watchedFingerprint()
	_ = s.touchStamp()
	s.scheduleRetouch()
}

// missingDiagnostic starts or joins the download of a missing package and
// returns the diagnostic for its import.
func (s *server) missingDiagnostic(dir string, p *Project, m Missing) Diagnostic {
	key := fetchKey{dir, m.URL}
	pkg := m.URL
	if ref, err := cache.ParsePackageURL(m.URL); err == nil {
		pkg = ref.Display()
	}
	d := Diagnostic{Start: m.Start, Length: m.End - m.Start}
	st, ok := s.fetches[key]
	switch {
	case !ok:
		s.startFetch(key, p)
		fallthrough
	case st.running:
		d.Code, d.MessageText = codeDownloading, "downloading "+pkg+"\u2026"
	case st.err != nil && p != nil && p.vendored:
		// Nothing was downloaded; the error names the package and the fix.
		d.Code, d.MessageText = codeDownloadFailed, st.err.Error()
	case st.err != nil:
		d.Code, d.MessageText = codeDownloadFailed, fmt.Sprintf("cannot download %s: %v", pkg, st.err)
	default:
		d.Code, d.MessageText = codeDownloadFailed, pkg+" was downloaded but cannot be resolved"
	}
	return d
}

// retryFetches runs at openProject and forgets finished downloads whose
// imports should download again: when the watched configuration files
// (values, ct.lock, .env) changed since the download finished, or after
// retryAfter. The reopens a download's own stamp touch causes, however many
// projects TypeScript reopens, keep it: a download that always fails does
// not loop through touch, reopen and fail.
func (s *server) retryFetches() {
	fp := s.watchedFingerprint()
	now := s.now()
	for key, st := range s.fetches {
		if !st.running && (st.finishedPrint != fp || now.Sub(st.finishedAt) >= retryAfter) {
			delete(s.fetches, key)
		}
	}
}
