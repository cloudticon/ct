package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/manifest"
	"github.com/fatih/color"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Release lifecycle: apply orchestrator, inventory storage, prune, label
// injection, and namespace bootstrap. The pieces share a labelling scheme
// ("managed-by=ct" + "ct.cloudticon.com/instance=<release>") so they live
// together — splitting them across files would scatter related constants
// and require cross-file lookups during reads.

const (
	managedByLabelKey = "app.kubernetes.io/managed-by"
	managedByLabelVal = "ct"
	instanceLabelKey  = "ct.cloudticon.com/instance"
	inventoryDataKey  = "resources"
	inventoryCMPrefix = "ct-inventory-"
	// releaseNamespaceAnnotation holds the namespace of the release (its
	// inventory) that applied an object: releases are per namespace, so two
	// releases named alike in two namespaces must not own each other's
	// cluster-scoped objects.
	releaseNamespaceAnnotation = "ct.cloudticon.com/release-namespace"
)

// ReleaseInfo summarizes a release tracked in inventory.
type ReleaseInfo struct {
	Name      string `json:"name" yaml:"name"`
	Namespace string `json:"namespace" yaml:"namespace"`
	Resources int    `json:"resources" yaml:"resources"`
}

// applyRelease performs a full release cycle: load existing inventory,
// apply resources, prune orphans, save updated inventory.
func (c *client) applyRelease(ctx context.Context, namespace, releaseName string, resources []Resource, opts ApplyOpts) error {
	if releaseName == "" {
		return errors.New("loading inventory: release name is required")
	}
	lockNs, err := resolveInventoryNamespace(c, namespace)
	if err != nil {
		return fmt.Errorf("loading inventory: %w", err)
	}
	unlock, err := acquireLease(ctx, c, lockNs, releaseName)
	if err != nil {
		return err
	}
	defer unlock()
	opts.releaseNamespace = lockNs

	inv, err := loadInventoryState(ctx, c, namespace, releaseName)
	if err != nil {
		return fmt.Errorf("loading inventory: %w", err)
	}
	oldRefs := inv.Refs

	newRefs, err := resourcesToRefs(resources)
	if err != nil {
		return fmt.Errorf("building resource refs: %w", err)
	}

	defaultNs := namespace
	if defaultNs == "" {
		defaultNs = c.Namespace
	}
	orphaned := computeOrphaned(oldRefs, newRefs, defaultNs)
	if err := checkEmptyRender(resources, orphaned); err != nil {
		return err
	}
	prune, keep := splitPrunable(orphaned, opts.PruneNamespaces, opts.PruneCRDs)
	for _, ref := range keep {
		log.Printf("%s %s/%s (the release no longer renders it; pass %s to prune it)", color.YellowString("kept"), ref.Kind, ref.Name, pruneFlag(ref))
	}

	// Track old+new before touching the cluster: if apply fails halfway, the
	// objects it already created stay in the inventory and a later run can
	// still prune them. A first install skips this, because the release may
	// create the namespace the inventory lives in.
	if added := computeOrphaned(newRefs, oldRefs, defaultNs); len(added) > 0 && len(oldRefs) > 0 {
		inv.Refs = append(append([]ResourceRef{}, oldRefs...), added...)
		if err := saveInventoryState(ctx, c, namespace, releaseName, inv); err != nil {
			return fmt.Errorf("saving inventory: %w", err)
		}
	}

	uids := map[string]string{}
	if err := c.applyCollect(ctx, resources, releaseName, opts, uids); err != nil {
		if apierrors.IsForbidden(err) && len(inv.Refs) > len(oldRefs) {
			// A refused object does not exist. Tracking it would fail every
			// later prune: whoever may not create a kind often may not read it.
			applied := oldRefs
			for _, ref := range inv.Refs[len(oldRefs):] {
				if uids[resourceRefKey(ref, defaultNs)] != "" {
					applied = append(applied, ref)
				}
			}
			inv.Refs = applied
			if saveErr := saveInventoryState(ctx, c, namespace, releaseName, inv); saveErr != nil {
				err = errors.Join(err, fmt.Errorf("saving inventory: %w", saveErr))
			}
		}
		return fmt.Errorf("applying resources: %w", err)
	}
	for i := range newRefs {
		newRefs[i].UID = uids[resourceRefKey(newRefs[i], defaultNs)]
	}

	if len(prune) > 0 {
		log.Printf("%s %d orphaned resource(s)", color.HiRedString("pruning"), len(prune))
		if _, err := c.del(ctx, prune, releaseName, lockNs); err != nil {
			return fmt.Errorf("pruning orphaned resources: %w", err)
		}
	}

	// Kept objects stay in the inventory, so a later run with the opt-in
	// flag can still prune them.
	inv.Refs = append(newRefs, keep...)
	if err := saveInventoryState(ctx, c, namespace, releaseName, inv); err != nil {
		return fmt.Errorf("saving inventory: %w", err)
	}

	return nil
}

