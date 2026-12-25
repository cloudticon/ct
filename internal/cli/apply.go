package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloudticon/ct/internal/applyerr"
	"github.com/cloudticon/ct/internal/output"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/k8s"
	"github.com/spf13/cobra"
)

type applyOpts struct {
	templateOpts
	context         string
	createNamespace bool
	dryRun          bool
	k8s.ApplyOpts
}

var resolveSourceDirForApply = resolveSourceDir
var renderResourcesForApply = renderWithOrigins

func newApplyCmd() *cobra.Command {
	var opts applyOpts

	cmd := &cobra.Command{
		Use:     "apply <name> <dir|repo>",
		Short:   "Render and apply Kubernetes manifests to a cluster",
		Long:    "Bundles and executes main.ct from the given directory, then applies the resulting manifests via server-side apply. Injects release labels, tracks inventory, and prunes orphaned resources. With --dry-run the API server checks every object without saving it, and ct prints what would be created, changed and pruned.",
		Example: "ct apply my-app . -n production\nct apply my-app . -n production --dry-run",
		Args:    usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runApply(cmd, args[0], args[1], opts)
		},
	}

	cmd.Flags().StringVarP(&opts.namespace, "namespace", "n", "", "target namespace for resources")
	cmd.Flags().StringVarP(&opts.outputFmt, "output", "o", "", "output format: yaml or json (default: no output)")
	addRenderFlags(cmd, &opts.templateOpts)
	cmd.Flags().BoolVar(&opts.noCache, "no-cache", false, "re-download the remote source and imported packages instead of using ~/.ct/cache")
	cmd.Flags().StringVar(&opts.context, "context", "", "kubeconfig context to use (required when stdin is not a terminal)")
	cmd.Flags().BoolVar(&opts.createNamespace, "create-namespace", false, "create namespace if it does not exist")
	addOwnershipFlags(cmd, &opts)
	cmd.Flags().BoolVar(&opts.PruneNamespaces, "prune-namespaces", false, "prune Namespaces the release no longer renders (kept by default: deleting one deletes everything in it)")
	cmd.Flags().BoolVar(&opts.PruneCRDs, "prune-crds", false, "prune CustomResourceDefinitions the release no longer renders (kept by default: deleting one deletes all its objects)")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "check every object with the API server and print what would be created, changed and pruned, without writing anything")

	return cmd
}

func init() {
	rootCmd.AddCommand(newApplyCmd())
}

func runApply(cmd *cobra.Command, releaseName, source string, opts applyOpts) error {
	if err := validateReleaseName(releaseName); err != nil {
		return err
	}
	if err := requireKubeContext(cmd, opts.context); err != nil {
		return err
	}
	resources, where, err := renderForApply(releaseName, source, &opts)
	if err != nil {
		return err
	}

	cluster, err := newClusterFn(opts.context, opts.namespace)
	if err != nil {
		return clusterError(fmt.Errorf("creating k8s client: %w", err))
	}

	if opts.dryRun {
		plan, err := planRelease(cmd.Context(), cluster, releaseName, resources, where, opts)
		if err != nil {
			return err
		}
		writePlan(cmd.ErrOrStderr(), plan, false)
		fmt.Fprintln(cmd.ErrOrStderr(), "dry run: nothing was written to the cluster")
		return writeApplyOutput(cmd, resources, opts.outputFmt)
	}

	if err := ensureApplyNamespace(cmd.Context(), cluster, opts.namespace, opts.createNamespace); err != nil {
		return clusterError(err)
	}

	if err := cluster.ApplyRelease(cmd.Context(), opts.namespace, releaseName, resources, opts.ApplyOpts); err != nil {
		return clusterError(applyerr.Map(err, where))
	}

	return writeApplyOutput(cmd, resources, opts.outputFmt)
}

// addOwnershipFlags adds the flags that let apply take over objects and
// fields owned by someone else.
func addOwnershipFlags(cmd *cobra.Command, opts *applyOpts) {
	cmd.Flags().BoolVar(&opts.Adopt, "adopt", false, "take over existing objects that this release does not own (created by hand, another tool or another release)")
	cmd.Flags().BoolVar(&opts.ForceConflicts, "force-conflicts", false, "take over fields that another field manager owns (server-side apply force)")
}

// renderForApply renders the release the way apply sends it: validated, with
// release labels.
func renderForApply(releaseName, source string, opts *applyOpts) ([]k8s.Resource, applyerr.Origins, error) {
	if err := validateReleaseName(releaseName); err != nil {
		return nil, nil, err
	}
	resolvedDir, err := resolveSourceDirForApply(source, opts.noCache)
	if err != nil {
		return nil, nil, err
	}

	opts.templateOpts.releaseName = releaseName
	opts.templateOpts.sourceURL = remoteSourceURL(source)
	opts.templateOpts.sourceRoot = remoteSourceRoot(source, resolvedDir)
	resources, where, err := renderResourcesForApply(resolvedDir, opts.templateOpts)
	if err != nil {
		return nil, nil, err
	}
	return k8s.InjectReleaseLabels(resources, releaseName), where, nil
}

// planRelease asks the cluster what apply would do and turns rejections of
// any number of objects into diagnostics.
func planRelease(ctx context.Context, cluster k8s.Cluster, releaseName string, resources []k8s.Resource, where applyerr.Origins, opts applyOpts) (*k8s.Plan, error) {
	plan, err := cluster.PlanRelease(ctx, opts.namespace, releaseName, resources, k8s.PlanOpts{CreateNamespace: opts.createNamespace, ApplyOpts: opts.ApplyOpts})
	if err != nil {
		return nil, clusterError(planError(err, where))
	}
	return plan, nil
}

// planError is applyerr.Map for every object a dry run rejected, except that
// a missing namespace is reported once, at its first object, with the number
// of objects it affects.
func planError(err error, where applyerr.Origins) error {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return applyerr.Map(err, where)
	}
	var list diag.List
	var missing []string      // missing namespaces, in the order first seen
	at := map[string]int{}    // namespace to its diagnostic in list
	count := map[string]int{} // namespace to the objects it affects
	for _, e := range joined.Unwrap() {
		var objErr *k8s.ObjectError
		if !errors.As(e, &objErr) {
			return applyerr.Map(err, where)
		}
		var l diag.List
		if !errors.As(applyerr.Map(e, where), &l) {
			return applyerr.Map(err, where)
		}
		if name, ok := applyerr.MissingNamespace(e); ok && len(l) == 1 && l[0].Code == diag.CodeNamespaceNotFound {
			count[name]++
			if count[name] > 1 {
				continue
			}
			missing = append(missing, name)
			at[name] = len(list)
		}
		list = append(list, l...)
	}
	for _, name := range missing {
		noun := "objects"
		if count[name] == 1 {
			noun = "object"
		}
		list[at[name]].Message += fmt.Sprintf(" (affects %d %s)", count[name], noun)
	}
	return list
}

func writeApplyOutput(cmd *cobra.Command, resources []k8s.Resource, format string) error {
	if format == "" {
		return nil
	}
	out, err := output.Serialize(toOutputResources(resources), format)
	if err != nil {
		return fmt.Errorf("serialization failed: %w", err)
	}
	fmt.Fprint(cmd.OutOrStdout(), out)
	return nil
}

func ensureApplyNamespace(ctx context.Context, cluster k8s.Cluster, namespace string, createNamespace bool) error {
	if !createNamespace || namespace == "" {
		return nil
	}
	if err := cluster.EnsureNamespace(ctx, namespace); err != nil {
		return fmt.Errorf("ensuring namespace %q: %w", namespace, err)
	}
	return nil
}
