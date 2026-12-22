package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/cloudticon/ct/internal/dev"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/k8s"
	"github.com/spf13/cobra"
)

type devOpts struct {
	envFile         string
	context         string
	releaseName     string
	delete          bool
	createNamespace bool
	confineSync     bool
}

var runDevMode = dev.Run

func newDevCmd() *cobra.Command {
	var opts devOpts

	cmd := &cobra.Command{
		Use:     "dev",
		Short:   "Start development mode from dev.ct configuration",
		Example: "ct dev --context staging",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDev(cmd, opts)
		},
	}

	cmd.Flags().StringVar(&opts.envFile, "env-file", ".env", "path to .env file (empty to skip)")
	cmd.Flags().StringVar(&opts.context, "context", "", "kubeconfig context (required when stdin is not a terminal)")
	cmd.Flags().StringVar(&opts.releaseName, "name", "dev", "release name for inventory and labels")
	cmd.Flags().BoolVar(&opts.delete, "delete", false, "delete resources from previous dev session")
	cmd.Flags().BoolVar(&opts.confineSync, "confine-sync", false, "sync only files that are inside the project directory, also through links")
	cmd.Flags().BoolVar(&opts.createNamespace, "create-namespace", true, "create namespace if it does not exist")

	return cmd
}

func init() {
	rootCmd.AddCommand(newDevCmd())
}

func runDev(cmd *cobra.Command, opts devOpts) error {
	if err := requireKubeContext(cmd, opts.context); err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolving working directory: %w", err)
	}

	ctx, stop := devSignalContext(cmd.Context())
	defer stop()

	if err := runDevMode(ctx, dev.RunOpts{
		Dir:             dir,
		EnvFile:         opts.envFile,
		EnvFileRequired: cmd.Flags().Changed("env-file"),
		KubeCtx:         opts.context,
		ReleaseName:     opts.releaseName,
		Delete:          opts.delete,
		CreateNamespace: opts.createNamespace,
		ConfineSync:     opts.confineSync,
		Stdin:           cmd.InOrStdin(),
		Stdout:          cmd.OutOrStdout(),
		Stderr:          cmd.ErrOrStderr(),
	}); err != nil {
		return devError(fmt.Errorf("running dev mode: %w", err))
	}

	return nil
}

// devError turns an apply rejection into the same diagnostics as ct apply,
// with a ct dev hint for objects another release owns.
func devError(err error) error {
	var objErr *k8s.ObjectError
	if !errors.As(err, &objErr) {
		return clusterError(err)
	}
	mapped := applyError(err, nil)
	var list diag.List
	if errors.As(mapped, &list) {
		for i := range list {
			if list[i].Code == diag.CodeNotOwned {
				list[i].Hint = "the object belongs to another release (e.g. one installed with ct apply); give the dev release that name with --name, or `ct delete` the other release first"
			}
		}
		return clusterError(list)
	}
	return clusterError(mapped)
}

// devSignalContext cancels the dev session on Ctrl+C or SIGTERM so it can
// shut down gracefully (stop port-forwards and syncs, restore the terminal).
// Once the context is cancelled the default signal behavior is restored, so
// a second Ctrl+C still kills a session that does not stop.
func devSignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}
