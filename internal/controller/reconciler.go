package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/cloudticon/ct/api/v1alpha1"
)

const (
	// FinalizerArtifact keeps a CtRelease until its artifacts are removed
	// from the store.
	FinalizerArtifact = "ct.cloudticon.com/artifact"

	// annotationAttempt holds, on a CtRelease, the latest render attempt of
	// its spec ("<generation>-<n>", n counting from 1 per generation) and, on
	// a render Job, that Job's attempt ("<generation>-<n>" or
	// "restore-<generation>").
	annotationAttempt = "ct.cloudticon.com/render-attempt"
	// annotationStarted holds, on a render Job, when the controller created
	// it (RFC 3339); the render timeout counts from there.
	annotationStarted = "ct.cloudticon.com/started-at"

	restorePrefix   = "restore-"
	renderContainer = "render"

	// maxLogBytes caps how much of a render pod's log is read.
	maxLogBytes = 8 << 20
	// pullGrace is how long a pod may wait on a failing image pull.
	pullGrace = 60 * time.Second
	// pollInterval is how often a running render is checked; pod state
	// changes do not trigger reconciles on their own.
	pollInterval = 10 * time.Second
	retryBase    = 10 * time.Second
	retryMax     = 5 * time.Minute
)

// LogReader reads the logs of a render pod.
type LogReader interface {
	PodLogs(ctx context.Context, namespace, pod string) ([]byte, error)
}

// PodLogReader reads render pod logs through the Kubernetes API, at most
// 8 MiB per pod.
type PodLogReader struct {
	Clientset kubernetes.Interface
}

// PodLogs returns the first 8 MiB of the render container's log.
func (p PodLogReader) PodLogs(ctx context.Context, namespace, pod string) ([]byte, error) {
	limit := int64(maxLogBytes)
	rc, err := p.Clientset.CoreV1().Pods(namespace).
		GetLogs(pod, &corev1.PodLogOptions{Container: renderContainer, LimitBytes: &limit}).Stream(ctx)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, limit))
}

// Reconciler renders CtReleases in isolated Jobs and publishes the results
// as Flux ExternalArtifacts.
type Reconciler struct {
	Client   client.Client
	Logs     LogReader
	Store    *Store
	Scope    ScopeFunc
	Recorder record.EventRecorder
	Now      func() time.Time
	// Ready, when set, gates reconciling: until it is closed Reconcile does
	// no work and asks to be called again. The controller closes it once
	// RestoreLastGood is done. Deleting a CtRelease is never gated. Nil
	// means ready.
	Ready <-chan struct{}

	mu sync.Mutex
	// rerender lists CtReleases whose current spec must be rendered again
	// after their last good state was restored, even if it was rendered
	// before the restart.
	rerender map[types.NamespacedName]bool
	// pendingRestore lists CtReleases whose last good state could not be
	// restored at startup; Reconcile retries them before rendering.
	pendingRestore map[types.NamespacedName]bool
}

// SetupWithManager watches CtReleases, their Jobs and the Kustomizations
// that apply their ExternalArtifacts.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	ks := &unstructured.Unstructured{}
	ks.SetGroupVersionKind(KustomizationGVK)
	return ctrl.NewControllerManagedBy(mgr).
		Named("ctrelease").
		For(&v1alpha1.CtRelease{}).
		Owns(&batchv1.Job{}).
		Watches(ks, handler.EnqueueRequestsFromMapFunc(kustomizationToRelease)).
		Complete(r)
}

