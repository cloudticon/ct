// Package lock reads and writes ct.lock, which pins every package a ct
// project imports to a commit and a content hash, together with the ct
// version that wrote it, and resolves imports according to those pins.
package lock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
)

// FileName is the lock file in a package's root directory.
const FileName = "ct.lock"

// Lock versions: 1 has no "selected" pins, 2 has some. A lock without
// selection is written as 1, so ct versions from before selection keep
// reading it; a lock with selection is 2, which they refuse by its version.
const (
	lockVersionPlain    = 1
	lockVersionSelected = 2
)

// Package is one pinned import.
type Package struct {
	// URL is the package as imported, e.g. https://github.com/o/r@v1.
	URL string `json:"url"`
	// Commit is the git commit the URL's version resolved to.
	Commit string `json:"commit"`
	// Hash is HashDir of the package's files at that commit.
	Hash string `json:"hash"`
	// Selected is the version `ct lock` unified this URL to when the
	// project imports its package at several versions (the highest one);
	// Commit and Hash are then that version's. Empty when the URL's own
	// version is used.
	Selected string `json:"selected,omitempty"`
}

// ResolvedURL is the URL whose content the pin holds: URL with its version
// replaced by Selected, or URL itself when Selected is empty.
func (p Package) ResolvedURL() string {
	if p.Selected == "" {
		return p.URL
	}
	ref, err := cache.ParsePackageURL(p.URL)
	if err != nil {
		return p.URL
	}
	return ref.WithVersion(p.Selected).URL()
}

// File is the content of ct.lock.
type File struct {
	// LockVersion is the version Read found; Write sets it from the pins.
	LockVersion int    `json:"lockVersion"`
	CT          string `json:"ct"`
	// Packages are sorted by URL.
	Packages []Package `json:"packages"`
}

// Read loads dir/ct.lock. It returns (nil, nil) when there is none.
func Read(dir string) (*File, error) {
	path := filepath.Join(dir, FileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	// The version first: a lock from a newer ct is refused by its version,
	// not by the first field this ct does not know.
	var head struct {
		LockVersion int `json:"lockVersion"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, invalid(path, err.Error())
	}
	if head.LockVersion != lockVersionPlain && head.LockVersion != lockVersionSelected {
		return nil, invalid(path, fmt.Sprintf("unsupported lockVersion %d (this ct reads %d and %d)",
			head.LockVersion, lockVersionPlain, lockVersionSelected))
	}
	var f File
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, invalid(path, err.Error())
	}
	return &f, nil
}

func invalid(path, why string) error {
	return diag.List{{
		Code:    diag.CodeLockMismatch,
		Message: "invalid " + FileName + ": " + why,
		File:    path,
		Hint:    "regenerate it with `ct lock`",
	}}
}

// Write stores the lock as dir/ct.lock: packages sorted by URL, indented
// JSON, trailing newline, so the same pins always give the same bytes. The
// lockVersion is 2 when a pin is selected, else 1.
func (f *File) Write(dir string) error {
	out := File{LockVersion: lockVersionPlain, CT: f.CT, Packages: append([]Package{}, f.Packages...)}
	for _, p := range out.Packages {
		if p.Selected != "" {
			out.LockVersion = lockVersionSelected
		}
	}
	if out.Packages == nil {
		out.Packages = []Package{}
	}
	sort.Slice(out.Packages, func(i, j int) bool { return out.Packages[i].URL < out.Packages[j].URL })
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, FileName), buf.Bytes(), 0o644)
}

// Find returns the pin for url, or nil.
func (f *File) Find(url string) *Package {
	if f == nil {
		return nil
	}
	for i := range f.Packages {
		if f.Packages[i].URL == url {
			return &f.Packages[i]
		}
	}
	return nil
}

// CheckVersion fails when the running ct is not the version that wrote the
// lock: another version may render the same sources differently.
func CheckVersion(f *File, running string) error {
	if f == nil || f.CT == running {
		return nil
	}
	return diag.List{{
		Code:    diag.CodeCTVersionMismatch,
		Message: fmt.Sprintf("%s was written by ct %s, this is ct %s", FileName, f.CT, running),
		Hint:    fmt.Sprintf("install ct %s, or run `ct lock` with this ct to move the package to it", f.CT),
	}}
}
