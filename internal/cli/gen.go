package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/cloudticon/ct/pkg/gen"
	"github.com/spf13/cobra"
)

// kubeSourceBase is where ct gen kube downloads the Kubernetes OpenAPI v3
// files from: <base>/<version>/api/openapi-spec/v3/<file>. Tests replace it.
var kubeSourceBase = "https://raw.githubusercontent.com/kubernetes/kubernetes"

// genHTTPClient downloads ct gen sources; tests replace it. download refuses
// redirects to anything but https whichever client is set.
var genHTTPClient = &http.Client{Timeout: 2 * time.Minute, CheckRedirect: httpsRedirectsOnly}

// httpsRedirectsOnly is the CheckRedirect of ct gen downloads: every hop must
// stay on https, and at most 10 hops (as net/http's default).
func httpsRedirectsOnly(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refused redirect to %s://%s: only https URLs are downloaded", req.URL.Scheme, req.URL.Host)
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// maxDownloadBytes is the largest source ct gen downloads.
var maxDownloadBytes int64 = 64 << 20

// kubeVersion is the shape of a Kubernetes release ct gen kube accepts.
var kubeVersion = regexp.MustCompile(`^v1\.\d+\.\d+$`)

// defaultKubeGroupVersions are the built-in group-versions cloudticon/k8s ships.
var defaultKubeGroupVersions = []string{
	"v1",
	"apps/v1",
	"batch/v1",
	"autoscaling/v2",
	"networking.k8s.io/v1",
	"policy/v1",
	"rbac.authorization.k8s.io/v1",
	"storage.k8s.io/v1",
}

func newGenCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gen",
		Short: "Generate typed resource() modules from CRDs or a Kubernetes release",
		Long: "Generates TypeScript modules of typed resource() factories, one file per group/version:\n" +
			"<out>/<group with dots as dashes, core for the core group>/<version>.ts. Files are written only\n" +
			"after every source was read; existing files with the same path are replaced, others are kept.",
		Example: "ct gen crd ./crds -o resources\nct gen kube v1.37.4",
		Args:    usageArgs(cobra.NoArgs),
		RunE:    func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newGenCRDCmd(), newGenKubeCmd())
	return cmd
}

func init() {
	rootCmd.AddCommand(newGenCmd())
}

func newGenCRDCmd() *cobra.Command {
	var out, importPath string
	cmd := &cobra.Command{
		Use:   "crd <file|dir|https-url>...",
		Short: "Generate resource() modules from CustomResourceDefinition YAML",
		Long: "Reads CustomResourceDefinitions from files, directories (every *.yaml and *.yml, recursively, in\n" +
			"sorted order) and https URLs, and writes one module per group/version of their served versions.\n" +
			"Other documents in a file are ignored. A file argument without a CustomResourceDefinition is an\n" +
			"error; inside a directory such files are skipped, but the directory must hold at least one.",
		Example: "ct gen crd ./crds -o resources\n" +
			"ct gen crd https://github.com/cert-manager/cert-manager/releases/download/v1.16.2/cert-manager.crds.yaml",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGenCRD(cmd, args, out, importPath)
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "resources", "output directory")
	cmd.Flags().StringVar(&importPath, "import", "../../", "module the generated files import resource and z from")
	return cmd
}

func newGenKubeCmd() *cobra.Command {
	var out, importPath, source string
	var groupVersions []string
	cmd := &cobra.Command{
		Use:   "kube <version>",
		Short: "Generate resource() modules of built-in kinds from a Kubernetes release",
		Long: "Downloads api/openapi-spec/v3 of a Kubernetes release (" + kubeSourceBase + ")\n" +
			"and writes one module per group/version with the kinds that have a list operation.\n" +
			"--source reads the same file names from a local directory instead.",
		Example: "ct gen kube v1.37.4\nct gen kube v1.37.4 --group-versions v1,apps/v1 -o resources",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGenKube(cmd, args[0], groupVersions, out, importPath, source)
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "resources", "output directory")
	cmd.Flags().StringVar(&importPath, "import", "../../", "module the generated files import resource and z from")
	cmd.Flags().StringVar(&source, "source", "", "read the OpenAPI v3 files from this directory instead of downloading them")
	cmd.Flags().StringSliceVar(&groupVersions, "group-versions", defaultKubeGroupVersions, "group-versions to generate (v1 is the core group)")
	return cmd
}

// genFile is one module ct gen writes, relative to the output directory.
type genFile struct {
	path  string
	gv    string // the group-version the module holds
	data  []byte
	kinds int
}