// Reconcile drives one CtRelease: render Jobs, artifact, status and events.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	rel := &v1alpha1.CtRelease{}
	if err := r.Client.Get(ctx, req.NamespacedName, rel); err != nil {
		if apierrors.IsNotFound(err) {
			r.forget(req.NamespacedName)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !rel.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, rel)
	}
	if r.Ready != nil {
		select {
		case <-r.Ready:
		default:
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
	}
	if key := client.ObjectKeyFromObject(rel); r.restorePending(key) {
		if err := r.restore(ctx, rel); err != nil {
			return ctrl.Result{}, fmt.Errorf("restore last good state: %w", err)
		}
		r.markPendingRestore(key, false)
	}
	if rel.Spec.Suspend {
		return r.reconcileSuspended(ctx, rel)
	}
	if controllerutil.AddFinalizer(rel, FinalizerArtifact) {
		if err := r.updateMeta(ctx, rel); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.ensureIsolation(ctx, rel.Namespace); err != nil {
		return ctrl.Result{}, err
	}

	before := rel.Status.DeepCopy()
	res, renderErr := r.reconcileRender(ctx, rel)
	if renderErr == nil {
		if err := r.updateApplied(ctx, rel); err != nil {
			renderErr = err
		}
	}
	r.setReady(rel)
	rel.Status.ObservedGeneration = rel.Generation
	r.emitEvents(rel, before)
	if !equality.Semantic.DeepEqual(before, &rel.Status) {
		if err := r.Client.Status().Update(ctx, rel); err != nil {
			return ctrl.Result{}, errors.Join(renderErr, err)
		}
	}
	return res, renderErr
}

// reconcileSuspended finishes the restore Jobs of a suspended CtRelease, so
// its last good artifact comes back after a restart, and renders nothing
// else. Without a restore Job it changes nothing.
func (r *Reconciler) reconcileSuspended(ctx context.Context, rel *v1alpha1.CtRelease) (ctrl.Result, error) {
	jobs, err := r.renderJobs(ctx, rel)
	if err != nil {
		return ctrl.Result{}, err
	}
	var restores []*batchv1.Job
	for i := range jobs {
		if isRestoreJob(&jobs[i]) {
			restores = append(restores, &jobs[i])
		}
	}
	if len(restores) == 0 {
		return ctrl.Result{}, nil
	}
	if controllerutil.AddFinalizer(rel, FinalizerArtifact) {
		if err := r.updateMeta(ctx, rel); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := rel.Status.DeepCopy()
	var res ctrl.Result
	var jobErr error
	for _, job := range restores {
		done, err := r.checkJob(ctx, rel, job)
		if err != nil {
			jobErr = err
			break
		}
		if !done {
			res = ctrl.Result{RequeueAfter: pollInterval}
		}
	}
	if !equality.Semantic.DeepEqual(before, &rel.Status) {
		if err := r.Client.Status().Update(ctx, rel); err != nil {
			return ctrl.Result{}, errors.Join(jobErr, err)
		}
	}
	return res, jobErr
}

func (r *Reconciler) finalize(ctx context.Context, rel *v1alpha1.CtRelease) error {
	r.forget(client.ObjectKeyFromObject(rel))
	if !controllerutil.ContainsFinalizer(rel, FinalizerArtifact) {
		return nil
	}
	r.Store.Delete(rel.Namespace, rel.Name)
	controllerutil.RemoveFinalizer(rel, FinalizerArtifact)
	return client.IgnoreNotFound(r.Client.Update(ctx, rel))
}

// updateMeta writes rel's metadata and spec without losing the status
// changes made in memory (the update returns the stored status).
func (r *Reconciler) updateMeta(ctx context.Context, rel *v1alpha1.CtRelease) error {
	status := rel.Status.DeepCopy()
	if err := r.Client.Update(ctx, rel); err != nil {
		return err
	}
	rel.Status = *status
	return nil
}

// ensureIsolation creates or restores the NetworkPolicy that cuts render
// pods off the network.
func (r *Reconciler) ensureIsolation(ctx context.Context, namespace string) error {
	want := isolationPolicy(namespace)
	cur := want.DeepCopy()
	err := r.Client.Get(ctx, client.ObjectKeyFromObject(want), cur)
	if apierrors.IsNotFound(err) {
		err = r.Client.Create(ctx, want)
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return err
	}
	if err != nil {
		return err
	}
	if equality.Semantic.DeepEqual(cur.Spec, want.Spec) {
		return nil
	}
	cur.Spec = want.Spec
	return r.Client.Update(ctx, cur)
}

// reconcileRender handles the existing render Jobs and starts a new one when
// the spec needs a render.
func (r *Reconciler) reconcileRender(ctx context.Context, rel *v1alpha1.CtRelease) (ctrl.Result, error) {
	jobs, err := r.renderJobs(ctx, rel)
	if err != nil {
		return ctrl.Result{}, err
	}
	var active *batchv1.Job
	for i := range jobs {
		job := &jobs[i]
		if !isRestoreJob(job) && job.Annotations[AnnotationGeneration] != strconv.FormatInt(rel.Generation, 10) {
			// Rendered for an older spec: its result must not be published.
			log.FromContext(ctx).Info("discarding render of an older generation", "job", job.Name)
			if err := r.cleanupJob(ctx, job); err != nil {
				return ctrl.Result{}, err
			}
			continue
		}
		done, err := r.checkJob(ctx, rel, job)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !done {
			active = job
		}
	}
	if active != nil {
		if !isRestoreJob(active) {
			r.setRendered(rel, metav1.ConditionUnknown, v1alpha1.ReasonProgressing, "rendering "+rel.Spec.Image)
		}
		return ctrl.Result{RequeueAfter: pollInterval}, nil
	}
	return r.startIfNeeded(ctx, rel)
}

// renderJobs lists the Jobs controlled by rel, sorted by name.
func (r *Reconciler) renderJobs(ctx context.Context, rel *v1alpha1.CtRelease) ([]batchv1.Job, error) {
	var list batchv1.JobList
	if err := r.Client.List(ctx, &list, client.InNamespace(rel.Namespace), client.MatchingLabels{LabelRelease: releaseLabel(rel.Name)}); err != nil {
		return nil, err
	}
	var out []batchv1.Job
	for _, j := range list.Items {
		if metav1.IsControlledBy(&j, rel) {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func isRestoreJob(job *batchv1.Job) bool {
	return strings.HasPrefix(job.Annotations[annotationAttempt], restorePrefix)
}

// checkJob finishes a completed Job or one that is stuck. done is false
// while the Job is still rendering.
func (r *Reconciler) checkJob(ctx context.Context, rel *v1alpha1.CtRelease, job *batchv1.Job) (done bool, err error) {
	pod, err := r.jobPod(ctx, job)
	if err != nil {
		return false, err
	}
	if finished, failReason := jobFinished(job); finished {
		return true, r.finishJob(ctx, rel, job, pod, failReason)
	}
	if reason, transient := podWaitingReason(pod); reason != "" {
		if !transient || r.now().Sub(waitingSince(pod, job)) > pullGrace {
			r.fail(rel, job, reason, waitingMessage(pod))
			return true, r.cleanupJob(ctx, job)
		}
	}
	if r.now().Sub(jobStarted(job)) > rel.EffectiveTimeout() {
		r.fail(rel, job, v1alpha1.ReasonTimeout, timeoutMessage(rel))
		return true, r.cleanupJob(ctx, job)
	}
	return false, nil
}

func jobFinished(job *batchv1.Job) (finished bool, failReason string) {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return true, ""
		case batchv1.JobFailed:
			return true, c.Reason
		}
	}
	return false, ""
}

// jobPod returns the pod of job (the first by name), or nil.
func (r *Reconciler) jobPod(ctx context.Context, job *batchv1.Job) (*corev1.Pod, error) {
	var pods corev1.PodList
	if err := r.Client.List(ctx, &pods, client.InNamespace(job.Namespace), client.MatchingLabels{batchv1.JobNameLabel: job.Name}); err != nil {
		return nil, err
	}
	if len(pods.Items) == 0 {
		return nil, nil
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Name < pods.Items[j].Name })
	return &pods.Items[0], nil
}

func jobStarted(job *batchv1.Job) time.Time {
	if t, err := time.Parse(time.RFC3339, job.Annotations[annotationStarted]); err == nil {
		return t
	}
	return job.CreationTimestamp.Time
}

func waitingSince(pod *corev1.Pod, job *batchv1.Job) time.Time {
	if pod.Status.StartTime != nil {
		return pod.Status.StartTime.Time
	}
	return jobStarted(job)
}

// waitingMessage is "<waiting reason>: <message>" of the first waiting
// container of pod.
func waitingMessage(pod *corev1.Pod) string {
	statuses := append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
	for _, cs := range statuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" {
			if w.Message == "" {
				return w.Reason
			}
			return w.Reason + ": " + w.Message
		}
	}
	return ""
}