// checkEmptyRender refuses to prune everything because a render came out
// empty (a wrong directory, a values file that turns everything off).
func checkEmptyRender(resources []Resource, orphans []ResourceRef) error {
	if len(resources) > 0 || len(orphans) == 0 {
		return nil
	}
	return diag.List{{
		Code:    diag.CodeEmptyRender,
		Message: fmt.Sprintf("the render has no objects; applying it would prune all %d object(s) of the release", len(orphans)),
		Hint:    "check the source directory and values; to remove the release on purpose, use `ct delete`",
	}}
}

// splitPrunable separates the Namespaces and CRDs among refs, unless their
// deletion is allowed: deleting either deletes everything inside it.
func splitPrunable(refs []ResourceRef, namespaces, crds bool) (prune, keep []ResourceRef) {
	for _, ref := range refs {
		switch {
		case isNamespaceResource(ref) && !namespaces, isCRD(ref) && !crds:
			keep = append(keep, ref)
		default:
			prune = append(prune, ref)
		}
	}
	return prune, keep
}

func isCRD(ref ResourceRef) bool {
	return manifest.Group(ref.APIVersion) == "apiextensions.k8s.io" && ref.Kind == "CustomResourceDefinition"
}

func pruneFlag(ref ResourceRef) string {
	if isCRD(ref) {
		return "--prune-crds"
	}
	return "--prune-namespaces"
}

// ensureNamespace creates the namespace if it does not exist, tagging it with
// the ct managed-by label.
func ensureNamespace(ctx context.Context, c *client, namespace string) error {
	if c == nil || c.CoreV1 == nil {
		return errors.New("k8s client is required")
	}
	if namespace == "" {
		return errors.New("namespace is required")
	}

	_, err := c.CoreV1.Namespaces().Get(ctx, namespace, metav1.GetOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("getting namespace %q: %w", namespace, err)
	}

	_, err = c.CoreV1.Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: namespace,
			Labels: map[string]string{
				managedByLabelKey: managedByLabelVal,
			},
		},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating namespace %q: %w", namespace, err)
	}

	return nil
}

// --- Inventory CRUD ---

func saveInventory(ctx context.Context, c *client, namespace, releaseName string, resources []Resource) error {
	refs, err := resourcesToRefs(resources)
	if err != nil {
		return err
	}
	return saveInventoryRefs(ctx, c, namespace, releaseName, refs)
}

// inventoryState is an inventory as read: its refs and the ConfigMap's
// resourceVersion, so the write fails if someone changed it in between.
type inventoryState struct {
	Refs            []ResourceRef
	Exists          bool
	ResourceVersion string
}

func saveInventoryRefs(ctx context.Context, c *client, namespace, releaseName string, refs []ResourceRef) error {
	inv, err := loadInventoryState(ctx, c, namespace, releaseName)
	if err != nil {
		return err
	}
	inv.Refs = refs
	return saveInventoryState(ctx, c, namespace, releaseName, inv)
}

// saveInventoryState writes inv.Refs: Create when the inventory did not
// exist, otherwise Update with the resourceVersion it was read at. It
// updates inv to the written state.
func saveInventoryState(ctx context.Context, c *client, namespace, releaseName string, inv *inventoryState) error {
	if c == nil || c.CoreV1 == nil {
		return errors.New("k8s client is required")
	}
	if releaseName == "" {
		return errors.New("release name is required")
	}
	targetNamespace, err := resolveInventoryNamespace(c, namespace)
	if err != nil {
		return err
	}
	refs := inv.Refs
	if refs == nil {
		refs = []ResourceRef{}
	}
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return fmt.Errorf("marshaling inventory refs: %w", err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:            inventoryConfigMapName(releaseName),
			Namespace:       targetNamespace,
			ResourceVersion: inv.ResourceVersion,
			Labels: map[string]string{
				managedByLabelKey: managedByLabelVal,
				instanceLabelKey:  releaseName,
			},
		},
		Data: map[string]string{inventoryDataKey: string(refsJSON)},
	}
	var saved *corev1.ConfigMap
	if inv.Exists {
		saved, err = c.CoreV1.ConfigMaps(targetNamespace).Update(ctx, cm, metav1.UpdateOptions{FieldManager: FieldManager(releaseName)})
	} else {
		cm.ResourceVersion = ""
		saved, err = c.CoreV1.ConfigMaps(targetNamespace).Create(ctx, cm, metav1.CreateOptions{FieldManager: FieldManager(releaseName)})
	}
	if apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("saving inventory configmap: the inventory changed while ct was applying (another ct run?); apply again: %w", err)
	}
	if err != nil {
		return fmt.Errorf("saving inventory configmap: %w", err)
	}
	inv.Exists = true
	if saved != nil {
		inv.ResourceVersion = saved.ResourceVersion
	}
	return nil
}