func runGenCRD(cmd *cobra.Command, args []string, out, importPath string) error {
	for _, a := range args {
		if hasControl(a) {
			return usageError(cmd, fmt.Errorf("%q: control characters are not allowed in sources (their names are written into the generated header)", a))
		}
		if !isURL(a) {
			continue
		}
		if !strings.HasPrefix(a, "https://") {
			return usageError(cmd, fmt.Errorf("%s: only https URLs are downloaded", a))
		}
		u, err := url.Parse(a)
		if err != nil {
			return usageError(cmd, fmt.Errorf("invalid URL %q: %w", a, err))
		}
		if u.User != nil {
			return usageError(cmd, fmt.Errorf("https://%s%s: a URL with user information is refused (the URL is written into the generated header); drop the credentials from the URL", u.Host, u.EscapedPath()))
		}
	}
	// sources of every argument; dir[i] is the directory argument source i
	// was found in, "" for an explicit file or URL
	var sources []gen.Source
	var dir, dirArgs []string
	for _, a := range args {
		s, isDir, err := readCRDSources(a)
		if err != nil {
			return err
		}
		sources = append(sources, s...)
		if isDir {
			dirArgs = append(dirArgs, a)
		}
		for range s {
			if isDir {
				dir = append(dir, a)
			} else {
				dir = append(dir, "")
			}
		}
	}

	type gvKey struct{ group, version string }
	type gvModule struct {
		kinds   []gen.Kind
		sources []gen.Source
		owner   map[string]string // kind -> source name
		last    int               // index of the last source added
	}
	modules := map[gvKey]*gvModule{}
	dirHasCRD := map[string]bool{}
	var empty []string // sources with CRDs but no served version with a schema
	for i, src := range sources {
		kinds, err := gen.CRDKinds(src.Data)
		if dir[i] != "" && errors.Is(err, gen.ErrNoCRD) {
			continue // a directory may hold other manifests (kustomization.yaml, ...)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", src.Name, err)
		}
		if dir[i] != "" {
			dirHasCRD[dir[i]] = true
		}
		if len(kinds) == 0 {
			empty = append(empty, src.Name)
		}
		for _, k := range kinds {
			key := gvKey{k.Group, k.Version}
			m := modules[key]
			if m == nil {
				m = &gvModule{owner: map[string]string{}, last: -1}
				modules[key] = m
			}
			if prev, ok := m.owner[k.Kind]; ok {
				return fmt.Errorf("kind %s of %s is defined in both %s and %s", k.Kind, apiGroupVersion(k.Group, k.Version), prev, src.Name)
			}
			m.owner[k.Kind] = src.Name
			m.kinds = append(m.kinds, k)
			if err := gen.CheckFactoryNames(m.kinds); err != nil {
				return fmt.Errorf("%s: %w", src.Name, err)
			}
			if m.last != i {
				m.sources = append(m.sources, src)
				m.last = i
			}
		}
	}

	for _, d := range dirArgs {
		if !dirHasCRD[d] {
			return fmt.Errorf("%s: no CustomResourceDefinition in any *.yaml or *.yml file", d)
		}
	}
	if len(modules) == 0 {
		return fmt.Errorf("no served version with openAPIV3Schema in %s", strings.Join(empty, ", "))
	}

	var files []genFile
	for key, m := range modules {
		files = append(files, genFile{
			path:  outputPath(key.group, key.version),
			gv:    apiGroupVersion(key.group, key.version),
			data:  gen.Module(m.kinds, gen.CRDHeader(m.sources), importPath, nil),
			kinds: len(m.kinds),
		})
	}
	return writeGenFiles(cmd, out, files)
}

// readCRDSources reads one argument of ct gen crd: an https URL, a file or a
// directory (its *.yaml and *.yml files, recursively, in sorted order). A
// URL is named by itself and a file argument by its base name; a file found
// in a directory by its slash-separated path relative to the directory,
// prefixed by the directory's base name (crds/a/crd.yaml), so names never
// depend on where the sources lie on disk.
func readCRDSources(arg string) (sources []gen.Source, isDir bool, err error) {
	if isURL(arg) {
		data, err := download(arg)
		if err != nil {
			return nil, false, err
		}
		return []gen.Source{{Name: arg, Data: data}}, false, nil
	}
	info, err := os.Stat(arg)
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(arg)
		if err != nil {
			return nil, false, err
		}
		return []gen.Source{{Name: filepath.Base(arg), Data: data}}, false, nil
	}
	var paths []string
	err = filepath.WalkDir(arg, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ext := strings.ToLower(filepath.Ext(path)); !d.IsDir() && (ext == ".yaml" || ext == ".yml") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, true, err
	}
	sort.Strings(paths)
	prefix := filepath.Base(filepath.Clean(arg))
	if prefix == "." || prefix == ".." || prefix == string(filepath.Separator) {
		prefix = ""
	}
	for _, p := range paths {
		rel, err := filepath.Rel(arg, p)
		if err != nil {
			return nil, true, err
		}
		name := filepath.ToSlash(filepath.Join(prefix, rel))
		if hasControl(name) {
			return nil, true, fmt.Errorf("%q: control characters are not allowed in source names (they are written into the generated header)", name)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, true, err
		}
		sources = append(sources, gen.Source{Name: name, Data: data})
	}
	return sources, true, nil
}

