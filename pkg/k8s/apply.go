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
		live = nil
	case err != nil:
		return "", &ObjectError{Object: res, Err: err}
	default:
		if err := checkOwner(live, release, opts); err != nil {
			return "", &ObjectError{Object: res, Err: err}
		}
	}
	obj = withReleaseNamespace(obj, opts.releaseNamespace)

	data, err := json.Marshal(obj.Object)
	if err != nil {
		return "", fmt.Errorf("marshaling %s %q: %w", obj.GetKind(), obj.GetName(), err)
	}
	applied, err := serverSideApply(ctx, dynClient, obj.GetName(), data, release, opts, false)
	if err != nil {
		return "", &ObjectError{Object: res, Err: err}
	}

	if live != nil && hasLegacyApplyManager(live) {
		releaseLegacyFields(ctx, dynClient, obj)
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
	if opts.Adopt || ownedBy(live, release, opts.releaseNamespace) || (owner == "" && labels[managedByLabelKey] == managedByLabelVal) {
		return nil
	}
	if owner != "" && owner == release {
		owner = live.GetAnnotations()[releaseNamespaceAnnotation] + "/" + owner
	}
	return &NotOwnedError{Owner: owner}
}

// ownedBy reports whether obj belongs to the release named release in
// namespace releaseNS: its instance label names the release and, when the
// object records a release namespace (objects applied by older ct do not),
// that namespace matches.
func ownedBy(obj *unstructured.Unstructured, release, releaseNS string) bool {
	if obj.GetLabels()[instanceLabelKey] != release {
		return false
	}
	recorded := obj.GetAnnotations()[releaseNamespaceAnnotation]
	return recorded == "" || releaseNS == "" || recorded == releaseNS
}

// withReleaseNamespace returns obj with the release namespace annotation.
func withReleaseNamespace(obj *unstructured.Unstructured, ns string) *unstructured.Unstructured {
	if ns == "" {
		return obj
	}
	out := obj.DeepCopy()
	ann := out.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[releaseNamespaceAnnotation] = ns
	out.SetAnnotations(ann)
	return out
}

// hasLegacyApplyManager reports whether the single field manager of older ct
// still owns fields of obj.
func hasLegacyApplyManager(obj *unstructured.Unstructured) bool {
	for _, mf := range obj.GetManagedFields() {
		if mf.Manager == legacyFieldManager && mf.Operation == metav1.ManagedFieldsOperationApply {
			return true
		}
	}
	return false
}

// releaseLegacyFields applies an empty object as the legacy manager "ct",
// which gives up every field it owned. Fields the release still sets are
// owned by its own manager by now; the rest, which the code no longer sets,
// are removed, as they would have been without the manager change.
func releaseLegacyFields(ctx context.Context, dyn dynamic.ResourceInterface, obj *unstructured.Unstructured) {
	meta := map[string]interface{}{"name": obj.GetName()}
	if ns := obj.GetNamespace(); ns != "" {
		meta["namespace"] = ns
	}
	data, err := json.Marshal(map[string]interface{}{"apiVersion": obj.GetAPIVersion(), "kind": obj.GetKind(), "metadata": meta})
	if err != nil {
		return
	}
	force := false
	if _, err := dyn.Patch(ctx, obj.GetName(), types.ApplyPatchType, data, metav1.PatchOptions{FieldManager: legacyFieldManager, Force: &force}); err != nil {
		log.Printf("%s %s/%s: could not release the fields of the old field manager %q: %v", color.YellowString("warning"), obj.GetKind(), obj.GetName(), legacyFieldManager, err)
	}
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