func loadInventory(ctx context.Context, c *client, namespace, releaseName string) ([]ResourceRef, error) {
	inv, err := loadInventoryState(ctx, c, namespace, releaseName)
	if err != nil {
		return nil, err
	}
	return inv.Refs, nil
}

func loadInventoryState(ctx context.Context, c *client, namespace, releaseName string) (*inventoryState, error) {
	if c == nil || c.CoreV1 == nil {
		return nil, errors.New("k8s client is required")
	}
	if releaseName == "" {
		return nil, errors.New("release name is required")
	}

	targetNamespace, err := resolveInventoryNamespace(c, namespace)
	if err != nil {
		return nil, err
	}

	cm, err := c.CoreV1.ConfigMaps(targetNamespace).Get(ctx, inventoryConfigMapName(releaseName), metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return &inventoryState{Refs: []ResourceRef{}}, nil
		}
		return nil, fmt.Errorf("loading inventory configmap: %w", err)
	}

	inv := &inventoryState{Refs: []ResourceRef{}, Exists: true, ResourceVersion: cm.ResourceVersion}
	raw := cm.Data[inventoryDataKey]
	if raw == "" {
		return inv, nil
	}
	if err := json.Unmarshal([]byte(raw), &inv.Refs); err != nil {
		return nil, fmt.Errorf("unmarshaling inventory resources: %w", err)
	}
	return inv, nil
}

func deleteInventory(ctx context.Context, c *client, namespace, releaseName string) error {
	if c == nil || c.CoreV1 == nil {
		return errors.New("k8s client is required")
	}
	if releaseName == "" {
		return errors.New("release name is required")
	}

	targetNamespace, err := resolveInventoryNamespace(c, namespace)
	if err != nil {
		return err
	}

	err = c.CoreV1.ConfigMaps(targetNamespace).Delete(ctx, inventoryConfigMapName(releaseName), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting inventory configmap: %w", err)
	}

	return nil
}

func listReleases(ctx context.Context, c *client, namespace string, allNamespaces bool) ([]ReleaseInfo, error) {
	if c == nil || c.CoreV1 == nil {
		return nil, errors.New("k8s client is required")
	}

	targetNamespace := ""
	if !allNamespaces {
		var err error
		targetNamespace, err = resolveInventoryNamespace(c, namespace)
		if err != nil {
			return nil, err
		}
	}

	cmList, err := c.CoreV1.ConfigMaps(targetNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: managedByLabelKey + "=" + managedByLabelVal,
	})
	if err != nil {
		return nil, fmt.Errorf("listing inventory configmaps: %w", err)
	}

	releases := make([]ReleaseInfo, 0, len(cmList.Items))
	for _, cm := range cmList.Items {
		// ConfigMaps a release renders carry the same labels as its
		// inventory; only ct-inventory-* ones are inventories.
		releaseName := cm.Labels[instanceLabelKey]
		if releaseName == "" || !strings.HasPrefix(cm.Name, inventoryCMPrefix) {
			continue
		}

		resourceCount := 0
		rawResources := cm.Data[inventoryDataKey]
		if rawResources != "" {
			var refs []json.RawMessage
			if err := json.Unmarshal([]byte(rawResources), &refs); err != nil {
				return nil, fmt.Errorf("unmarshaling inventory resources for %s/%s: %w", cm.Namespace, cm.Name, err)
			}
			resourceCount = len(refs)
		}

		releases = append(releases, ReleaseInfo{
			Name:      releaseName,
			Namespace: cm.Namespace,
			Resources: resourceCount,
		})
	}

	sort.Slice(releases, func(i, j int) bool {
		if releases[i].Namespace == releases[j].Namespace {
			return releases[i].Name < releases[j].Name
		}
		return releases[i].Namespace < releases[j].Namespace
	})

	return releases, nil
}

