package k8s

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/cloudticon/ct/pkg/manifest"
	"github.com/fatih/color"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// ResourceRef identifies a Kubernetes resource by API version, kind, name and optional namespace.
type ResourceRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace,omitempty"`
	// UID is the object's UID when ct last applied it (inventory only).
	UID string `json:"uid,omitempty"`
}

// del deletes the objects of refs that belong to release, in a safe order
// (namespaced objects first, then Namespaces, inventory ConfigMaps last),
// and continues past failures. The inventory only says where to look: each
// object is read first, left alone unless its instance label names the
// release, and deleted with a UID precondition, so an object re-created by
// someone else in the meantime is never removed. It returns how many objects
// it deleted.
func (c *client) del(ctx context.Context, refs []ResourceRef, release, releaseNS string) (int, error) {
	var errs []error
	deleted := 0
	for _, ref := range orderForDelete(refs) {
		ok, err := c.deleteOwned(ctx, ref, release, releaseNS)
		if err != nil {
			errs = append(errs, err)
		}
		if ok {
			deleted++
		}
	}
	if len(errs) == 0 {
		return deleted, nil
	}
	return deleted, fmt.Errorf("deleting resources: %w", errors.Join(errs...))
}

// targetClient returns the dynamic client and namespace for ref.
func (c *client) targetClient(ref ResourceRef) (dynamic.ResourceInterface, string, error) {
	info, err := c.resolveResourceInfo(ref.APIVersion, ref.Kind)
	if err != nil {
		return nil, "", fmt.Errorf("resolving resource info for %s %s: %w", ref.APIVersion, ref.Kind, err)
	}
	if !info.Namespaced {
		return c.Dynamic.Resource(info.GVR), "", nil
	}
	ns := ref.Namespace
	if ns == "" {
		ns = c.Namespace
	}
	return c.Dynamic.Resource(info.GVR).Namespace(ns), ns, nil
}

// ownedLive returns the live object of ref when it exists and belongs to
// release, nil otherwise (missing, or owned by someone else).
func (c *client) ownedLive(ctx context.Context, ref ResourceRef, release, releaseNS string) (*unstructured.Unstructured, error) {
	dyn, _, err := c.targetClient(ref)
	if err != nil {
		var unknown *UnknownKindError
		if errors.As(err, &unknown) {
			return nil, nil // the kind is gone (its CRD was deleted), so is the object
		}
		return nil, err
	}
	live, err := dyn.Get(ctx, ref.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s %q: %w", ref.Kind, ref.Name, err)
	}
	if !ownedBy(live, release, releaseNS) || (ref.UID != "" && string(live.GetUID()) != ref.UID) {
		return nil, nil
	}
	return live, nil
}

func (c *client) deleteOwned(ctx context.Context, ref ResourceRef, release, releaseNS string) (bool, error) {
	dyn, ns, err := c.targetClient(ref)
	if err != nil {
		var unknown *UnknownKindError
		if errors.As(err, &unknown) {
			log.Printf("%s %s/%s", color.YellowString("already deleted"), ref.Kind, ref.Name)
			return false, nil
		}
		return false, err
	}
	where := ref.Kind + "/" + ref.Name
	if ns != "" {
		where += " in namespace " + ns
	}
	live, err := dyn.Get(ctx, ref.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		log.Printf("%s %s", color.YellowString("already deleted"), where)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading %s %q: %w", ref.Kind, ref.Name, err)
	}
	if !ownedBy(live, release, releaseNS) {
		who := "no ct release"
		if owner := live.GetLabels()[instanceLabelKey]; owner != "" {
			who = "release " + owner
			if ns := live.GetAnnotations()[releaseNamespaceAnnotation]; ns != "" {
				who += " in namespace " + ns
			}
		}
		log.Printf("%s %s: it belongs to %s, not %s", color.YellowString("left in place"), where, who, release)
		return false, nil
	}
	if ref.UID != "" && string(live.GetUID()) != ref.UID {
		log.Printf("%s %s: it was deleted and re-created since ct applied it", color.YellowString("left in place"), where)
		return false, nil
	}
	uid := live.GetUID()
	err = dyn.Delete(ctx, ref.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	switch {
	case apierrors.IsNotFound(err):
		log.Printf("%s %s", color.YellowString("already deleted"), where)
		return false, nil
	case apierrors.IsConflict(err):
		log.Printf("%s %s: it was replaced while ct was deleting it", color.YellowString("left in place"), where)
		return false, nil
	case err != nil:
		return false, fmt.Errorf("deleting %s %q: %w", ref.Kind, ref.Name, err)
	}
	log.Printf("%s %s", color.HiRedString("deleted"), where)
	return true, nil
}

// OrderForDelete returns resources in the order DeleteRelease removes them.
func OrderForDelete(resources []ResourceRef) []ResourceRef {
	return orderForDelete(resources)
}

func orderForDelete(resources []ResourceRef) []ResourceRef {
	if len(resources) == 0 {
		return []ResourceRef{}
	}

	regular := make([]ResourceRef, 0, len(resources))
	namespaces := make([]ResourceRef, 0)
	inventoryConfigMaps := make([]ResourceRef, 0)

	for _, ref := range resources {
		switch {
		case isInventoryConfigMap(ref):
			inventoryConfigMaps = append(inventoryConfigMaps, ref)
		case isNamespaceResource(ref):
			namespaces = append(namespaces, ref)
		default:
			regular = append(regular, ref)
		}
	}

	// Undo the install order: custom resources first (while their CRD and
	// controller still exist), then known kinds in reverse install order.
	sort.SliceStable(regular, func(i, j int) bool {
		ri, iok := manifest.InstallRank(regular[i].APIVersion, regular[i].Kind)
		rj, jok := manifest.InstallRank(regular[j].APIVersion, regular[j].Kind)
		if iok != jok {
			return !iok
		}
		return iok && ri > rj
	})

	ordered := make([]ResourceRef, 0, len(resources))
	ordered = append(ordered, regular...)
	ordered = append(ordered, namespaces...)
	ordered = append(ordered, inventoryConfigMaps...)
	return ordered
}

func isNamespaceResource(ref ResourceRef) bool {
	return ref.APIVersion == "v1" && ref.Kind == "Namespace"
}

func isInventoryConfigMap(ref ResourceRef) bool {
	return ref.APIVersion == "v1" && ref.Kind == "ConfigMap" && strings.HasPrefix(ref.Name, inventoryCMPrefix)
}