func runGenKube(cmd *cobra.Command, version string, groupVersions []string, out, importPath, source string) error {
	if !kubeVersion.MatchString(version) {
		return usageError(cmd, fmt.Errorf("invalid Kubernetes version %q: want a release like v1.37.4", version))
	}
	type gv struct{ group, version string }
	var gvs []gv
	seen := map[gv]bool{}
	if len(groupVersions) == 0 {
		return usageError(cmd, errors.New("--group-versions is empty"))
	}
	for _, s := range groupVersions {
		group, ver, err := parseGroupVersion(s)
		if err != nil {
			return usageError(cmd, err)
		}
		if g := (gv{group, ver}); !seen[g] {
			seen[g] = true
			gvs = append(gvs, g)
		}
	}

	var files []genFile
	for _, g := range gvs {
		file := kubeFile(g.group, g.version)
		var (
			data  []byte
			where string
			err   error
		)
		if source != "" {
			where = filepath.Join(source, file)
			data, err = os.ReadFile(where)
		} else {
			where = kubeSourceBase + "/" + version + "/api/openapi-spec/v3/" + file
			data, err = download(where)
		}
		if err != nil {
			return fmt.Errorf("Kubernetes %s, %s: %w", version, apiGroupVersion(g.group, g.version), err)
		}
		kinds, resolve, err := gen.KubeKinds(data, g.group, g.version)
		if err != nil {
			return fmt.Errorf("Kubernetes %s, %s: %w", version, where, err)
		}
		if len(kinds) == 0 {
			return fmt.Errorf("Kubernetes %s, %s: no kinds of %s", version, where, apiGroupVersion(g.group, g.version))
		}
		files = append(files, genFile{
			path:  outputPath(g.group, g.version),
			gv:    apiGroupVersion(g.group, g.version),
			data:  gen.Module(kinds, gen.KubeHeader(version, file, data), importPath, resolve),
			kinds: len(kinds),
		})
	}
	return writeGenFiles(cmd, out, files)
}

// parseGroupVersion splits "apps/v1" into its group and version; "v1" is the
// core group ("").
func parseGroupVersion(s string) (group, version string, err error) {
	parts := strings.Split(strings.TrimSpace(s), "/")
	switch {
	case len(parts) == 1 && gen.ValidVersion(parts[0]):
		return "", parts[0], nil
	case len(parts) == 2 && parts[0] != "" && parts[0] != "core" && gen.ValidGroup(parts[0]) && gen.ValidVersion(parts[1]):
		return parts[0], parts[1], nil
	}
	return "", "", fmt.Errorf("invalid group-version %q: want v1 or <group>/<version> (a DNS subdomain and a DNS label), e.g. apps/v1", s)
}

// kubeFile is the name of a group-version's file in api/openapi-spec/v3.
func kubeFile(group, version string) string {
	if group == "" {
		return "api__" + version + "_openapi.json"
	}
	return "apis__" + group + "__" + version + "_openapi.json"
}

// outputPath is where the module of a group/version goes under -o.
func outputPath(group, version string) string {
	dir := strings.ReplaceAll(group, ".", "-")
	if group == "" {
		dir = "core"
	}
	return filepath.Join(dir, version+".ts")
}

// apiGroupVersion writes a group-version the way apiVersion does.
func apiGroupVersion(group, version string) string {
	if group == "" {
		return version
	}
	return group + "/" + version
}

func isURL(s string) bool {
	return strings.Contains(s, "://")
}

// hasControl reports whether s holds a control character (a newline among
// them), which would break or forge the header line it is written into.
// U+2028 and U+2029 are not control characters to Unicode but end a line
// comment in JavaScript, so they count too.
func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0
}

// download reads an https URL, at most maxDownloadBytes.
func download(url string) ([]byte, error) {
	if !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("%s: only https URLs are downloaded", url)
	}
	client := *genHTTPClient
	client.CheckRedirect = httpsRedirectsOnly
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownloadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if int64(len(data)) > maxDownloadBytes {
		return nil, fmt.Errorf("download %s: larger than %d bytes", url, maxDownloadBytes)
	}
	return data, nil
}

// writeGenFiles writes every module under out, in path order, and reports
// each on stdout. It runs only after every source was read and parsed, and
// writes nothing when two group-versions map to the same file (foo.io and
// foo-io both give foo-io/v1.ts).
func writeGenFiles(cmd *cobra.Command, out string, files []genFile) error {
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].path != files[j].path {
			return files[i].path < files[j].path
		}
		return files[i].gv < files[j].gv
	})
	for i := 1; i < len(files); i++ {
		if files[i].path == files[i-1].path {
			return fmt.Errorf("%s and %s would both be written to %s; generate them in separate runs with different -o", files[i-1].gv, files[i].gv, filepath.Join(out, files[i].path))
		}
	}
	for _, f := range files {
		path := filepath.Join(out, f.path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, f.data, 0o644); err != nil {
			return err
		}
		unit := "kinds"
		if f.kinds == 1 {
			unit = "kind"
		}
		fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%d %s)\n", path, f.kinds, unit)
	}
	return nil
}