func timeoutMessage(rel *v1alpha1.CtRelease) string {
	return fmt.Sprintf("render did not finish within %s", rel.EffectiveTimeout())
}

// finishJob reads the result of a finished Job, publishes or records it and
// removes the Job.
func (r *Reconciler) finishJob(ctx context.Context, rel *v1alpha1.CtRelease, job *batchv1.Job, pod *corev1.Pod, failReason string) error {
	if pod == nil {
		msg := "render pod is gone"
		if failReason == batchv1.JobReasonDeadlineExceeded {
			msg = timeoutMessage(rel)
		}
		r.fail(rel, job, v1alpha1.ReasonTimeout, msg)
		return r.cleanupJob(ctx, job)
	}
	logs, err := r.Logs.PodLogs(ctx, pod.Namespace, pod.Name)
	if err != nil {
		return fmt.Errorf("read logs of pod %s/%s: %w", pod.Namespace, pod.Name, err)
	}
	out := readOutcome(logs, pod)
	if out.Reason == v1alpha1.ReasonOutputInvalid {
		// No usable envelope because the pod was stopped from outside: retry.
		switch {
		case failReason == batchv1.JobReasonDeadlineExceeded:
			out.Reason, out.Message = v1alpha1.ReasonTimeout, timeoutMessage(rel)
		case pod.Status.Reason == "Evicted":
			out.Reason, out.Message = v1alpha1.ReasonTimeout, strings.TrimSpace("render pod was evicted: "+pod.Status.Message)
		}
	}
	switch out.Reason {
	case v1alpha1.ReasonRendered:
		return r.publish(ctx, rel, job, out)
	case v1alpha1.ReasonRenderFailed:
		r.fail(rel, job, out.Reason, out.Message)
		if !isRestoreJob(job) {
			rel.Status.Diagnostics = diagnosticsFor(out.Payload)
			rel.Status.CT = truncate(out.Payload.CT, maxFieldBytes)
		}
	default:
		r.fail(rel, job, out.Reason, out.Message)
	}
	return r.cleanupJob(ctx, job)
}

