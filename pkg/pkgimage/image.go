// Package pkgimage builds the reproducible OCI image of a ct package: one
// layer holding ct, the package with its vendored dependencies and the
// build-time values, with `ct contract render` as the entrypoint.
package pkgimage

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/rendercontract"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Image labels.
const (
	LabelSource   = "org.opencontainers.image.source"
	LabelRevision = "org.opencontainers.image.revision"
	LabelContract = "ct.cloudticon.com/contract"
	LabelVersion  = "ct.cloudticon.com/version"
)

// uid and gid of the user the image runs as.
const nonRoot = 65532

// Spec is the input of Build. Same Spec content, same image digest.
type Spec struct {
	// PackageDir is a collected package: its files, vendor/ and the
	// .ct-vendored marker. It lands in /ct/package.
	PackageDir string
	// CTBinary is the ct executable copied to /ct/ct.
	CTBinary string
	// BuildValues are written to /ct/build-values.json.
	BuildValues map[string]interface{}
	// CTVersion is recorded in /ct/contract.json and the version label.
	CTVersion string
	// Source and Revision become the OCI source and revision labels when set.
	Source, Revision string
}

type entry struct {
	name string // path inside the layer, no leading slash; directories end in "/"
	mode int64
	body []byte
	file string // read from this path instead of body
}

// Build returns the package image: a single layer, linux/amd64, with the
// entrypoint `/ct/ct contract render`.
func Build(s Spec) (v1.Image, error) {
	entries, err := layerEntries(s)
	if err != nil {
		return nil, err
	}
	layerBytes, err := writeTar(entries)
	if err != nil {
		return nil, err
	}
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(layerBytes)), nil
	}, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		return nil, fmt.Errorf("building layer: %w", err)
	}

	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	img, err = mutate.AppendLayers(img, layer)
	if err != nil {
		return nil, err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	cfg = cfg.DeepCopy()
	cfg.Created = v1.Time{}
	cfg.History = nil
	cfg.OS = "linux"
	cfg.Architecture = "amd64"
	cfg.Config.Entrypoint = []string{rendercontract.Binary, "contract", "render"}
	cfg.Config.Cmd = nil
	cfg.Config.User = fmt.Sprintf("%d:%d", nonRoot, nonRoot)
	cfg.Config.WorkingDir = rendercontract.Root
	cfg.Config.Labels = labels(s)
	return mutate.ConfigFile(img, cfg)
}

func labels(s Spec) map[string]string {
	l := map[string]string{
		LabelContract: fmt.Sprint(rendercontract.Version),
		LabelVersion:  s.CTVersion,
	}
	if s.Source != "" {
		l[LabelSource] = s.Source
	}
	if s.Revision != "" {
		l[LabelRevision] = s.Revision
	}
	return l
}

func rel(abs string) string { return strings.TrimPrefix(abs, "/") }

func layerEntries(s Spec) ([]entry, error) {
	bv, err := buildValuesJSON(s.BuildValues)
	if err != nil {
		return nil, err
	}
	contract, err := json.Marshal(struct {
		Contract int    `json:"contract"`
		CT       string `json:"ct"`
	}{rendercontract.Version, s.CTVersion})
	if err != nil {
		return nil, err
	}
	entries := []entry{
		{name: rel(rendercontract.Root) + "/", mode: 0o755},
		{name: rel(rendercontract.Binary), mode: 0o755, file: s.CTBinary},
		{name: rel(rendercontract.BuildValuesFile), mode: 0o644, body: bv},
		{name: rel(rendercontract.ContractFile), mode: 0o644, body: append(contract, '\n')},
		{name: rel(rendercontract.PackageDir) + "/", mode: 0o755},
	}
	pkgPrefix := rel(rendercontract.PackageDir) + "/"
	err = filepath.WalkDir(s.PackageDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		r, err := filepath.Rel(s.PackageDir, path)
		if err != nil {
			return err
		}
		if r == "." {
			return nil
		}
		name := pkgPrefix + filepath.ToSlash(r)
		switch {
		case d.IsDir():
			entries = append(entries, entry{name: name + "/", mode: 0o755})
		case d.Type().IsRegular():
			entries = append(entries, entry{name: name, mode: 0o644, file: path})
		default:
			return fmt.Errorf("%s: only regular files and directories can go into the image", path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	return entries, nil
}

func buildValuesJSON(values map[string]interface{}) ([]byte, error) {
	if values == nil {
		values = map[string]interface{}{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // sorts map keys; Encode appends the newline
	enc.SetEscapeHTML(false)
	if err := enc.Encode(values); err != nil {
		return nil, fmt.Errorf("encoding build values: %w", err)
	}
	return buf.Bytes(), nil
}

func writeTar(entries []entry) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		body := e.body
		if e.file != "" {
			var err error
			if body, err = os.ReadFile(e.file); err != nil {
				return nil, err
			}
		}
		h := &tar.Header{
			Name:   e.name,
			Mode:   e.mode,
			Uid:    nonRoot,
			Gid:    nonRoot,
			Format: tar.FormatPAX,
		}
		if strings.HasSuffix(e.name, "/") {
			h.Typeflag = tar.TypeDir
		} else {
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write(body); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
