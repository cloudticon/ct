package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/rendercontract"
	"github.com/spf13/cobra"
)

type contractRenderOpts struct {
	contract    int
	releaseName string
	namespace   string
	valuesFile  string
	packageRef  string
	root        string
}

func newContractCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "contract",
		Short: "Commands that run inside a package image (render contract)",
		Long:  "Commands the CtRelease controller runs inside a package image built by ct build. They are not meant for interactive use.",
	}
	cmd.AddCommand(newContractRenderCmd())
	return cmd
}

func newContractRenderCmd() *cobra.Command {
	var opts contractRenderOpts
	cmd := &cobra.Command{
		Use:   "render --contract 1 --release-name <name> --namespace <ns> --values <file> [--package-ref <ref>]",
		Short: "Render the package of an image and print the result envelope on stdout",
		Long: "Renders the package in <root>/package (default /ct/package) offline, with the lock enforced and\n" +
			"object source annotations, and writes only the render-contract envelope to stdout. Values layers,\n" +
			"lowest first: the package's own values file, <root>/build-values.json, --values (YAML; a missing\n" +
			"file is skipped). Exit codes: 0 rendered; 1 the package has problems (the envelope has ok:false and\n" +
			"the diagnostics); 2 wrong arguments or an unknown --contract version (no envelope).",
		Example: "ct contract render --contract 1 --release-name api --namespace shop --values /ct/values/values.yaml",
		Args:    usageArgs(cobra.NoArgs),
		// stdout carries only the envelope.
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runContractRender(cmd, opts)
		},
	}
	f := cmd.Flags()
	f.IntVar(&opts.contract, "contract", 0, "render contract version (1)")
	f.StringVar(&opts.releaseName, "release-name", "", "release name (Release.name)")
	f.StringVar(&opts.namespace, "namespace", "", "release namespace")
	f.StringVar(&opts.valuesFile, "values", "", "YAML values file from the release; skipped when missing")
	f.StringVar(&opts.packageRef, "package-ref", "", "package image reference, written to the "+annotationPackage+" annotation")
	f.StringVar(&opts.root, "root", rendercontract.Root, "image root directory")
	_ = f.MarkHidden("root")
	return cmd
}

func init() {
	rootCmd.AddCommand(newContractCmd())
}

func runContractRender(cmd *cobra.Command, opts contractRenderOpts) error {
	if opts.contract != rendercontract.Version {
		return usageError(cmd, fmt.Errorf("unsupported --contract %d (this ct implements %d)", opts.contract, rendercontract.Version))
	}
	if opts.releaseName == "" || opts.namespace == "" {
		return usageError(cmd, errors.New("--release-name and --namespace are required"))
	}

	pkgDir := filepath.Join(opts.root, "package")
	payload := rendercontract.Payload{Contract: rendercontract.Version, CT: version}
	files, err := renderPackage(pkgDir, packageRender{
		name:           opts.releaseName,
		namespace:      opts.namespace,
		packageRef:     opts.packageRef,
		valuesFiles:    contractValuesFiles(pkgDir, opts),
		locked:         true,
		offline:        true,
		annotateSource: true,
	})
	if err != nil {
		var list diag.List
		if !errors.As(err, &list) {
			list = diag.List{{Code: diag.CodeError, Message: err.Error()}}
		}
		payload.Diagnostics = list
	} else {
		payload.OK = true
		for name, content := range files {
			payload.Files = append(payload.Files, rendercontract.File{Name: name, Content: string(content)})
		}
	}

	out := cmd.OutOrStdout()
	encErr := rendercontract.Encode(out, payload)
	var tooLarge *rendercontract.TooLargeError
	if errors.As(encErr, &tooLarge) {
		payload.OK = false
		payload.Files = nil
		payload.Diagnostics = diag.List{{
			Code:    diag.CodeRenderOutputTooLarge,
			Message: tooLarge.Error(),
			Hint:    "render fewer or smaller objects; keep large data out of the package output",
		}}
		encErr = rendercontract.Encode(out, payload)
	}
	if encErr != nil {
		return encErr
	}
	if !payload.OK {
		return &exitError{code: ExitCodeError, err: errReported}
	}
	return nil
}

// contractValuesFiles is the ordered values list, lowest layer first.
func contractValuesFiles(pkgDir string, opts contractRenderOpts) []string {
	var files []string
	if f := engine.DetectValuesFile(pkgDir); f != "" {
		files = append(files, f)
	}
	if f := filepath.Join(opts.root, "build-values.json"); nonEmptyFile(f) {
		files = append(files, f)
	}
	if opts.valuesFile != "" && fileExists(opts.valuesFile) {
		files = append(files, opts.valuesFile)
	}
	return files
}

// nonEmptyFile reports whether path is a file with content other than
// whitespace (an empty build-values.json counts as {}).
func nonEmptyFile(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(data)) != ""
}