// fail records a failed attempt: a Rendered=False condition for a render of
// the spec, a Warning event for a restore.
func (r *Reconciler) fail(rel *v1alpha1.CtRelease, job *batchv1.Job, reason, message string) {
	if isRestoreJob(job) {
		r.event(rel, corev1.EventTypeWarning, "RestoreFailed", reason+": "+message)
		return
	}
	r.setRendered(rel, metav1.ConditionFalse, reason, message)
	rel.Status.Diagnostics = nil
}

// publish checks the policy, stores the tarball, updates the ExternalArtifact
// and the last good state, and removes the Job. A transient policy check
// error keeps the Job so the next reconcile retries.
func (r *Reconciler) publish(ctx context.Context, rel *v1alpha1.CtRelease, job *batchv1.Job, out Outcome) error {
	if err := checkPolicy(out.Payload.Files, rel.Namespace, r.Scope); err != nil {
		var pe *PolicyError
		if !errors.As(err, &pe) {
			return err
		}
		r.fail(rel, job, v1alpha1.ReasonPolicyViolation, pe.Error())
		return r.cleanupJob(ctx, job)
	}
	if out.ImageDigest == "" {
		r.fail(rel, job, v1alpha1.ReasonOutputInvalid, "render pod reported no image digest")
		return r.cleanupJob(ctx, job)
	}

	restore := isRestoreJob(job)
	if restore && renderedCurrent(rel) && !rel.Spec.Suspend {
		// The current spec already rendered: the restored, older state
		// must not replace its artifact or last good state.
		r.event(rel, corev1.EventTypeNormal, "RestoreSkipped", "the current spec is already rendered")
		r.clearRerender(rel)
		return r.cleanupJob(ctx, job)
	}
	tag := imageTag(rel.Spec.Image)
	ref := packageRefOf(job)
	var values string
	if restore {
		// A restore renders the original reference at its pinned digest, so
		// it gets the original revision and the same artifact back. A
		// last-good state saved without the reference has only the digest.
		tag = "restore"
		if ref != "" && ref != job.Spec.Template.Spec.Containers[0].Image {
			tag = imageTag(ref)
		}
		cm := &corev1.ConfigMap{}
		if err := r.Client.Get(ctx, types.NamespacedName{Namespace: job.Namespace, Name: jobValuesConfigMap(job)}, cm); err != nil {
			return fmt.Errorf("read restore values: %w", err)
		}
		values = cm.Data[valuesKey]
	} else {
		v, _, err := valuesData(rel)
		if err != nil {
			return err
		}
		values = v
	}
	image := pinnedRef(job.Spec.Template.Spec.Containers[0].Image, out.ImageDigest)
	revision := revisionOf(tag, out.ImageDigest, valuesHashOf(values))

	art, err := r.Store.Put(rel.Namespace, rel.Name, revision, artifactFiles(out.Payload.Files))
	if err != nil {
		return fmt.Errorf("store artifact: %w", err)
	}
	art.LastUpdate = metav1.NewTime(r.now())
	if err := r.upsertExternalArtifact(ctx, rel, art); err != nil {
		return err
	}
	if err := r.saveLastGood(ctx, rel, values, image, ref); err != nil {
		return err
	}
	rel.Status.Artifact = &v1alpha1.ArtifactRef{Revision: art.Revision, Digest: art.Digest}
	if restore {
		r.event(rel, corev1.EventTypeNormal, "Restored", "restored "+art.Revision)
	} else {
		r.setRendered(rel, metav1.ConditionTrue, v1alpha1.ReasonRendered, "rendered "+art.Revision)
		rel.Status.LastRenderedImage = image
		rel.Status.CT = truncate(out.Payload.CT, maxFieldBytes)
		rel.Status.Diagnostics = nil
		// The current spec is published: a pending rerender is satisfied.
		r.clearRerender(rel)
	}
	return r.cleanupJob(ctx, job)
}

