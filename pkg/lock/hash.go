package lock

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// HashDir hashes the regular files under dir: "sha256:" over the lines
// "<slash path>\x00<sha256 of content>\n", sorted by path. File modes,
// times and the .git directory do not count, so the same content hashes the
// same on every machine. Top-level entries named in skip are left out.
// Symlinks are an error: a package must be plain files.
func HashDir(dir string, skip ...string) (string, error) {
	skipped := map[string]bool{".git": true}
	for _, s := range skip {
		skipped[s] = true
	}
	type entry struct{ path, sum string }
	var entries []entry
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if d.IsDir() {
			if skipped[slash] {
				return filepath.SkipDir
			}
			return nil
		}
		if skipped[slash] {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; packages must contain only regular files", slash)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", slash)
		}
		sum, err := fileSum(path)
		if err != nil {
			return err
		}
		entries = append(entries, entry{slash, sum})
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("hashing %s: %w", dir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s\x00%s\n", e.path, e.sum)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
