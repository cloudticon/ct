package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/cloudticon/ct/pkg/manifest"
	"github.com/fatih/color"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

type Resource = map[string]interface{}

// crdEstablishTimeout bounds how long apply waits for discovery to serve a
// kind whose CRD was applied earlier in the same run.
var (
	crdEstablishTimeout = 30 * time.Second
	crdPollInterval     = 500 * time.Millisecond
)

// apply server-side-applies resources in Helm install order (namespaces and
// CRDs first). Custom resources whose CRD is part of the same release wait
// until the API server starts serving the new kind.
func (c *client) apply(ctx context.Context, resources []Resource, release string, opts ApplyOpts) error {
	return c.applyCollect(ctx, resources, release, opts, nil)
}

// applyCollect is apply that records the UID of every applied object in
// uids (when non-nil), keyed by resourceRefKey with c.Namespace as default.
func (c *client) applyCollect(ctx context.Context, resources []Resource, release string, opts ApplyOpts, uids map[string]string) error {
	ordered := slices.Clone(resources)
	manifest.SortForApply(ordered)

	newKinds := map[string]bool{}
	for _, res := range ordered {
		uid, err := c.applyOne(ctx, res, newKinds, release, opts)
		if err != nil {
			return err
		}
		if uids != nil && uid != "" {
			if ref, err := resourcesToRefs([]Resource{res}); err == nil {
				uids[resourceRefKey(ref[0], c.Namespace)] = uid
			}
		}
		if groupKind, ok := crdGroupKind(res); ok {
			newKinds[groupKind] = true
		}
	}
	return nil
}

// crdGroupKind returns "group/Kind" served by a CustomResourceDefinition.
func crdGroupKind(res Resource) (string, bool) {
	if res["kind"] != "CustomResourceDefinition" {
		return "", false
	}
	spec, _ := res["spec"].(map[string]interface{})
	group, _ := spec["group"].(string)
	names, _ := spec["names"].(map[string]interface{})
	kind, _ := names["kind"].(string)
	if group == "" || kind == "" {
		return "", false
	}
	return group + "/" + kind, true
}

func (c *client) applyOne(ctx context.Context, res Resource, newKinds map[string]bool, release string, opts ApplyOpts) (string, error) {
	obj := toUnstructured(res)

	info, err := c.resolveResourceInfo(obj.GetAPIVersion(), obj.GetKind())
	if err != nil && newKinds[manifest.Group(obj.GetAPIVersion())+"/"+obj.GetKind()] {
		info, err = c.waitForKind(ctx, obj.GetAPIVersion(), obj.GetKind())
	}
	if err != nil {
		var unknown *UnknownKindError
		if errors.As(err, &unknown) {
			return "", &ObjectError{Object: res, Err: err}
		}
		return "", fmt.Errorf("resolving resource info for %s %s: %w", obj.GetAPIVersion(), obj.GetKind(), err)
	}

	var dynClient dynamic.ResourceInterface
	if info.Namespaced {
		ns := obj.GetNamespace()
		if ns == "" {
			ns = c.Namespace
		}
		dynClient = c.Dynamic.Resource(info.GVR).Namespace(ns)
	} else {
		dynClient = c.Dynamic.Resource(info.GVR)
	}

	live, err := dynClient.Get(ctx, obj.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return "", &ObjectError{Object: res, Err: err}
	default:
		if err := checkOwner(live, release, opts); err != nil {
			return "", &ObjectError{Object: res, Err: err}
		}
	}

	data, err := json.Marshal(obj.Object)
	if err != nil {
		return "", fmt.Errorf("marshaling %s %q: %w", obj.GetKind(), obj.GetName(), err)
	}
	applied, err := serverSideApply(ctx, dynClient, obj.GetName(), data, release, opts, false)
	if err != nil {
		return "", &ObjectError{Object: res, Err: err}
	}

	log.Printf("%s %s/%s", color.GreenString("applied"), obj.GetKind(), obj.GetName())
	if applied == nil {
		return "", nil
	}
	return string(applied.GetUID()), nil
}

// FieldManager is the server-side apply field manager of a release.
func FieldManager(release string) string {
	return "ct-" + release
}

// legacyFieldManager is the one field manager ct versions before per-release
// managers used for every release: its fields are ct's own.
const legacyFieldManager = "ct"