// renderedCurrent tells whether the current generation rendered successfully.
func renderedCurrent(rel *v1alpha1.CtRelease) bool {
	c := meta.FindStatusCondition(rel.Status.Conditions, v1alpha1.ConditionRendered)
	return c != nil && c.Status == metav1.ConditionTrue && c.ObservedGeneration == rel.Generation
}

func jobValuesConfigMap(job *batchv1.Job) string {
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.ConfigMap != nil {
			return v.ConfigMap.Name
		}
	}
	return ""
}

func valuesConfigMapName(release, attempt string) string {
	return release + "-ct-values-" + attempt
}

// upsertExternalArtifact creates or updates the ExternalArtifact of rel and
// points its status at art.
func (r *Reconciler) upsertExternalArtifact(ctx context.Context, rel *v1alpha1.CtRelease, art Artifact) error {
	want := desiredExternalArtifact(rel)
	cur := &unstructured.Unstructured{}
	cur.SetGroupVersionKind(ExternalArtifactGVK)
	err := r.Client.Get(ctx, client.ObjectKeyFromObject(want), cur)
	switch {
	case apierrors.IsNotFound(err):
		cur = want
		if err := r.Client.Create(ctx, cur); err != nil {
			return fmt.Errorf("create ExternalArtifact: %w", err)
		}
	case err != nil:
		return err
	default:
		if owner := metav1.GetControllerOf(cur); owner != nil && owner.UID != rel.UID {
			return fmt.Errorf("ExternalArtifact %s/%s is controlled by %s %s", cur.GetNamespace(), cur.GetName(), owner.Kind, owner.Name)
		}
		if !equality.Semantic.DeepEqual(cur.Object["spec"], want.Object["spec"]) ||
			!equality.Semantic.DeepEqual(cur.GetOwnerReferences(), want.GetOwnerReferences()) {
			cur.Object["spec"] = want.Object["spec"]
			cur.SetOwnerReferences(want.GetOwnerReferences())
			if err := r.Client.Update(ctx, cur); err != nil {
				return fmt.Errorf("update ExternalArtifact: %w", err)
			}
		}
	}
	old, _, _ := unstructured.NestedMap(cur.Object, "status", "artifact")
	if old["revision"] == art.Revision && old["digest"] == art.Digest && old["url"] == art.URL {
		return nil
	}
	setArtifactStatus(cur, art)
	if err := r.Client.Status().Update(ctx, cur); err != nil {
		return fmt.Errorf("update ExternalArtifact status: %w", err)
	}
	return nil
}

