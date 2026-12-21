package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/cloudticon/ct/pkg/engine"
	"github.com/cloudticon/ct/pkg/pkgimage"
	"github.com/spf13/cobra"
)

// buildPlatformCheck refuses to build on a platform whose ct binary cannot
// run in the linux/amd64 image. Tests replace it.
var buildPlatformCheck = func() error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return fmt.Errorf("ct build copies the running ct binary into a linux/amd64 image, but this is %s/%s; run it on linux/amd64 (e.g. in CI)", runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

type buildOpts struct {
	image     string
	tags      []string
	set       []string
	setString []string
	push      bool
	output    string
	source    string
	revision  string
}

func newBuildCmd() *cobra.Command {
	var opts buildOpts
	cmd := &cobra.Command{
		Use:   "build [dir]",
		Short: "Build a reproducible OCI image of a package and push it or save a tarball",
		Long: "Packs the package (main.ct and what it imports, values files, ct.lock), its locked dependencies\n" +
			"under vendor/, the running ct binary and the build-time values (--set, --set-string) into a single-layer\n" +
			"linux/amd64 image. Its entrypoint is `ct contract render`, which the CtRelease controller runs as a Job.\n" +
			"The same package and the same --set give the same digest. ct.lock must exist and match the running\n" +
			"ct version. Prints <image>@<digest> on stdout.",
		Example: "ct build --image ghcr.io/acme/app-package --tag v1 --set image=ghcr.io/acme/app:v1 --push\n" +
			"ct build . --image example.com/app --tag dev --output app.tar",
		Args: usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			return runBuild(cmd, dir, opts)
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.image, "image", "", "image repository, e.g. ghcr.io/acme/app-package (required)")
	f.StringArrayVar(&opts.tags, "tag", nil, "image tag (repeatable, at least one)")
	f.StringArrayVar(&opts.set, "set", nil, "build-time value, key=value (as ct template --set)")
	f.StringArrayVar(&opts.setString, "set-string", nil, "build-time string value, key=value")
	f.BoolVar(&opts.push, "push", false, "push the image to the registry (credentials from the docker config)")
	f.StringVar(&opts.output, "output", "", "write the image as a tarball to this file")
	f.StringVar(&opts.source, "source", "", "source URL for the org.opencontainers.image.source label")
	f.StringVar(&opts.revision, "revision", "", "revision for the org.opencontainers.image.revision label")
	return cmd
}

func init() {
	rootCmd.AddCommand(newBuildCmd())
}

func runBuild(cmd *cobra.Command, dir string, opts buildOpts) error {
	if opts.image == "" {
		return usageError(cmd, errors.New("--image is required"))
	}
	if len(opts.tags) == 0 {
		return usageError(cmd, errors.New("at least one --tag is required"))
	}
	if !opts.push && opts.output == "" {
		return usageError(cmd, errors.New("nothing to do: pass --push, --output <file.tar> or both"))
	}
	if _, err := os.Stat(filepath.Join(dir, "main.ct")); err != nil {
		return usageError(cmd, fmt.Errorf("entry point not found: %s", filepath.Join(dir, "main.ct")))
	}
	if err := buildPlatformCheck(); err != nil {
		return err
	}
	buildValues, err := engine.LoadValues(engine.ValuesOpts{Set: opts.set, SetString: opts.setString})
	if err != nil {
		return err
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	ctBinary, err := os.Executable()
	if err != nil {
		return err
	}

	tmp, err := os.MkdirTemp("", "ct-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	pkgDir := filepath.Join(tmp, "package")
	if err := os.Mkdir(pkgDir, 0o755); err != nil {
		return err
	}
	if err := collectPackage(absDir, pkgDir, false); err != nil {
		return err
	}

	img, err := pkgimage.Build(pkgimage.Spec{
		PackageDir:  pkgDir,
		CTBinary:    ctBinary,
		BuildValues: buildValues,
		CTVersion:   version,
		Source:      opts.source,
		Revision:    opts.revision,
	})
	if err != nil {
		return err
	}
	digest, err := img.Digest()
	if err != nil {
		return err
	}
	if opts.output != "" {
		if err := pkgimage.WriteTarball(img, opts.image+":"+opts.tags[0], opts.output); err != nil {
			return err
		}
	}
	if opts.push {
		if _, err := pkgimage.Push(img, opts.image, opts.tags); err != nil {
			return err
		}
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s@%s\n", opts.image, digest)
	return nil
}
