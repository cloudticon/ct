package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/cloudticon/ct/api/v1alpha1"
)

// lastGoodImageKey is the key of the pinned image reference in the last-good
// ConfigMap, lastGoodRefKey the key of the image reference as the render saw
// it (spec.image, written to the package annotation); the values are under
// valuesKey.
const (
	lastGoodImageKey = "image"
	lastGoodRefKey   = "ref"
)

func lastGoodName(release string) string { return release + "-ct-last-good" }

// valuesHashOf is the hash of a values file in the form sha256:<hex>, the
// same as valuesData computes for spec.values.
func valuesHashOf(values string) string {
	sum := sha256.Sum256([]byte(values))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// splitImage strips a trailing @digest from image and splits off the tag (the
// part after the last ':' that follows the last '/').
func splitImage(image string) (repo, tag string) {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	slash := strings.LastIndex(image, "/")
	if colon := strings.LastIndex(image, ":"); colon > slash {
		return image[:colon], image[colon+1:]
	}
	return image, ""
}

// imageTag is the tag of image used in the artifact revision, "latest" when
// the reference has none.
func imageTag(image string) string {
	if _, tag := splitImage(image); tag != "" {
		return tag
	}
	return "latest"
}

// pinnedRef is the repository of image at digest: repo@sha256:….
func pinnedRef(image, digest string) string {
	repo, _ := splitImage(image)
	return repo + "@" + digest
}

// saveLastGood records the values, pinned image and package reference of a
// successful render in the <name>-ct-last-good ConfigMap.
func (r *Reconciler) saveLastGood(ctx context.Context, rel *v1alpha1.CtRelease, values, image, ref string) error {
	want := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:            lastGoodName(rel.Name),
			Namespace:       rel.Namespace,
			Labels:          map[string]string{labelManagedBy: managedBy, LabelRelease: releaseLabel(rel.Name)},
			OwnerReferences: []metav1.OwnerReference{ownerRef(rel)},
		},
		Data: map[string]string{valuesKey: values, lastGoodImageKey: image, lastGoodRefKey: ref},
	}
	cur := &corev1.ConfigMap{}
	err := r.Client.Get(ctx, client.ObjectKeyFromObject(want), cur)
	if apierrors.IsNotFound(err) {
		if err := r.Client.Create(ctx, want); err != nil {
			return fmt.Errorf("create last-good ConfigMap: %w", err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if equality.Semantic.DeepEqual(cur.Data, want.Data) && equality.Semantic.DeepEqual(cur.OwnerReferences, want.OwnerReferences) {
		return nil
	}
	cur.Data = want.Data
	cur.Labels = want.Labels
	cur.OwnerReferences = want.OwnerReferences
	if err := r.Client.Update(ctx, cur); err != nil {
		return fmt.Errorf("update last-good ConfigMap: %w", err)
	}
	return nil
}

// RestoreLastGood brings artifacts back after a restart, when the store is
// empty. For every CtRelease with a recorded last good render whose current
// spec is not rendered (Rendered is not True for its generation), or that
// is suspended, it starts a Job that renders that last good state again
// (pinned image and saved values). The current spec of every such CtRelease
// is rendered again afterwards, once it is not suspended. Call it once at
// startup, before the controller starts reconciling. A restore that fails
// for one CtRelease does not fail the pass: that release is retried by
// Reconcile and is not rendered before it succeeds. Only a failure to list
// the CtReleases is returned.
func (r *Reconciler) RestoreLastGood(ctx context.Context) error {
	var list v1alpha1.CtReleaseList
	if err := r.Client.List(ctx, &list); err != nil {
		return fmt.Errorf("list CtReleases: %w", err)
	}
	for i := range list.Items {
		rel := &list.Items[i]
		if rel.Status.LastRenderedImage == "" || !rel.DeletionTimestamp.IsZero() {
			continue
		}
		if err := r.restore(ctx, rel); err != nil {
			// Only this release waits: Reconcile retries its restore with
			// backoff and renders nothing for it until that succeeds.
			log.Log.Error(err, "restoring last good state failed", "release", client.ObjectKeyFromObject(rel))
			r.markPendingRestore(client.ObjectKeyFromObject(rel), true)
		}
	}
	return nil
}

func (r *Reconciler) markPendingRestore(key types.NamespacedName, pending bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !pending {
		delete(r.pendingRestore, key)
		return
	}
	if r.pendingRestore == nil {
		r.pendingRestore = map[types.NamespacedName]bool{}
	}
	r.pendingRestore[key] = true
}

func (r *Reconciler) restorePending(key types.NamespacedName) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pendingRestore[key]
}

func (r *Reconciler) restore(ctx context.Context, rel *v1alpha1.CtRelease) error {
	cm := &corev1.ConfigMap{}
	err := r.Client.Get(ctx, types.NamespacedName{Namespace: rel.Namespace, Name: lastGoodName(rel.Name)}, cm)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if owner := metav1.GetControllerOf(cm); owner == nil || owner.UID != rel.UID {
		// Left by an earlier CtRelease of the same name: not this one's state.
		log.FromContext(ctx).Info("ignoring a last-good ConfigMap of another CtRelease", "configMap", cm.Name)
		return nil
	}
	image := cm.Data[lastGoodImageKey]
	if image == "" {
		return nil
	}
	jobs, err := r.renderJobs(ctx, rel)
	if err != nil {
		return err
	}
	if len(jobs) > 0 {
		// A render is already under way; it publishes on its own.
		return nil
	}
	// A current spec that rendered before the restart gives its artifact
	// back by rendering again; only otherwise is the last good state needed.
	// A suspended CtRelease renders no current spec, so it always restores.
	if !renderedCurrent(rel) || rel.Spec.Suspend {
		if err := r.ensureIsolation(ctx, rel.Namespace); err != nil {
			return err
		}
		breaches, err := r.isolationBreaches(ctx, rel)
		if err != nil {
			return err
		}
		if len(breaches) > 0 {
			msg := isolationMessage(breaches)
			r.event(rel, corev1.EventTypeWarning, v1alpha1.ReasonIsolationBroken, "restore not started: "+msg)
			return errors.New(msg)
		}
		attempt := restorePrefix + strconv.FormatInt(rel.Generation, 10)
		ref := cm.Data[lastGoodRefKey]
		if ref == "" {
			ref = image
		}
		if err := r.createRenderJob(ctx, rel, image, ref, cm.Data[valuesKey], attempt); err != nil {
			return err
		}
	}
	r.mu.Lock()
	if r.rerender == nil {
		r.rerender = map[types.NamespacedName]bool{}
	}
	r.rerender[client.ObjectKeyFromObject(rel)] = true
	r.mu.Unlock()
	return nil
}