// cleanupJob deletes a render Job (with its pod) and its values ConfigMap.
func (r *Reconciler) cleanupJob(ctx context.Context, job *batchv1.Job) error {
	if err := r.Client.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
		return err
	}
	name := jobValuesConfigMap(job)
	if name == "" {
		return nil
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: job.Namespace}}
	return client.IgnoreNotFound(r.Client.Delete(ctx, cm))
}

// startIfNeeded starts a render of the current spec when the generation has
// not been attempted, a restore asked for it, or the last attempt failed
// transiently and its backoff passed.
func (r *Reconciler) startIfNeeded(ctx context.Context, rel *v1alpha1.CtRelease) (ctrl.Result, error) {
	gen, n := parseAttempt(rel.Annotations[annotationAttempt])
	key := client.ObjectKeyFromObject(rel)
	r.mu.Lock()
	rerender := r.rerender[key]
	r.mu.Unlock()

	next := n + 1
	switch c := meta.FindStatusCondition(rel.Status.Conditions, v1alpha1.ConditionRendered); {
	case gen != rel.Generation:
		next = 1
	case rerender:
	case c == nil || c.Status == metav1.ConditionUnknown || c.ObservedGeneration != rel.Generation:
		// The attempt was recorded but its Job is gone, not yet visible in
		// the cache, or was never created (Rendered still describes an older
		// generation): create the same attempt again. Its objects are reused
		// if they exist, so a running Job is never duplicated.
		next = max(n, 1)
	case c.Status == metav1.ConditionFalse && transientFailure(c):
		if wait := retryDelay(n) - r.now().Sub(c.LastTransitionTime.Time); wait > 0 {
			return ctrl.Result{RequeueAfter: wait}, nil
		}
	default:
		return ctrl.Result{}, nil
	}

	if err := r.startRender(ctx, rel, fmt.Sprintf("%d-%d", rel.Generation, next)); err != nil {
		// Show why nothing renders; the returned error makes
		// controller-runtime retry with backoff.
		r.setRendered(rel, metav1.ConditionUnknown, v1alpha1.ReasonProgressing, "starting the render failed: "+err.Error())
		return ctrl.Result{}, err
	}
	r.clearRerender(rel)
	return ctrl.Result{RequeueAfter: pollInterval}, nil
}

// forget drops the in-memory state of a CtRelease that is gone or going:
// its pending restore and rerender.
func (r *Reconciler) forget(key types.NamespacedName) {
	r.mu.Lock()
	delete(r.rerender, key)
	delete(r.pendingRestore, key)
	r.mu.Unlock()
}

func (r *Reconciler) clearRerender(rel *v1alpha1.CtRelease) {
	r.mu.Lock()
	delete(r.rerender, client.ObjectKeyFromObject(rel))
	r.mu.Unlock()
}

func (r *Reconciler) startRender(ctx context.Context, rel *v1alpha1.CtRelease, attempt string) error {
	values, _, err := valuesData(rel)
	if err != nil {
		return err
	}
	if rel.Annotations == nil {
		rel.Annotations = map[string]string{}
	}
	rel.Annotations[annotationAttempt] = attempt
	if err := r.updateMeta(ctx, rel); err != nil {
		return err
	}
	breaches, err := r.isolationBreaches(ctx, rel)
	if err != nil {
		return err
	}
	if len(breaches) > 0 {
		// Retried with backoff like a transient failure: the fix is in
		// another NetworkPolicy, not in the spec.
		r.setRendered(rel, metav1.ConditionFalse, v1alpha1.ReasonIsolationBroken, isolationMessage(breaches))
		// The backoff is measured from LastTransitionTime, which an
		// unchanged condition keeps: stamp it with this attempt, or the
		// wait shrinks to nothing once retryDelay reaches its cap.
		if c := meta.FindStatusCondition(rel.Status.Conditions, v1alpha1.ConditionRendered); c != nil {
			c.LastTransitionTime = metav1.NewTime(r.now())
		}
		rel.Status.Diagnostics = nil
		return nil
	}
	if err := r.createRenderJob(ctx, rel, rel.Spec.Image, rel.Spec.Image, values, attempt); err != nil {
		return err
	}
	rel.Status.LastAttemptedImage = rel.Spec.Image
	rel.Status.Diagnostics = nil
	r.setRendered(rel, metav1.ConditionUnknown, v1alpha1.ReasonProgressing, "rendering "+rel.Spec.Image)
	return nil
}

