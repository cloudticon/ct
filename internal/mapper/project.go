// Package mapper implements `ct content-mapper`, which lets the TypeScript
// language service understand .ct files: it finds the ct project of a file,
// resolves imports the way render does and rewrites them for TypeScript.
package mapper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/dts"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/lock"
)

// FindProject returns the ct project of file: the nearest ancestor
// directory, the file's own included, that holds main.ct or dev.ct.
func FindProject(file string) (dir string, ok bool) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", false
	}
	for dir = filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		if isFile(filepath.Join(dir, "main.ct")) || isFile(filepath.Join(dir, "dev.ct")) {
			return dir, true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return "", false
		}
	}
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// Project is a ct project as the editor sees it. Its methods are safe for
// concurrent use; ResourceNames is the only field set after LoadProject, by
// the caller, before Prelude reads it.
type Project struct {
	Dir string
	// ValuesFile is the base values file (engine.DetectValuesFile), "" when
	// the project has none.
	ValuesFile string
	// EnvKeys are the keys of <Dir>/.env, sorted.
	EnvKeys []string
	// ResourceNames are the workload names dev.ct may refer to (CtResource);
	// LoadProject leaves them nil because finding them renders the project.
	ResourceNames []string

	cache    *cache.Cache
	lockFile *lock.File
	vendored bool
	// offline resolves through ct.lock or vendor/ without downloading; nil
	// when the project has neither.
	offline *lock.Resolver
}

// LoadProject reads the project in dir. c is the package cache; it may be
// nil only when the project is vendored.
func LoadProject(dir string, c *cache.Cache) (*Project, error) {
	p := &Project{
		Dir:        dir,
		ValuesFile: engine.DetectValuesFile(dir),
		cache:      c,
		vendored:   lock.IsVendorDir(filepath.Join(dir, lock.VendorDir)),
	}
	if c == nil && !p.vendored {
		return nil, fmt.Errorf("project %s: no package cache", dir)
	}

	env, err := engine.LoadEnvFile(filepath.Join(dir, ".env"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("reading %s: %w", filepath.Join(dir, ".env"), err)
	}
	for k := range env {
		p.EnvKeys = append(p.EnvKeys, k)
	}
	sort.Strings(p.EnvKeys)

	if p.lockFile, err = lock.Read(dir); err != nil {
		return nil, err
	}
	if p.vendored || p.lockFile != nil {
		p.offline = lock.NewResolver(dir, c, p.lockFile, lock.Options{Offline: true})
	}
	return p, nil
}

// Resolve returns the directory of the package at url without touching the
// network: through ct.lock or vendor/ when the project has them, from the
// cache by version otherwise. ok is false when the package is not available
// offline (or does not match its pin).
func (p *Project) Resolve(url string) (dir string, ok bool) {
	if p.offline != nil {
		dir, err := p.offline.Resolve(url)
		return dir, err == nil
	}
	return p.cache.Lookup(url)
}

// Download fetches the package at url into the cache so that Resolve finds
// it: the pinned commit in a project with ct.lock, the version otherwise. A
// vendored project never downloads; its error says what to run, and names
// the package. Safe for concurrent calls.
func (p *Project) Download(url string) error {
	if p.vendored {
		ref, err := cache.ParsePackageURL(url)
		if err != nil {
			return err
		}
		if p.lockFile.Find(url) == nil {
			return fmt.Errorf("%s is not pinned in ct.lock: run ct lock, then ct vendor", ref.Display())
		}
		return fmt.Errorf("%s is not vendored: run ct vendor", ref.Display())
	}
	if p.lockFile != nil {
		_, err := lock.NewResolver(p.Dir, p.cache, p.lockFile, lock.Options{}).Resolve(url)
		return err
	}
	_, err := p.cache.Resolve(url)
	return err
}

// releaseDecl declares the runtime globals every file sees besides Values.
var releaseDecl = "declare const Release: { readonly name: string; readonly namespace: string };\n" + dts.HashedNameDecl

// Prelude returns the module-scoped declarations prepended to file: Values
// typed from the project's values file, Release and, in dev.ct, the dev
// functions. Without a project Values is an untyped record.
func Prelude(file string, p *Project) (string, error) {
	var b strings.Builder
	b.WriteString("export {};\n")
	if p == nil {
		b.WriteString("declare const Values: Readonly<Record<string, unknown>>;\n")
		b.WriteString(releaseDecl)
		return b.String(), nil
	}

	values := map[string]interface{}{}
	if p.ValuesFile != "" {
		var err error
		if values, err = engine.LoadValues(engine.ValuesOpts{Files: []string{p.ValuesFile}}); err != nil {
			return "", err
		}
	}
	b.WriteString(dts.Values(values))
	b.WriteString("declare const Values: CtValues;\n")
	b.WriteString(releaseDecl)
	if filepath.Base(file) == "dev.ct" {
		b.WriteString(withoutReferences(dts.Dev(p.ResourceNames, p.EnvKeys)))
	}
	return b.String(), nil
}

// withoutReferences drops the `/// <reference …>` lines meant for standalone
// .d.ts files, and the blank line after them.
func withoutReferences(s string) string {
	var b strings.Builder
	header := true
	for _, line := range strings.SplitAfter(s, "\n") {
		if header && (strings.HasPrefix(line, "///") || strings.TrimSpace(line) == "") {
			continue
		}
		header = false
		b.WriteString(line)
	}
	return b.String()
}