func inventoryConfigMapName(releaseName string) string {
	return inventoryCMPrefix + releaseName
}

func resolveInventoryNamespace(c *client, namespace string) (string, error) {
	if namespace != "" {
		return namespace, nil
	}
	if c.Namespace != "" {
		return c.Namespace, nil
	}
	return "", errors.New("namespace is required")
}

// resourcesToRefs builds a ResourceRef slice from raw manifests, validating
// apiVersion/kind/metadata.name on each.
func resourcesToRefs(resources []Resource) ([]ResourceRef, error) {
	refs := make([]ResourceRef, 0, len(resources))
	for i, resource := range resources {
		apiVersion, ok := resource["apiVersion"].(string)
		if !ok || apiVersion == "" {
			return nil, fmt.Errorf("resource %d has invalid apiVersion", i)
		}
		kind, ok := resource["kind"].(string)
		if !ok || kind == "" {
			return nil, fmt.Errorf("resource %d has invalid kind", i)
		}

		metadata, _ := resource["metadata"].(map[string]interface{})
		name, _ := metadata["name"].(string)
		if name == "" {
			return nil, fmt.Errorf("resource %d has invalid metadata.name", i)
		}

		namespace, _ := metadata["namespace"].(string)
		refs = append(refs, ResourceRef{
			APIVersion: apiVersion,
			Kind:       kind,
			Name:       name,
			Namespace:  namespace,
		})
	}

	return refs, nil
}

// --- Prune (orphan detection) ---

// computeOrphaned returns refs that existed before but are no longer present.
// Refs are compared by server-side identity: API group (not version), kind,
// namespace (an empty one means defaultNamespace) and name. Comparing raw
// apiVersions and namespaces pruned the object just applied when an HPA
// moved from autoscaling/v1 to v2 or a release gained an explicit -n.
func computeOrphaned(oldRefs, newRefs []ResourceRef, defaultNamespace string) []ResourceRef {
	if len(oldRefs) == 0 {
		return []ResourceRef{}
	}

	newSet := make(map[string]struct{}, len(newRefs))
	for _, ref := range newRefs {
		newSet[resourceRefKey(ref, defaultNamespace)] = struct{}{}
	}

	orphaned := make([]ResourceRef, 0)
	seen := make(map[string]struct{}, len(oldRefs))
	for _, ref := range oldRefs {
		key := resourceRefKey(ref, defaultNamespace)
		if _, alreadyAdded := seen[key]; alreadyAdded {
			continue
		}
		seen[key] = struct{}{}

		if _, exists := newSet[key]; !exists {
			orphaned = append(orphaned, ref)
		}
	}

	return orphaned
}

func resourceRefKey(ref ResourceRef, defaultNamespace string) string {
	ns := ref.Namespace
	switch {
	case manifest.IsClusterScoped(ref.APIVersion, ref.Kind):
		ns = ""
	case ns == "":
		ns = defaultNamespace
	}
	return fmt.Sprintf("%s|%s|%s|%s", manifest.Group(ref.APIVersion), ref.Kind, ns, ref.Name)
}

// --- Label injection ---

// InjectReleaseLabels sets the release's instance label on each resource and
// defaults app.kubernetes.io/managed-by to ct.
func InjectReleaseLabels(resources []Resource, releaseName string) []Resource {
	if len(resources) == 0 {
		return []Resource{}
	}

	labeled := make([]Resource, 0, len(resources))
	for _, resource := range resources {
		resourceCopy := cloneMap(resource)

		metadata := map[string]interface{}{}
		if existingMetadata, ok := resourceCopy["metadata"].(map[string]interface{}); ok {
			metadata = cloneMap(existingMetadata)
		}

		labels := map[string]interface{}{}
		if existingLabels, ok := metadata["labels"].(map[string]interface{}); ok {
			labels = cloneMap(existingLabels)
		}

		if _, exists := labels[managedByLabelKey]; !exists {
			labels[managedByLabelKey] = managedByLabelVal
		}
		// Ownership (prune, delete, adoption) is decided by this label, so
		// ct's value always wins over one set in the code.
		labels[instanceLabelKey] = releaseName

		metadata["labels"] = labels
		resourceCopy["metadata"] = metadata
		labeled = append(labeled, resourceCopy)
	}

	return labeled
}

func cloneMap(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return map[string]interface{}{}
	}

	cloned := make(map[string]interface{}, len(src))
	for k, v := range src {
		cloned[k] = v
	}

	return cloned
}