// checkOwner refuses to apply over an object the release does not own,
// unless opts.Adopt. An object ct labelled as managed without an instance
// (a namespace made by --create-namespace) counts as the release's.
func checkOwner(live *unstructured.Unstructured, release string, opts ApplyOpts) error {
	labels := live.GetLabels()
	owner := labels[instanceLabelKey]
	if opts.Adopt || owner == release || (owner == "" && labels[managedByLabelKey] == managedByLabelVal) {
		return nil
	}
	return &NotOwnedError{Owner: owner}
}

// serverSideApply patches with the release's field manager, forcing only
// with opts.ForceConflicts. A conflict only with the legacy "ct" manager is
// retried with force: those fields were written by an older ct.
func serverSideApply(ctx context.Context, dyn dynamic.ResourceInterface, name string, data []byte, release string, opts ApplyOpts, dryRun bool) (*unstructured.Unstructured, error) {
	patch := func(force bool) (*unstructured.Unstructured, error) {
		po := metav1.PatchOptions{FieldManager: FieldManager(release), Force: &force}
		if dryRun {
			po.DryRun = []string{metav1.DryRunAll}
		}
		return dyn.Patch(ctx, name, types.ApplyPatchType, data, po)
	}
	out, err := patch(opts.ForceConflicts)
	if err == nil || opts.ForceConflicts || !apierrors.IsConflict(err) {
		return out, err
	}
	conflict := fieldConflict(err)
	if conflict == nil {
		return nil, err
	}
	for _, m := range conflict.Managers {
		if m != legacyFieldManager {
			return nil, conflict
		}
	}
	return patch(true)
}

var conflictManagerRe = regexp.MustCompile(`conflict with "([^"]+)"`)

// fieldConflict reads the managers and fields of a server-side apply
// conflict, or nil when err is another kind of conflict.
func fieldConflict(err error) *FieldConflictError {
	var status *apierrors.StatusError
	if !errors.As(err, &status) || status.ErrStatus.Details == nil {
		return nil
	}
	managers := map[string]bool{}
	var fields []string
	for _, cause := range status.ErrStatus.Details.Causes {
		if cause.Type != metav1.CauseTypeFieldManagerConflict {
			continue
		}
		if m := conflictManagerRe.FindStringSubmatch(cause.Message); m != nil {
			managers[m[1]] = true
		}
		if cause.Field != "" {
			fields = append(fields, cause.Field)
		}
	}
	if len(managers) == 0 {
		return nil
	}
	out := &FieldConflictError{Fields: fields, Message: status.ErrStatus.Message}
	for m := range managers {
		out.Managers = append(out.Managers, m)
	}
	sort.Strings(out.Managers)
	sort.Strings(out.Fields)
	return out
}

// waitForKind polls discovery until a freshly created CRD's kind is served.
func (c *client) waitForKind(ctx context.Context, apiVersion, kind string) (*resourceInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, crdEstablishTimeout)
	defer cancel()
	for {
		info, err := c.resolveResourceInfo(apiVersion, kind)
		if err == nil {
			return info, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for CRD to serve %s %s: %w", apiVersion, kind, err)
		case <-time.After(crdPollInterval):
		}
	}
}

func toUnstructured(res Resource) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: res}
}

func (c *client) resolveResourceInfo(apiVersion, kind string) (*resourceInfo, error) {
	key := apiVersion + "/" + kind
	if info, ok := c.gvrCache[key]; ok {
		return info, nil
	}

	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return nil, fmt.Errorf("parsing apiVersion %q: %w", apiVersion, err)
	}

	resourceList, err := c.Discovery.ServerResourcesForGroupVersion(apiVersion)
	if apierrors.IsNotFound(err) {
		return nil, &UnknownKindError{APIVersion: apiVersion, Kind: kind, GroupVersionMissing: true}
	}
	if err != nil {
		return nil, fmt.Errorf("discovering resources for %s: %w", apiVersion, err)
	}

	for _, r := range resourceList.APIResources {
		if r.Kind == kind {
			info := &resourceInfo{
				GVR: schema.GroupVersionResource{
					Group:    gv.Group,
					Version:  gv.Version,
					Resource: r.Name,
				},
				Namespaced: r.Namespaced,
			}
			c.gvrCache[key] = info
			return info, nil
		}
	}

	return nil, &UnknownKindError{APIVersion: apiVersion, Kind: kind}
}
