// Package release reads Release files: which package a GitOps repository
// renders, with which values, under which name and namespace. The schema is
// the schema of the future CtRelease custom resource.
package release

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/diag"
	"gopkg.in/yaml.v3"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
)

// APIVersion and Kind identify a Release document.
const (
	APIVersion = "ct.cloudticon.com/v1alpha1"
	Kind       = "Release"
)

// Release is one release to render.
type Release struct {
	APIVersion string   `yaml:"apiVersion"`
	Kind       string   `yaml:"kind"`
	Metadata   Metadata `yaml:"metadata"`
	Spec       Spec     `yaml:"spec"`
	// File is the path the release was read from.
	File string `yaml:"-"`
}

// Metadata names the release.
type Metadata struct {
	Name string `yaml:"name"`
	// Namespace is the default namespace of the rendered objects; empty
	// leaves objects without one (the GitOps tool's target namespace).
	Namespace string `yaml:"namespace,omitempty"`
}

// Spec says what to render.
type Spec struct {
	// Package is the package directory, relative to the release file.
	Package string `yaml:"package"`
	// Values are values files layered on the package's own values file,
	// left to right; each is looked up next to the release file first,
	// then in the package.
	Values []string `yaml:"values,omitempty"`
	// AllowSecretData lets rendered Secrets carry data or stringData.
	AllowSecretData bool `yaml:"allowSecretData,omitempty"`
}

// PackageDir is the package directory.
func (r *Release) PackageDir() string {
	return filepath.Join(filepath.Dir(r.File), filepath.FromSlash(r.Spec.Package))
}

// ValuesFiles returns the values files lowest layer first: the package's
// values.json|yaml|yml, then spec.values (next to the release file when it
// exists there, otherwise in the package). A file listed twice is loaded
// once.
func (r *Release) ValuesFiles() []string {
	var files []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			files = append(files, p)
		}
	}
	pkg := r.PackageDir()
	for _, name := range []string{"values.json", "values.yaml", "values.yml"} {
		if p := filepath.Join(pkg, name); isFile(p) {
			add(p)
			break
		}
	}
	for _, v := range r.Spec.Values {
		local := filepath.Join(filepath.Dir(r.File), filepath.FromSlash(v))
		inPkg := filepath.Join(pkg, filepath.FromSlash(v))
		switch {
		case isFile(local):
			add(local)
		case isFile(inPkg):
			add(inPkg)
		default:
			add(local)
		}
	}
	return files
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// Load reads the releases in path: every document of a file, which must all
// be Releases, or every Release in the *.yaml|*.yml files under a directory
// (other YAML documents there are skipped), sorted by file path. A release
// name and namespace may appear only once.
func Load(path string) ([]Release, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	var rels []Release
	if !info.IsDir() {
		rels, err = loadFile(path, true)
		if err != nil {
			return nil, err
		}
	} else {
		var files []string
		err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			ext := strings.ToLower(filepath.Ext(p))
			if !d.IsDir() && (ext == ".yaml" || ext == ".yml") {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Strings(files)
		for _, f := range files {
			found, err := loadFile(f, false)
			if err != nil {
				return nil, err
			}
			rels = append(rels, found...)
		}
	}
	// The same name and namespace may appear once per directory: separate
	// directories are separate clusters (rendered/<cluster>/<release>).
	seen := map[string]string{}
	for _, r := range rels {
		key := r.Metadata.Namespace + "/" + r.Metadata.Name
		dirKey := filepath.Dir(r.File) + "\x00" + key
		if first, dup := seen[dirKey]; dup {
			return nil, invalid(r.File, fmt.Sprintf("release %s is defined twice in one directory (also in %s)", key, first))
		}
		seen[dirKey] = r.File
	}
	return rels, nil
}

func loadFile(path string, strict bool) ([]Release, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var rels []Release
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if !strict {
				// Not a Release file (a Helm template, a kustomize patch):
				// only Release files are this command's business.
				return nil, nil
			}
			return nil, invalid(path, "cannot parse YAML: "+err.Error())
		}
		if node.Kind == 0 || (len(node.Content) == 1 && node.Content[0].Tag == "!!null") {
			continue
		}
		var head struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string `yaml:"kind"`
		}
		_ = node.Decode(&head)
		if head.APIVersion != APIVersion || head.Kind != Kind {
			if !strict {
				continue
			}
			if head.APIVersion != APIVersion {
				return nil, invalid(path, fmt.Sprintf("apiVersion is %q, expected %s", head.APIVersion, APIVersion))
			}
			return nil, invalid(path, fmt.Sprintf("kind is %q, expected %s", head.Kind, Kind))
		}
		r, err := decodeStrict(&node)
		if err != nil {
			return nil, invalid(path, err.Error())
		}
		r.File = path
		if err := r.validate(); err != nil {
			return nil, invalid(path, err.Error())
		}
		rels = append(rels, r)
	}
	return rels, nil
}

// decodeStrict decodes one document, rejecting fields the schema lacks.
func decodeStrict(node *yaml.Node) (Release, error) {
	raw, err := yaml.Marshal(node)
	if err != nil {
		return Release{}, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var r Release
	if err := dec.Decode(&r); err != nil {
		return Release{}, errors.New(strings.TrimPrefix(err.Error(), "yaml: "))
	}
	return r, nil
}

func (r *Release) validate() error {
	if msgs := utilvalidation.IsDNS1123Label(r.Metadata.Name); len(msgs) > 0 {
		return fmt.Errorf("metadata.name %q: %s", r.Metadata.Name, strings.Join(msgs, "; "))
	}
	if ns := r.Metadata.Namespace; ns != "" {
		if msgs := utilvalidation.IsDNS1123Label(ns); len(msgs) > 0 {
			return fmt.Errorf("metadata.namespace %q: %s", ns, strings.Join(msgs, "; "))
		}
	}
	if strings.TrimSpace(r.Spec.Package) == "" {
		return errors.New("spec.package is required: the package directory, relative to this file")
	}
	return nil
}

func invalid(file, msg string) error {
	return diag.List{{
		Code:    diag.CodeInvalidRelease,
		Message: msg,
		File:    file,
		Hint:    "a Release has apiVersion " + APIVersion + ", kind Release, metadata.name, optional metadata.namespace, spec.package and optional spec.values and spec.allowSecretData",
	}}
}