// createRenderJob creates the values ConfigMap and the render Job of one
// attempt; objects left by an interrupted earlier try are reused.
func (r *Reconciler) createRenderJob(ctx context.Context, rel *v1alpha1.CtRelease, image, packageRef, values, attempt string) error {
	cm := renderConfigMap(rel, valuesConfigMapName(rel.Name, attempt), values)
	if err := r.Client.Create(ctx, cm); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create values ConfigMap: %w", err)
	}
	job := renderJob(rel, image, packageRef, cm.Name, attempt)
	job.Annotations[annotationAttempt] = attempt
	job.Annotations[annotationStarted] = r.now().Format(time.RFC3339)
	if err := r.Client.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create render Job: %w", err)
	}
	return nil
}

// parseAttempt splits "<generation>-<n>"; anything else is (0, 0).
func parseAttempt(s string) (gen int64, n int) {
	g, c, ok := strings.Cut(s, "-")
	if !ok {
		return 0, 0
	}
	gen, err1 := strconv.ParseInt(g, 10, 64)
	n, err2 := strconv.Atoi(c)
	if err1 != nil || err2 != nil || n < 0 {
		return 0, 0
	}
	return gen, n
}

// transientFailure tells whether a failed Rendered condition may succeed on
// retry without a spec change: timeouts, image pulls (except an invalid
// image name) and a NetworkPolicy that breaks the render isolation.
func transientFailure(c *metav1.Condition) bool {
	switch c.Reason {
	case v1alpha1.ReasonTimeout, v1alpha1.ReasonIsolationBroken:
		return true
	case v1alpha1.ReasonImagePullFailed:
		return !strings.HasPrefix(c.Message, "InvalidImageName")
	}
	return false
}

// retryDelay is the backoff after the n-th failed attempt: 10s·2^(n-1), at
// most 5m.
func retryDelay(n int) time.Duration {
	d := retryBase
	for i := 1; i < n && d < retryMax; i++ {
		d *= 2
	}
	return min(d, retryMax)
}

func (r *Reconciler) now() time.Time {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	return now().UTC().Truncate(time.Second)
}

// setCondition sets a condition of rel at its current generation; the
// message is capped at maxMessageBytes (it can carry text from the render,
// the kubelet or a Kustomization).
func (r *Reconciler) setCondition(rel *v1alpha1.CtRelease, typ string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&rel.Status.Conditions, metav1.Condition{
		Type:               typ,
		Status:             status,
		Reason:             reason,
		Message:            truncate(message, maxMessageBytes),
		ObservedGeneration: rel.Generation,
		LastTransitionTime: metav1.NewTime(r.now()),
	})
}

func (r *Reconciler) setRendered(rel *v1alpha1.CtRelease, status metav1.ConditionStatus, reason, message string) {
	r.setCondition(rel, v1alpha1.ConditionRendered, status, reason, message)
}

// emitEvents records an event for every change of the Rendered or Applied
// reason: Normal for progress and success, Warning otherwise.
func (r *Reconciler) emitEvents(rel *v1alpha1.CtRelease, before *v1alpha1.CtReleaseStatus) {
	for _, typ := range []string{v1alpha1.ConditionRendered, v1alpha1.ConditionApplied} {
		cur := meta.FindStatusCondition(rel.Status.Conditions, typ)
		if cur == nil {
			continue
		}
		if old := meta.FindStatusCondition(before.Conditions, typ); old != nil && old.Reason == cur.Reason && old.Status == cur.Status {
			continue
		}
		kind := corev1.EventTypeWarning
		switch cur.Reason {
		case v1alpha1.ReasonRendered, v1alpha1.ReasonProgressing, v1alpha1.ReasonApplied, v1alpha1.ReasonApplyPending:
			kind = corev1.EventTypeNormal
		}
		r.event(rel, kind, cur.Reason, cur.Message)
	}
}

// event records an Event on rel; the message is capped at maxMessageBytes.
func (r *Reconciler) event(rel *v1alpha1.CtRelease, kind, reason, message string) {
	if r.Recorder != nil {
		r.Recorder.Event(rel, kind, reason, truncate(message, maxMessageBytes))
	}
}
