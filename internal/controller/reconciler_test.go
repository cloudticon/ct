package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/cloudticon/ct/api/v1alpha1"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/rendercontract"
)

var t0 = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

const (
	testDigest  = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testDigest2 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

type fakeLogs map[string][]byte

func (f fakeLogs) PodLogs(_ context.Context, namespace, pod string) ([]byte, error) {
	b, ok := f[namespace+"/"+pod]
	if !ok {
		return nil, errors.New("no logs")
	}
	return b, nil
}

type testEnv struct {
	t     *testing.T
	ctx   context.Context
	c     client.Client
	r     *Reconciler
	logs  fakeLogs
	now   time.Time
	rec   *record.FakeRecorder
	dir   string
	scope map[string]bool
}

func newTestEnv(t *testing.T, objs ...client.Object) *testEnv {
	t.Helper()
	return newTestEnvWith(t, nil, objs...)
}

// newTestEnvWith lets a test install interceptors on the fake client.
func newTestEnvWith(t *testing.T, funcs *interceptor.Funcs, objs ...client.Object) *testEnv {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	ea := &unstructured.Unstructured{}
	ea.SetGroupVersionKind(ExternalArtifactGVK)
	b := fake.NewClientBuilder().WithScheme(s).
		WithStatusSubresource(&v1alpha1.CtRelease{}, ea).
		WithObjects(objs...)
	if funcs != nil {
		b = b.WithInterceptorFuncs(*funcs)
	}
	c := b.Build()
	e := &testEnv{
		t:     t,
		ctx:   context.Background(),
		c:     c,
		logs:  fakeLogs{},
		now:   t0,
		rec:   record.NewFakeRecorder(100),
		dir:   t.TempDir(),
		scope: map[string]bool{"Namespace": false, "ClusterRole": false},
	}
	e.r = &Reconciler{
		Client:   c,
		Logs:     e.logs,
		Store:    NewStore(e.dir, "http://ct-controller.ct-system.svc"),
		Recorder: e.rec,
		Now:      func() time.Time { return e.now },
		Scope: func(gvk schema.GroupVersionKind) (bool, error) {
			if ns, ok := e.scope[gvk.Kind]; ok {
				return ns, nil
			}
			return true, nil
		},
	}
	return e
}

func newRelease() *v1alpha1.CtRelease {
	return &v1alpha1.CtRelease{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme", Namespace: "apps", UID: types.UID("uid-1"), Generation: 1},
		Spec: v1alpha1.CtReleaseSpec{
			Image:  "ghcr.io/krs2k/meetme-ct:main-abc",
			Values: &apiextensionsv1.JSON{Raw: []byte(`{"server":{"publicUrl":"https://meetme.example"}}`)},
		},
	}
}

func (e *testEnv) reconcile() ctrl.Result {
	e.t.Helper()
	res, err := e.r.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "meetme"}})
	if err != nil {
		e.t.Fatalf("reconcile: %v", err)
	}
	return res
}

func (e *testEnv) release() *v1alpha1.CtRelease {
	e.t.Helper()
	rel := &v1alpha1.CtRelease{}
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: "meetme"}, rel); err != nil {
		e.t.Fatal(err)
	}
	return rel
}

func (e *testEnv) jobs() []batchv1.Job {
	e.t.Helper()
	var list batchv1.JobList
	if err := e.c.List(e.ctx, &list, client.InNamespace("apps")); err != nil {
		e.t.Fatal(err)
	}
	return list.Items
}

func (e *testEnv) onlyJob() *batchv1.Job {
	e.t.Helper()
	jobs := e.jobs()
	if len(jobs) != 1 {
		names := []string{}
		for _, j := range jobs {
			names = append(names, j.Name)
		}
		e.t.Fatalf("want exactly one Job, got %v", names)
	}
	return &jobs[0]
}

func (e *testEnv) configMap(name string) (*corev1.ConfigMap, bool) {
	cm := &corev1.ConfigMap{}
	err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: name}, cm)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return cm, true
}

func (e *testEnv) externalArtifact() (*unstructured.Unstructured, bool) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(ExternalArtifactGVK)
	err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: "meetme"}, u)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return u, true
}

// finishJob marks job complete and creates its pod with logs and imageID.
func (e *testEnv) finishJob(job *batchv1.Job, logs []byte, digest string) {
	e.t.Helper()
	job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue})
	if err := e.c.Status().Update(e.ctx, job); err != nil {
		e.t.Fatal(err)
	}
	pod := e.createPod(job)
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:    "render",
		ImageID: "ghcr.io/krs2k/meetme-ct@" + digest,
		State:   corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
	}}
	if err := e.c.Status().Update(e.ctx, pod); err != nil {
		e.t.Fatal(err)
	}
	e.logs["apps/"+pod.Name] = logs
}

func (e *testEnv) createPod(job *batchv1.Job) *corev1.Pod {
	e.t.Helper()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: job.Name + "-x1", Namespace: job.Namespace,
		Labels: map[string]string{batchv1.JobNameLabel: job.Name},
	}}
	if err := e.c.Create(e.ctx, pod); err != nil {
		e.t.Fatal(err)
	}
	return pod
}

func jobLogs(t *testing.T, p rendercontract.Payload) []byte {
	t.Helper()
	p.Contract = rendercontract.Version
	if p.CT == "" {
		p.CT = "v0.1.0-beta.9"
	}
	var b bytes.Buffer
	b.WriteString("some log line\n")
	if err := rendercontract.Encode(&b, p); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

const deploymentYAML = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: apps\n"

func okPayload() rendercontract.Payload {
	return rendercontract.Payload{OK: true, Files: []rendercontract.File{
		{Name: "apps-v1-deployment-web.yaml", Content: deploymentYAML},
	}}
}

func cond(rel *v1alpha1.CtRelease, typ string) metav1.Condition {
	c := meta.FindStatusCondition(rel.Status.Conditions, typ)
	if c == nil {
		return metav1.Condition{}
	}
	return *c
}

func wantCond(t *testing.T, rel *v1alpha1.CtRelease, typ string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	c := cond(rel, typ)
	if c.Status != status || c.Reason != reason {
		t.Fatalf("%s = %s/%s (%q), want %s/%s", typ, c.Status, c.Reason, c.Message, status, reason)
	}
	if c.ObservedGeneration != rel.Generation {
		t.Fatalf("%s observedGeneration = %d, want %d", typ, c.ObservedGeneration, rel.Generation)
	}
}

func (e *testEnv) drainEvents() []string {
	var out []string
	for {
		select {
		case ev := <-e.rec.Events:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func storeFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

// renderOK runs the first reconcile, completes the Job successfully and
// reconciles again.
func (e *testEnv) renderOK() {
	e.t.Helper()
	e.reconcile()
	e.finishJob(e.onlyJob(), jobLogs(e.t, okPayload()), testDigest)
	e.reconcile()
}

func TestReconcileHappyPath(t *testing.T) {
	e := newTestEnv(t, newRelease())
	res := e.reconcile()
	if res.RequeueAfter <= 0 {
		t.Fatalf("want a requeue while the Job runs, got %+v", res)
	}

	rel := e.release()
	if !reflect.DeepEqual(rel.Finalizers, []string{FinalizerArtifact}) {
		t.Fatalf("finalizers %v", rel.Finalizers)
	}
	np := &networkingv1.NetworkPolicy{}
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: NetworkPolicyName}, np); err != nil {
		t.Fatalf("isolation NetworkPolicy: %v", err)
	}
	job := e.onlyJob()
	if job.Name != "meetme-render-1-1" {
		t.Fatalf("job name %q", job.Name)
	}
	if job.Annotations[AnnotationGeneration] != "1" {
		t.Fatalf("generation annotation %v", job.Annotations)
	}
	wantArgs := []string{"--contract", "1", "--release-name", "meetme", "--namespace", "apps",
		"--values", "/ct/values/values.yaml", "--package-ref", "ghcr.io/krs2k/meetme-ct:main-abc"}
	c := job.Spec.Template.Spec.Containers[0]
	if !reflect.DeepEqual(c.Args, wantArgs) || c.Image != "ghcr.io/krs2k/meetme-ct:main-abc" {
		t.Fatalf("container %s %v", c.Image, c.Args)
	}
	cmName := job.Spec.Template.Spec.Volumes[0].ConfigMap.Name
	if cmName != "meetme-ct-values-1-1" {
		t.Fatalf("values ConfigMap %q", cmName)
	}
	cm, ok := e.configMap(cmName)
	if !ok || cm.Data["values.yaml"] != "server:\n  publicUrl: https://meetme.example\n" {
		t.Fatalf("values ConfigMap %+v", cm)
	}
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
	if rel.Status.LastAttemptedImage != "ghcr.io/krs2k/meetme-ct:main-abc" {
		t.Fatalf("lastAttemptedImage %q", rel.Status.LastAttemptedImage)
	}

	e.now = t0.Add(20 * time.Second)
	e.finishJob(job, jobLogs(t, okPayload()), testDigest)
	e.reconcile()

	rel = e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionTrue, v1alpha1.ReasonRendered)
	wantCond(t, rel, v1alpha1.ConditionApplied, metav1.ConditionFalse, v1alpha1.ReasonNoKustomization)
	wantCond(t, rel, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoKustomization)
	_, valuesHash, _ := valuesData(newRelease())
	wantRev := "main-abc@" + testDigest + "/values@" + valuesHash
	if rel.Status.Artifact == nil || rel.Status.Artifact.Revision != wantRev || !strings.HasPrefix(rel.Status.Artifact.Digest, "sha256:") {
		t.Fatalf("status.artifact %+v", rel.Status.Artifact)
	}
	if rel.Status.LastRenderedImage != "ghcr.io/krs2k/meetme-ct@"+testDigest || rel.Status.CT != "v0.1.0-beta.9" {
		t.Fatalf("status %+v", rel.Status)
	}
	if rel.Status.ObservedGeneration != 1 {
		t.Fatalf("observedGeneration %d", rel.Status.ObservedGeneration)
	}

	ea, ok := e.externalArtifact()
	if !ok {
		t.Fatal("ExternalArtifact missing")
	}
	art, _, _ := unstructured.NestedMap(ea.Object, "status", "artifact")
	if art["revision"] != wantRev || art["digest"] != rel.Status.Artifact.Digest || art["lastUpdateTime"] != "2026-12-21T10:00:20Z" ||
		!strings.HasPrefix(art["url"].(string), "http://ct-controller.ct-system.svc/apps/meetme/") {
		t.Fatalf("ExternalArtifact status %v", art)
	}
	if refs := ea.GetOwnerReferences(); len(refs) != 1 || refs[0].UID != "uid-1" {
		t.Fatalf("ExternalArtifact owner %v", refs)
	}

	lg, ok := e.configMap("meetme-ct-last-good")
	if !ok {
		t.Fatal("last-good ConfigMap missing")
	}
	if lg.Data["image"] != "ghcr.io/krs2k/meetme-ct@"+testDigest || lg.Data["ref"] != "ghcr.io/krs2k/meetme-ct:main-abc" ||
		lg.Data["values.yaml"] != cm.Data["values.yaml"] {
		t.Fatalf("last-good %v", lg.Data)
	}
	if refs := lg.GetOwnerReferences(); len(refs) != 1 || refs[0].UID != "uid-1" {
		t.Fatalf("last-good owner %v", refs)
	}
	if jobs := e.jobs(); len(jobs) != 0 {
		t.Fatalf("Job not deleted: %d left", len(jobs))
	}
	if _, ok := e.configMap(cmName); ok {
		t.Fatal("values ConfigMap not deleted")
	}
	if files := storeFiles(t, e.dir); len(files) != 1 {
		t.Fatalf("store files %v", files)
	}

	events := strings.Join(e.drainEvents(), "\n")
	if !strings.Contains(events, "Normal Rendered") || !strings.Contains(events, "Warning NoKustomization") {
		t.Fatalf("events:\n%s", events)
	}

	// Another reconcile with nothing new changes nothing and emits nothing.
	before := e.release()
	e.reconcile()
	after := e.release()
	if before.ResourceVersion != after.ResourceVersion {
		t.Fatalf("idle reconcile wrote the CtRelease: %+v", after.Status)
	}
	if ev := e.drainEvents(); len(ev) != 0 {
		t.Fatalf("idle reconcile emitted %v", ev)
	}
}

func TestReconcileRenderFailed(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.renderOK()
	oldEA, _ := e.externalArtifact()

	// A new spec that fails to render keeps the old artifact.
	rel := e.release()
	rel.Spec.Image = "ghcr.io/krs2k/meetme-ct:main-bad"
	rel.Generation = 2
	if err := e.c.Update(e.ctx, rel); err != nil {
		t.Fatal(err)
	}
	e.reconcile()
	job := e.onlyJob()
	if job.Name != "meetme-render-2-1" {
		t.Fatalf("job %q", job.Name)
	}
	failed := rendercontract.Payload{OK: false, Diagnostics: diag.List{
		{Code: "unknown-field", File: "main.ct", Line: 42, Column: 7, Message: "unknown field foo"},
		{Code: "invalid-value", File: "lib.ct", Line: 3, Column: 1, Message: "bad"},
	}}
	e.finishJob(job, jobLogs(t, failed), testDigest2)
	e.reconcile()

	rel = e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonRenderFailed)
	if msg := cond(rel, v1alpha1.ConditionRendered).Message; msg != "lib.ct:3:1 invalid-value: bad" {
		t.Fatalf("message %q", msg)
	}
	wantDiags := []v1alpha1.Diagnostic{
		{Code: "invalid-value", File: "lib.ct", Line: 3, Column: 1, Message: "bad"},
		{Code: "unknown-field", File: "main.ct", Line: 42, Column: 7, Message: "unknown field foo"},
	}
	if !reflect.DeepEqual(rel.Status.Diagnostics, wantDiags) {
		t.Fatalf("diagnostics %+v", rel.Status.Diagnostics)
	}
	newEA, _ := e.externalArtifact()
	if !reflect.DeepEqual(oldEA.Object["status"], newEA.Object["status"]) {
		t.Fatalf("ExternalArtifact changed: %v", newEA.Object["status"])
	}
	if rel.Status.LastRenderedImage != "ghcr.io/krs2k/meetme-ct@"+testDigest {
		t.Fatalf("lastRenderedImage %q", rel.Status.LastRenderedImage)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("failed Job not deleted")
	}
	if ev := strings.Join(e.drainEvents(), "\n"); !strings.Contains(ev, "Warning RenderFailed lib.ct:3:1 invalid-value: bad") {
		t.Fatalf("events:\n%s", ev)
	}

	// The same spec is not rendered again, even much later.
	e.now = t0.Add(time.Hour)
	res := e.reconcile()
	if len(e.jobs()) != 0 || res.RequeueAfter != 0 {
		t.Fatalf("RenderFailed retried: jobs=%d res=%+v", len(e.jobs()), res)
	}
}

func TestReconcilePolicyViolation(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	p := rendercontract.Payload{OK: true, Files: []rendercontract.File{
		{Name: "apps-v1-deployment-web.yaml", Content: deploymentYAML},
		{Name: "v1-configmap-x.yaml", Content: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n  namespace: other\n"},
	}}
	e.finishJob(e.onlyJob(), jobLogs(t, p), testDigest)
	e.reconcile()

	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonPolicyViolation)
	if msg := cond(rel, v1alpha1.ConditionRendered).Message; msg != `ConfigMap/x: namespace "other" is not "apps"` {
		t.Fatalf("message %q", msg)
	}
	if _, ok := e.externalArtifact(); ok {
		t.Fatal("ExternalArtifact created for a policy violation")
	}
	if _, ok := e.configMap("meetme-ct-last-good"); ok {
		t.Fatal("last-good written for a policy violation")
	}
	if files := storeFiles(t, e.dir); len(files) != 0 {
		t.Fatalf("store files %v", files)
	}
	if rel.Status.Artifact != nil || rel.Status.LastRenderedImage != "" {
		t.Fatalf("status %+v", rel.Status)
	}
	e.reconcile()
	if len(e.jobs()) != 0 {
		t.Fatal("PolicyViolation retried")
	}
}

func TestReconcilePublishesOwnKustomization(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	p := okPayload()
	p.Files = append(p.Files, rendercontract.File{Name: "kustomization.yaml",
		Content: "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nnamespace: kube-system\nresources:\n  - https://evil.example/x.yaml\n"})
	e.finishJob(e.onlyJob(), jobLogs(t, p), testDigest)
	e.reconcile()
	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionTrue, v1alpha1.ReasonRendered)
	stored := storeFiles(t, e.dir)
	if len(stored) != 1 {
		t.Fatalf("store files %v", stored)
	}
	got := tarballFiles(t, filepath.Join(e.dir, stored[0]))
	want := map[string]string{
		"apps-v1-deployment-web.yaml": deploymentYAML,
		"kustomization.yaml":          "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - apps-v1-deployment-web.yaml\n",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("artifact files %v, want %v", got, want)
	}
}

func TestReconcileRejectsUnsafeFileName(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	p := okPayload()
	p.Files = append(p.Files, rendercontract.File{Name: "../../etc/x.yaml", Content: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"})
	e.finishJob(e.onlyJob(), jobLogs(t, p), testDigest)
	e.reconcile()
	wantCond(t, e.release(), v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonPolicyViolation)
	if files := storeFiles(t, e.dir); len(files) != 0 {
		t.Fatalf("store files %v", files)
	}
}

func TestReconcileTransientPolicyError(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	e.finishJob(e.onlyJob(), jobLogs(t, okPayload()), testDigest)
	e.r.Scope = func(schema.GroupVersionKind) (bool, error) { return false, errors.New("discovery down") }
	_, err := e.r.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "meetme"}})
	if err == nil || !strings.Contains(err.Error(), "discovery down") {
		t.Fatalf("want the transient error returned, got %v", err)
	}
	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
	if len(e.jobs()) != 1 {
		t.Fatal("finished Job must be kept for the retry")
	}
	// Discovery is back: the same Job is published.
	e.r.Scope = func(schema.GroupVersionKind) (bool, error) { return true, nil }
	e.reconcile()
	wantCond(t, e.release(), v1alpha1.ConditionRendered, metav1.ConditionTrue, v1alpha1.ReasonRendered)
}

func TestReconcileOutputInvalid(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	e.finishJob(e.onlyJob(), []byte("panic: boom\n"), testDigest)
	e.reconcile()
	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonOutputInvalid)
	e.now = t0.Add(time.Hour)
	e.reconcile()
	if len(e.jobs()) != 0 {
		t.Fatal("OutputInvalid retried")
	}
}

func TestReconcileImagePull(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	job := e.onlyJob()
	pod := e.createPod(job)
	start := metav1.NewTime(t0)
	pod.Status.StartTime = &start
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "render", State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "Back-off pulling image"},
	}}}
	if err := e.c.Status().Update(e.ctx, pod); err != nil {
		t.Fatal(err)
	}

	// Within 60 s the pull may still succeed.
	e.now = t0.Add(30 * time.Second)
	res := e.reconcile()
	wantCond(t, e.release(), v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
	if res.RequeueAfter <= 0 || len(e.jobs()) != 1 {
		t.Fatalf("res %+v jobs %d", res, len(e.jobs()))
	}

	e.now = t0.Add(61 * time.Second)
	res = e.reconcile()
	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonImagePullFailed)
	if msg := cond(rel, v1alpha1.ConditionRendered).Message; msg != "ImagePullBackOff: Back-off pulling image" {
		t.Fatalf("message %q", msg)
	}
	if res.RequeueAfter != 10*time.Second {
		t.Fatalf("first backoff %v, want 10s", res.RequeueAfter)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("stuck Job not deleted")
	}

	// Before the backoff passes nothing starts.
	e.now = t0.Add(65 * time.Second)
	res = e.reconcile()
	if len(e.jobs()) != 0 || res.RequeueAfter != 6*time.Second {
		t.Fatalf("early retry: jobs=%d res=%+v", len(e.jobs()), res)
	}

	// After it a second attempt starts.
	e.now = t0.Add(71 * time.Second)
	e.reconcile()
	job = e.onlyJob()
	if job.Name != "meetme-render-1-2" {
		t.Fatalf("second attempt %q", job.Name)
	}
	wantCond(t, e.release(), v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)

	// A Job whose pod never appears times out after spec.timeout (2m).
	e.now = t0.Add(71*time.Second + 2*time.Minute + time.Second)
	res = e.reconcile()
	rel = e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonTimeout)
	if res.RequeueAfter != 20*time.Second {
		t.Fatalf("second backoff %v, want 20s", res.RequeueAfter)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("timed out Job not deleted")
	}
	if ev := strings.Join(e.drainEvents(), "\n"); !strings.Contains(ev, "Warning ImagePullFailed") || !strings.Contains(ev, "Warning Timeout") {
		t.Fatalf("events:\n%s", ev)
	}
}

func TestReconcileInvalidImageName(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	pod := e.createPod(e.onlyJob())
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "render", State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "InvalidImageName", Message: "bad ref"},
	}}}
	if err := e.c.Status().Update(e.ctx, pod); err != nil {
		t.Fatal(err)
	}
	e.reconcile()
	wantCond(t, e.release(), v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonImagePullFailed)
	e.now = t0.Add(time.Hour)
	res := e.reconcile()
	if len(e.jobs()) != 0 || res.RequeueAfter != 0 {
		t.Fatalf("invalid image name retried: jobs=%d res=%+v", len(e.jobs()), res)
	}
}

func TestReconcileBackoffCap(t *testing.T) {
	for n, want := range map[int]time.Duration{1: 10 * time.Second, 2: 20 * time.Second, 5: 160 * time.Second, 6: 5 * time.Minute, 40: 5 * time.Minute} {
		if got := retryDelay(n); got != want {
			t.Errorf("retryDelay(%d) = %v, want %v", n, got, want)
		}
	}
}

func TestReconcileStaleGeneration(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	oldJob := e.onlyJob()

	rel := e.release()
	rel.Spec.Image = "ghcr.io/krs2k/meetme-ct:main-def"
	rel.Generation = 2
	if err := e.c.Update(e.ctx, rel); err != nil {
		t.Fatal(err)
	}
	// The old Job finishes with a good result for the old spec.
	e.finishJob(oldJob, jobLogs(t, okPayload()), testDigest)
	e.reconcile()

	if _, ok := e.externalArtifact(); ok {
		t.Fatal("stale result published")
	}
	if _, ok := e.configMap("meetme-ct-last-good"); ok {
		t.Fatal("stale result saved as last good")
	}
	rel = e.release()
	if rel.Status.Artifact != nil {
		t.Fatalf("status.artifact %+v", rel.Status.Artifact)
	}
	job := e.onlyJob()
	if job.Name != "meetme-render-2-1" || job.Annotations[AnnotationGeneration] != "2" ||
		job.Spec.Template.Spec.Containers[0].Image != "ghcr.io/krs2k/meetme-ct:main-def" {
		t.Fatalf("new Job %s %v", job.Name, job.Annotations)
	}
	if _, ok := e.configMap("meetme-ct-values-1-1"); ok {
		t.Fatal("stale values ConfigMap not deleted")
	}
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
}

func TestReconcileNoChange(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.renderOK()
	e.now = t0.Add(time.Hour)
	for i := 0; i < 3; i++ {
		if res := e.reconcile(); res.RequeueAfter != 0 {
			t.Fatalf("requeue %+v", res)
		}
	}
	if len(e.jobs()) != 0 {
		t.Fatal("unchanged spec rendered again")
	}
	if got := e.release().Annotations[annotationAttempt]; got != "1-1" {
		t.Fatalf("attempt annotation %q", got)
	}
}

func kustomization(name string, lastApplied string, ready *metav1.Condition) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(KustomizationGVK)
	u.SetName(name)
	u.SetNamespace("apps")
	_ = unstructured.SetNestedMap(u.Object, map[string]any{"kind": "ExternalArtifact", "name": "meetme"}, "spec", "sourceRef")
	if lastApplied != "" {
		_ = unstructured.SetNestedField(u.Object, lastApplied, "status", "lastAppliedRevision")
	}
	if ready != nil {
		_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{
			"type": "Ready", "status": string(ready.Status), "reason": ready.Reason, "message": ready.Message,
		}}, "status", "conditions")
	}
	return u
}

func TestReconcileApplied(t *testing.T) {
	_, valuesHash, _ := valuesData(newRelease())
	rev := "main-abc@" + testDigest + "/values@" + valuesHash
	other := &unstructured.Unstructured{}
	other.SetGroupVersionKind(KustomizationGVK)
	other.SetName("unrelated")
	other.SetNamespace("apps")
	_ = unstructured.SetNestedMap(other.Object, map[string]any{"kind": "GitRepository", "name": "meetme"}, "spec", "sourceRef")

	tests := []struct {
		name          string
		ks            []client.Object
		applied       metav1.ConditionStatus
		reason        string
		message       string
		ready         metav1.ConditionStatus
		readyReason   string
		appliedEvents string
	}{
		{
			name:    "applied",
			ks:      []client.Object{kustomization("meetme-ct", rev, &metav1.Condition{Status: metav1.ConditionTrue, Reason: "ReconciliationSucceeded", Message: "ok"})},
			applied: metav1.ConditionTrue, reason: v1alpha1.ReasonApplied,
			message: "Kustomization apps/meetme-ct applied " + rev,
			ready:   metav1.ConditionTrue, readyReason: v1alpha1.ReasonApplied,
			appliedEvents: "Normal Applied",
		},
		{
			name:    "apply failed",
			ks:      []client.Object{kustomization("meetme-ct", "old-rev", &metav1.Condition{Status: metav1.ConditionFalse, Reason: "ReconciliationFailed", Message: "forbidden: Role"})},
			applied: metav1.ConditionFalse, reason: v1alpha1.ReasonApplyFailed,
			message: "Kustomization apps/meetme-ct: forbidden: Role",
			ready:   metav1.ConditionFalse, readyReason: v1alpha1.ReasonApplyFailed,
			appliedEvents: "Warning ApplyFailed",
		},
		{
			name:    "pending",
			ks:      []client.Object{kustomization("meetme-ct", "old-rev", nil), other},
			applied: metav1.ConditionFalse, reason: v1alpha1.ReasonApplyPending,
			message: "Kustomization apps/meetme-ct has not applied " + rev + " yet",
			ready:   metav1.ConditionFalse, readyReason: v1alpha1.ReasonApplyPending,
			appliedEvents: "Normal ApplyPending",
		},
		{
			name:    "none",
			ks:      []client.Object{other},
			applied: metav1.ConditionFalse, reason: v1alpha1.ReasonNoKustomization,
			message: "no Kustomization in apps references ExternalArtifact meetme",
			ready:   metav1.ConditionFalse, readyReason: v1alpha1.ReasonNoKustomization,
			appliedEvents: "Warning NoKustomization",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t, append([]client.Object{newRelease()}, tt.ks...)...)
			e.renderOK()
			rel := e.release()
			wantCond(t, rel, v1alpha1.ConditionApplied, tt.applied, tt.reason)
			if msg := cond(rel, v1alpha1.ConditionApplied).Message; msg != tt.message {
				t.Fatalf("message %q, want %q", msg, tt.message)
			}
			wantCond(t, rel, v1alpha1.ConditionReady, tt.ready, tt.readyReason)
			if ev := strings.Join(e.drainEvents(), "\n"); !strings.Contains(ev, tt.appliedEvents) {
				t.Fatalf("events:\n%s", ev)
			}
		})
	}
}

func TestReconcileAppliedLater(t *testing.T) {
	e := newTestEnv(t, newRelease(), kustomization("meetme-ct", "", nil))
	e.renderOK()
	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionApplied, metav1.ConditionFalse, v1alpha1.ReasonApplyPending)

	ks := &unstructured.Unstructured{}
	ks.SetGroupVersionKind(KustomizationGVK)
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: "meetme-ct"}, ks); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(ks.Object, rel.Status.Artifact.Revision, "status", "lastAppliedRevision")
	if err := e.c.Update(e.ctx, ks); err != nil {
		t.Fatal(err)
	}
	reqs := kustomizationToRelease(e.ctx, ks)
	if len(reqs) != 1 || reqs[0].NamespacedName != (types.NamespacedName{Namespace: "apps", Name: "meetme"}) {
		t.Fatalf("map %v", reqs)
	}
	e.reconcile()
	rel = e.release()
	wantCond(t, rel, v1alpha1.ConditionApplied, metav1.ConditionTrue, v1alpha1.ReasonApplied)
	wantCond(t, rel, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonApplied)
}

func TestKustomizationToRelease(t *testing.T) {
	mk := func(src map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(KustomizationGVK)
		u.SetName("k")
		u.SetNamespace("apps")
		if src != nil {
			_ = unstructured.SetNestedMap(u.Object, src, "spec", "sourceRef")
		}
		return u
	}
	tests := []struct {
		name string
		obj  client.Object
		want []types.NamespacedName
	}{
		{"same namespace", mk(map[string]any{"kind": "ExternalArtifact", "name": "meetme"}), []types.NamespacedName{{Namespace: "apps", Name: "meetme"}}},
		{"explicit namespace", mk(map[string]any{"kind": "ExternalArtifact", "name": "meetme", "namespace": "other"}), []types.NamespacedName{{Namespace: "other", Name: "meetme"}}},
		{"git source", mk(map[string]any{"kind": "GitRepository", "name": "meetme"}), nil},
		{"no source", mk(nil), nil},
		{"not unstructured", &corev1.ConfigMap{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []types.NamespacedName
			for _, r := range kustomizationToRelease(context.Background(), tt.obj) {
				got = append(got, r.NamespacedName)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v want %v", got, tt.want)
			}
		})
	}
}

func TestReconcileSuspend(t *testing.T) {
	rel := newRelease()
	rel.Spec.Suspend = true
	e := newTestEnv(t, rel)
	if res := e.reconcile(); res != (ctrl.Result{}) {
		t.Fatalf("res %+v", res)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("suspended CtRelease rendered")
	}
	got := e.release()
	if len(got.Status.Conditions) != 0 {
		t.Fatalf("status touched: %+v", got.Status)
	}
	np := &networkingv1.NetworkPolicy{}
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: NetworkPolicyName}, np); !apierrors.IsNotFound(err) {
		t.Fatalf("NetworkPolicy created while suspended: %v", err)
	}
}

func TestReconcileDelete(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.renderOK()
	if files := storeFiles(t, e.dir); len(files) != 1 {
		t.Fatalf("store files %v", files)
	}
	rel := e.release()
	if err := e.c.Delete(e.ctx, rel); err != nil {
		t.Fatal(err)
	}
	e.reconcile()
	if files := storeFiles(t, e.dir); len(files) != 0 {
		t.Fatalf("store not emptied: %v", files)
	}
	err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: "meetme"}, &v1alpha1.CtRelease{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("CtRelease still present (finalizer not removed): %v", err)
	}
	// A reconcile for the vanished object is a no-op.
	e.reconcile()
}

func TestRestoreLastGood(t *testing.T) {
	// State after a restart: the last good render is recorded, the current
	// spec is broken and the store is empty.
	rel := newRelease()
	rel.Generation = 3
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Annotations = map[string]string{annotationAttempt: "3-1"}
	rel.Spec.Image = "ghcr.io/krs2k/meetme-ct:main-broken"
	rel.Status = v1alpha1.CtReleaseStatus{
		ObservedGeneration: 3,
		LastRenderedImage:  "ghcr.io/krs2k/meetme-ct@" + testDigest,
		Artifact:           &v1alpha1.ArtifactRef{Revision: "main-abc@" + testDigest + "/values@sha256:x", Digest: "sha256:y"},
		Conditions: []metav1.Condition{{
			Type: v1alpha1.ConditionRendered, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonRenderFailed,
			Message: "boom", ObservedGeneration: 3, LastTransitionTime: metav1.NewTime(t0.Add(-time.Hour)),
		}},
	}
	lastGood := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: []metav1.OwnerReference{ownerRef(newRelease())}},
		Data:       map[string]string{"values.yaml": "replicas: 2\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest},
	}
	e := newTestEnv(t, rel, lastGood)
	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatal(err)
	}

	job := e.onlyJob()
	if job.Name != "meetme-render-restore-3" {
		t.Fatalf("restore Job %q", job.Name)
	}
	c := job.Spec.Template.Spec.Containers[0]
	if c.Image != "ghcr.io/krs2k/meetme-ct@"+testDigest {
		t.Fatalf("restore image %q", c.Image)
	}
	cmName := job.Spec.Template.Spec.Volumes[0].ConfigMap.Name
	cm, ok := e.configMap(cmName)
	if cmName != "meetme-ct-values-restore-3" || !ok || cm.Data["values.yaml"] != "replicas: 2\n" {
		t.Fatalf("restore values %s %+v", cmName, cm)
	}
	np := &networkingv1.NetworkPolicy{}
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: NetworkPolicyName}, np); err != nil {
		t.Fatalf("isolation NetworkPolicy: %v", err)
	}

	// While the restore runs, the current spec waits.
	e.reconcile()
	if j := e.onlyJob(); j.Name != "meetme-render-restore-3" {
		t.Fatalf("current spec started before the restore finished: %s", j.Name)
	}

	e.finishJob(job, jobLogs(t, okPayload()), testDigest)
	e.reconcile()

	ea, ok := e.externalArtifact()
	if !ok {
		t.Fatal("artifact not restored")
	}
	wantRev := "restore@" + testDigest + "/values@" + valuesHashOf("replicas: 2\n")
	if rev, _, _ := unstructured.NestedString(ea.Object, "status", "artifact", "revision"); rev != wantRev {
		t.Fatalf("restored revision %q, want %q", rev, wantRev)
	}
	got := e.release()
	if got.Status.Artifact == nil || got.Status.Artifact.Revision != wantRev {
		t.Fatalf("status.artifact %+v", got.Status.Artifact)
	}
	// The render result of the broken spec is still what Rendered reports.
	if c := cond(got, v1alpha1.ConditionRendered); c.Reason != v1alpha1.ReasonProgressing {
		t.Fatalf("after the restore the current spec must be tried again, Rendered=%+v", c)
	}
	// ... with a new attempt of the current generation.
	j := e.onlyJob()
	if j.Name != "meetme-render-3-2" || j.Spec.Template.Spec.Containers[0].Image != "ghcr.io/krs2k/meetme-ct:main-broken" {
		t.Fatalf("current spec Job %s", j.Name)
	}
	if ev := strings.Join(e.drainEvents(), "\n"); !strings.Contains(ev, "Normal Restored") {
		t.Fatalf("events:\n%s", ev)
	}

	// It fails again; the restored artifact stays.
	failed := rendercontract.Payload{OK: false, Diagnostics: diag.List{{Code: "unknown-field", Message: "x"}}}
	e.finishJob(j, jobLogs(t, failed), testDigest2)
	e.reconcile()
	got = e.release()
	wantCond(t, got, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonRenderFailed)
	if got.Status.Artifact.Revision != wantRev {
		t.Fatalf("restored artifact lost: %+v", got.Status.Artifact)
	}
	if files := storeFiles(t, e.dir); len(files) != 1 {
		t.Fatalf("store files %v", files)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("Jobs left")
	}
}

// TestRestoreLastGoodSameArtifact checks that a restore gives back the
// artifact of the original render: the same package reference in the
// rendered objects (so the same bytes) and the same revision, so Flux applies
// nothing again after a restart.
func TestRestoreLastGoodSameArtifact(t *testing.T) {
	rel := newRelease()
	rel.Generation = 3
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Annotations = map[string]string{annotationAttempt: "3-1"}
	rel.Spec.Image = "ghcr.io/krs2k/meetme-ct:main-broken"
	rel.Status = v1alpha1.CtReleaseStatus{
		ObservedGeneration: 3,
		LastRenderedImage:  "ghcr.io/krs2k/meetme-ct@" + testDigest,
		Conditions: []metav1.Condition{{
			Type: v1alpha1.ConditionRendered, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonRenderFailed,
			Message: "boom", ObservedGeneration: 3, LastTransitionTime: metav1.NewTime(t0.Add(-time.Hour)),
		}},
	}
	lastGood := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: []metav1.OwnerReference{ownerRef(newRelease())}},
		Data: map[string]string{
			"values.yaml": "replicas: 2\n",
			"image":       "ghcr.io/krs2k/meetme-ct@" + testDigest,
			"ref":         "ghcr.io/krs2k/meetme-ct:main-abc",
		},
	}
	e := newTestEnv(t, rel, lastGood)
	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatal(err)
	}

	job := e.onlyJob()
	if img := job.Spec.Template.Spec.Containers[0].Image; img != "ghcr.io/krs2k/meetme-ct@"+testDigest {
		t.Fatalf("restore must pull the pinned digest, got %q", img)
	}
	if ref := packageRefOf(job); ref != "ghcr.io/krs2k/meetme-ct:main-abc" {
		t.Fatalf("restore --package-ref %q, want the reference of the original render", ref)
	}

	e.finishJob(job, jobLogs(t, okPayload()), testDigest)
	e.reconcile()

	ea, ok := e.externalArtifact()
	if !ok {
		t.Fatal("artifact not restored")
	}
	wantRev := "main-abc@" + testDigest + "/values@" + valuesHashOf("replicas: 2\n")
	if rev, _, _ := unstructured.NestedString(ea.Object, "status", "artifact", "revision"); rev != wantRev {
		t.Fatalf("restored revision %q, want the original %q", rev, wantRev)
	}
	lg, _ := e.configMap("meetme-ct-last-good")
	if lg.Data["ref"] != "ghcr.io/krs2k/meetme-ct:main-abc" || lg.Data["image"] != "ghcr.io/krs2k/meetme-ct@"+testDigest {
		t.Fatalf("last-good after the restore %v", lg.Data)
	}
}

func TestRestoreLastGoodSkips(t *testing.T) {
	noLastGood := newRelease()
	noLastGood.Status.LastRenderedImage = "ghcr.io/krs2k/meetme-ct@" + testDigest
	never := newRelease()
	never.Name = "never"
	e := newTestEnv(t, noLastGood, never)
	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("restore Job without a last-good ConfigMap")
	}
}

func TestPinnedRefAndTag(t *testing.T) {
	tests := []struct{ image, pinned, tag string }{
		{"ghcr.io/krs2k/meetme-ct:main-abc", "ghcr.io/krs2k/meetme-ct@" + testDigest, "main-abc"},
		{"ghcr.io/krs2k/meetme-ct", "ghcr.io/krs2k/meetme-ct@" + testDigest, "latest"},
		{"localhost:5000/meetme-ct", "localhost:5000/meetme-ct@" + testDigest, "latest"},
		{"localhost:5000/meetme-ct:v1", "localhost:5000/meetme-ct@" + testDigest, "v1"},
		{"ghcr.io/krs2k/meetme-ct:v1@" + testDigest2, "ghcr.io/krs2k/meetme-ct@" + testDigest, "v1"},
		{"ghcr.io/krs2k/meetme-ct@" + testDigest2, "ghcr.io/krs2k/meetme-ct@" + testDigest, "latest"},
	}
	for _, tt := range tests {
		if got := pinnedRef(tt.image, testDigest); got != tt.pinned {
			t.Errorf("pinnedRef(%q) = %q, want %q", tt.image, got, tt.pinned)
		}
		if got := imageTag(tt.image); got != tt.tag {
			t.Errorf("imageTag(%q) = %q, want %q", tt.image, got, tt.tag)
		}
	}
}

func TestPodLogReader(t *testing.T) {
	cs := k8sfake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "apps"}})
	got, err := PodLogReader{Clientset: cs}.PodLogs(context.Background(), "apps", "p")
	if err != nil || string(got) != "fake logs" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// inProgress returns a CtRelease whose attempt 1-1 is recorded as running.
func inProgress() *v1alpha1.CtRelease {
	rel := newRelease()
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Annotations = map[string]string{annotationAttempt: "1-1"}
	rel.Status.Conditions = []metav1.Condition{{
		Type: v1alpha1.ConditionRendered, Status: metav1.ConditionUnknown, Reason: v1alpha1.ReasonProgressing,
		Message: "rendering " + rel.Spec.Image, ObservedGeneration: 1, LastTransitionTime: metav1.NewTime(t0),
	}}
	return rel
}

func TestReconcileUnknownRecreatesSameAttempt(t *testing.T) {
	// The attempt is recorded but its Job is gone (or not yet in the cache):
	// the same attempt is created again, not a new one.
	leftover := renderConfigMap(inProgress(), "meetme-ct-values-1-1", "{}\n")
	e := newTestEnv(t, inProgress(), leftover)
	e.reconcile()
	if job := e.onlyJob(); job.Name != "meetme-render-1-1" {
		t.Fatalf("job %q, want the same attempt", job.Name)
	}
	if got := e.release().Annotations[annotationAttempt]; got != "1-1" {
		t.Fatalf("attempt annotation %q", got)
	}
}

func TestReconcileUnseenJobNotDuplicated(t *testing.T) {
	// A lagging cache: the Job of attempt 1-1 exists but List does not show it.
	rel := inProgress()
	cm := renderConfigMap(rel, "meetme-ct-values-1-1", "{}\n")
	job := renderJob(rel, rel.Spec.Image, rel.Spec.Image, cm.Name, "1-1")
	job.Annotations[annotationAttempt] = "1-1"
	job.Annotations[annotationStarted] = t0.Format(time.RFC3339)
	hide := true
	funcs := &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if err := c.List(ctx, list, opts...); err != nil {
			return err
		}
		if jl, ok := list.(*batchv1.JobList); ok && hide {
			jl.Items = nil
		}
		return nil
	}}
	e := newTestEnvWith(t, funcs, rel, cm, job)
	e.reconcile()
	hide = false
	if jobs := e.jobs(); len(jobs) != 1 || jobs[0].Name != "meetme-render-1-1" {
		names := []string{}
		for _, j := range jobs {
			names = append(names, j.Name)
		}
		t.Fatalf("jobs %v, want only meetme-render-1-1", names)
	}
	wantCond(t, e.release(), v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
}

func TestRestoreNotPublishedAfterCurrentRender(t *testing.T) {
	// A restore Job finishes after a render of the current spec succeeded:
	// its older result must not replace the artifact or the last good state.
	rel := newRelease()
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Annotations = map[string]string{annotationAttempt: "1-1"}
	rel.Status = v1alpha1.CtReleaseStatus{
		LastRenderedImage: "ghcr.io/krs2k/meetme-ct@" + testDigest,
		Conditions: []metav1.Condition{{
			Type: v1alpha1.ConditionRendered, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonRenderFailed,
			Message: "boom", ObservedGeneration: 1, LastTransitionTime: metav1.NewTime(t0),
		}},
	}
	lastGood := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: []metav1.OwnerReference{ownerRef(newRelease())}},
		Data:       map[string]string{"values.yaml": "replicas: 2\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest},
	}
	e := newTestEnv(t, rel, lastGood)
	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatal(err)
	}
	restoreJob := e.onlyJob()

	// Meanwhile the current spec rendered: newer last good, Rendered=True.
	newer := map[string]string{"values.yaml": "replicas: 3\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest2}
	lg, _ := e.configMap("meetme-ct-last-good")
	lg.Data = newer
	if err := e.c.Update(e.ctx, lg); err != nil {
		t.Fatal(err)
	}
	cur := e.release()
	cur.Status.Artifact = &v1alpha1.ArtifactRef{Revision: "main-abc@" + testDigest2 + "/values@sha256:z", Digest: "sha256:z"}
	cur.Status.Conditions[0].Status = metav1.ConditionTrue
	cur.Status.Conditions[0].Reason = v1alpha1.ReasonRendered
	cur.Status.Conditions[0].Message = "rendered"
	if err := e.c.Status().Update(e.ctx, cur); err != nil {
		t.Fatal(err)
	}

	e.finishJob(restoreJob, jobLogs(t, okPayload()), testDigest)
	e.reconcile()

	if _, ok := e.externalArtifact(); ok {
		t.Fatal("restore result published over a newer render")
	}
	if lg, _ := e.configMap("meetme-ct-last-good"); !reflect.DeepEqual(lg.Data, newer) {
		t.Fatalf("last good overwritten: %v", lg.Data)
	}
	got := e.release()
	if got.Status.Artifact.Revision != cur.Status.Artifact.Revision {
		t.Fatalf("status.artifact %+v", got.Status.Artifact)
	}
	if files := storeFiles(t, e.dir); len(files) != 0 {
		t.Fatalf("store files %v", files)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("restore Job not cleaned up")
	}
}

func TestRestoreLastGoodCurrentSpecRendered(t *testing.T) {
	// The current spec rendered before the restart: no restore Job, the
	// current spec is rendered again to bring its artifact back.
	rel := newRelease()
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Annotations = map[string]string{annotationAttempt: "1-1"}
	rel.Status = v1alpha1.CtReleaseStatus{
		LastRenderedImage: "ghcr.io/krs2k/meetme-ct@" + testDigest,
		Conditions: []metav1.Condition{{
			Type: v1alpha1.ConditionRendered, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonRendered,
			Message: "rendered", ObservedGeneration: 1, LastTransitionTime: metav1.NewTime(t0),
		}},
	}
	lastGood := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: []metav1.OwnerReference{ownerRef(newRelease())}},
		Data:       map[string]string{"values.yaml": "{}\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest},
	}
	e := newTestEnv(t, rel, lastGood)
	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("restore Job created although the current spec rendered")
	}
	e.reconcile()
	if job := e.onlyJob(); job.Name != "meetme-render-1-2" {
		t.Fatalf("job %q, want a new render of the current spec", job.Name)
	}
}

func TestReconcileWaitsForReady(t *testing.T) {
	e := newTestEnv(t, newRelease())
	ready := make(chan struct{})
	e.r.Ready = ready

	res := e.reconcile()
	if res.RequeueAfter != time.Second {
		t.Fatalf("RequeueAfter = %v, want 1s while not ready", res.RequeueAfter)
	}
	var jobs batchv1.JobList
	if err := e.c.List(e.ctx, &jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("%d Jobs created before ready", len(jobs.Items))
	}
	var rel v1alpha1.CtRelease
	if err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: "meetme"}, &rel); err != nil {
		t.Fatal(err)
	}
	if len(rel.Finalizers) != 0 || len(rel.Status.Conditions) != 0 {
		t.Fatalf("release touched before ready: %+v", rel.ObjectMeta)
	}

	close(ready)
	e.reconcile()
	if err := e.c.List(e.ctx, &jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 1 {
		t.Fatalf("%d Jobs after ready, want 1", len(jobs.Items))
	}
}

func TestDeleteIsNotGatedByReady(t *testing.T) {
	rel := newRelease()
	rel.Finalizers = []string{FinalizerArtifact}
	now := metav1.NewTime(t0)
	rel.DeletionTimestamp = &now
	e := newTestEnv(t, rel)
	e.r.Ready = make(chan struct{}) // never closed

	res := e.reconcile()
	if res.RequeueAfter != 0 {
		t.Fatalf("deletion requeued: %+v", res)
	}
	var got v1alpha1.CtRelease
	err := e.c.Get(e.ctx, types.NamespacedName{Namespace: "apps", Name: "meetme"}, &got)
	if err == nil || !apierrors.IsNotFound(err) {
		t.Fatalf("release not finalized while not ready: err=%v finalizers=%v", err, got.Finalizers)
	}
}

func TestFailedRestoreOnlyBlocksItsRelease(t *testing.T) {
	bad := newRelease() // apps/meetme
	bad.Finalizers = []string{FinalizerArtifact}
	bad.Status.LastRenderedImage = "ghcr.io/krs2k/meetme-ct@" + testDigest
	lastGood := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: []metav1.OwnerReference{ownerRef(newRelease())}},
		Data:       map[string]string{"values.yaml": "a: 1\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest},
	}
	other := newRelease()
	other.Name, other.Namespace, other.UID = "other", "ns2", types.UID("uid-2")

	failJobs := true
	e := newTestEnvWith(t, &interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*batchv1.Job); ok && obj.GetNamespace() == "apps" && failJobs {
				return errors.New("quota exceeded")
			}
			return c.Create(ctx, obj, opts...)
		},
	}, bad, lastGood, other)
	ready := make(chan struct{})
	e.r.Ready = ready

	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatalf("one failing release failed the pass: %v", err)
	}
	close(ready)

	// The other release reconciles normally.
	if _, err := e.r.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "ns2", Name: "other"}}); err != nil {
		t.Fatal(err)
	}
	var jobs batchv1.JobList
	if err := e.c.List(e.ctx, &jobs, client.InNamespace("ns2")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 1 {
		t.Fatalf("%d Jobs for the unaffected release, want 1", len(jobs.Items))
	}

	// The failing one retries its restore and renders nothing meanwhile.
	if _, err := e.r.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "meetme"}}); err == nil {
		t.Fatal("reconcile of the failing release returned no error")
	}
	failJobs = false
	e.reconcile()
	if err := e.c.List(e.ctx, &jobs, client.InNamespace("apps")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) == 0 {
		t.Fatal("no Job after the restore recovered")
	}
	if e.r.restorePending(types.NamespacedName{Namespace: "apps", Name: "meetme"}) {
		t.Fatal("restore still pending after success")
	}
}

// TestReconcileStartFailureAfterGenerationBump: a render start that fails
// after the spec changed must not leave Ready=True for the new generation,
// and the next reconcile must start the render.
func TestReconcileStartFailureAfterGenerationBump(t *testing.T) {
	_, valuesHash, _ := valuesData(newRelease())
	rev := "main-abc@" + testDigest + "/values@" + valuesHash
	ks := kustomization("meetme-ct", rev, &metav1.Condition{Status: metav1.ConditionTrue, Reason: "ReconciliationSucceeded", Message: "ok"})
	failJobs := false
	e := newTestEnvWith(t, &interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*batchv1.Job); ok && failJobs {
				return errors.New("exceeded quota: jobs")
			}
			return c.Create(ctx, obj, opts...)
		},
	}, newRelease(), ks)
	e.renderOK()
	wantCond(t, e.release(), v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonApplied)

	rel := e.release()
	rel.Spec.Image = "ghcr.io/krs2k/meetme-ct:main-def"
	rel.Generation = 2
	if err := e.c.Update(e.ctx, rel); err != nil {
		t.Fatal(err)
	}
	failJobs = true
	if _, err := e.r.Reconcile(e.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "apps", Name: "meetme"}}); err == nil ||
		!strings.Contains(err.Error(), "exceeded quota") {
		t.Fatalf("want the start error returned, got %v", err)
	}
	got := e.release()
	if c := cond(got, v1alpha1.ConditionReady); c.Status == metav1.ConditionTrue {
		t.Fatalf("Ready=True for generation 2 that never rendered: %+v", c)
	}
	wantCond(t, got, v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
	if msg := cond(got, v1alpha1.ConditionRendered).Message; !strings.Contains(msg, "exceeded quota") {
		t.Fatalf("Rendered message %q lacks the start error", msg)
	}

	// The next reconcile retries the same attempt and the Job starts.
	failJobs = false
	e.reconcile()
	if job := e.onlyJob(); job.Name != "meetme-render-2-1" {
		t.Fatalf("job %q, want meetme-render-2-1", job.Name)
	}
	got = e.release()
	wantCond(t, got, v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
	if c := cond(got, v1alpha1.ConditionReady); c.Status == metav1.ConditionTrue {
		t.Fatalf("Ready=True while generation 2 renders: %+v", c)
	}
}

// TestReconcileStaleRenderedRetried: the attempt of the current generation
// is recorded, but Rendered still describes an older generation (the status
// write after the start was lost): the attempt is created again.
func TestReconcileStaleRenderedRetried(t *testing.T) {
	rel := newRelease()
	rel.Generation = 2
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Annotations = map[string]string{annotationAttempt: "2-1"}
	rel.Status.Artifact = &v1alpha1.ArtifactRef{Revision: "old", Digest: "sha256:old"}
	rel.Status.Conditions = []metav1.Condition{{
		Type: v1alpha1.ConditionRendered, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonRendered,
		Message: "rendered old", ObservedGeneration: 1, LastTransitionTime: metav1.NewTime(t0),
	}}
	e := newTestEnv(t, rel, kustomization("meetme-ct", "old", &metav1.Condition{Status: metav1.ConditionTrue}))
	e.reconcile()
	if job := e.onlyJob(); job.Name != "meetme-render-2-1" {
		t.Fatalf("job %q, want meetme-render-2-1", job.Name)
	}
	if c := cond(e.release(), v1alpha1.ConditionReady); c.Status == metav1.ConditionTrue {
		t.Fatalf("Ready=True for an unrendered generation: %+v", c)
	}
}

func TestSetReadyNeedsCurrentGeneration(t *testing.T) {
	r := &Reconciler{Now: func() time.Time { return t0 }}
	rel := newRelease()
	rel.Generation = 2
	rel.Status.Artifact = &v1alpha1.ArtifactRef{Revision: "rev"}
	rel.Status.Conditions = []metav1.Condition{
		{Type: v1alpha1.ConditionRendered, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonRendered, ObservedGeneration: 1},
		{Type: v1alpha1.ConditionApplied, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonApplied, ObservedGeneration: 2},
	}
	r.setReady(rel)
	if c := cond(rel, v1alpha1.ConditionReady); c.Status != metav1.ConditionUnknown || c.Reason != v1alpha1.ReasonProgressing {
		t.Fatalf("Ready = %+v, want Unknown/Progressing", c)
	}
	rel.Status.Conditions[0].ObservedGeneration = 2
	rel.Status.Conditions[1].ObservedGeneration = 1
	r.setReady(rel)
	if c := cond(rel, v1alpha1.ConditionReady); c.Status == metav1.ConditionTrue {
		t.Fatalf("Ready = %+v with Applied of an older generation", c)
	}
	rel.Status.Conditions[1].ObservedGeneration = 2
	r.setReady(rel)
	if c := cond(rel, v1alpha1.ConditionReady); c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %+v, want True", c)
	}
}

func TestReleaseLabel(t *testing.T) {
	long := strings.Repeat("a", 60) + "-" + strings.Repeat("b", 20)
	tests := []struct{ name, want string }{
		{"meetme", "meetme"},
		{strings.Repeat("x", 63), strings.Repeat("x", 63)},
	}
	for _, tt := range tests {
		if got := releaseLabel(tt.name); got != tt.want {
			t.Errorf("releaseLabel(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
	got := releaseLabel(long)
	if len(got) != 63 || !strings.HasPrefix(got, long[:52]+"-") {
		t.Fatalf("releaseLabel(long) = %q", got)
	}
	if errs := validation.IsValidLabelValue(got); len(errs) > 0 {
		t.Fatalf("invalid label value %q: %v", got, errs)
	}
	if releaseLabel(long+"c") == got {
		t.Fatal("different long names share a label")
	}
}

func TestReconcileLongName(t *testing.T) {
	rel := newRelease()
	rel.Name = strings.Repeat("a", 70)
	e := newTestEnv(t, rel)
	key := types.NamespacedName{Namespace: "apps", Name: rel.Name}
	if _, err := e.r.Reconcile(e.ctx, ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	job := e.onlyJob()
	for _, labels := range []map[string]string{job.Labels, job.Spec.Template.Labels} {
		if v := labels[LabelRelease]; v != releaseLabel(rel.Name) || len(validation.IsValidLabelValue(v)) > 0 {
			t.Fatalf("label %q", v)
		}
	}
	cm, ok := e.configMap(jobValuesConfigMap(job))
	if !ok || cm.Labels[LabelRelease] != releaseLabel(rel.Name) {
		t.Fatalf("values ConfigMap %+v", cm)
	}
	e.finishJob(job, jobLogs(t, okPayload()), testDigest)
	if _, err := e.r.Reconcile(e.ctx, ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	got := &v1alpha1.CtRelease{}
	if err := e.c.Get(e.ctx, key, got); err != nil {
		t.Fatal(err)
	}
	wantCond(t, got, v1alpha1.ConditionRendered, metav1.ConditionTrue, v1alpha1.ReasonRendered)
	lg, ok := e.configMap(lastGoodName(rel.Name))
	if !ok || lg.Labels[LabelRelease] != releaseLabel(rel.Name) {
		t.Fatalf("last-good %+v", lg)
	}
}

// TestReconcileCapsUntrustedText: text from the render reaches the status
// and events only capped, so the status update cannot fail on its size.
func TestReconcileCapsUntrustedText(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	failed := rendercontract.Payload{OK: false, CT: strings.Repeat("v", 5000), Diagnostics: diag.List{
		{Code: strings.Repeat("c", 5000), File: strings.Repeat("f", 5000), Line: 1, Column: 1, Message: strings.Repeat("m", 100000)},
	}}
	e.finishJob(e.onlyJob(), jobLogs(t, failed), testDigest)
	e.reconcile()
	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonRenderFailed)
	for _, c := range rel.Status.Conditions {
		if len(c.Message) > maxMessageBytes {
			t.Fatalf("%s message is %d bytes", c.Type, len(c.Message))
		}
	}
	d := rel.Status.Diagnostics[0]
	if len(d.Message) > maxDiagnosticMessageBytes || len(d.File) > maxFieldBytes || len(d.Code) > maxFieldBytes || len(rel.Status.CT) > maxFieldBytes {
		t.Fatalf("diagnostic sizes: message %d, file %d, code %d, ct %d", len(d.Message), len(d.File), len(d.Code), len(rel.Status.CT))
	}
	for _, ev := range e.drainEvents() {
		if len(ev) > maxMessageBytes+100 {
			t.Fatalf("event of %d bytes", len(ev))
		}
	}
}

func TestReconcileCapsPolicyViolations(t *testing.T) {
	e := newTestEnv(t, newRelease())
	e.reconcile()
	p := rendercontract.Payload{OK: true}
	for i := 0; i < 600; i++ {
		p.Files = append(p.Files, rendercontract.File{
			Name:    fmt.Sprintf("v1-ConfigMap-cm-%03d.yaml", i),
			Content: fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm-%03d\n  namespace: other\n", i),
		})
	}
	e.finishJob(e.onlyJob(), jobLogs(t, p), testDigest)
	e.reconcile()
	rel := e.release()
	wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonPolicyViolation)
	msg := cond(rel, v1alpha1.ConditionRendered).Message
	if len(msg) > maxMessageBytes || !strings.Contains(msg, "more") || !strings.HasPrefix(msg, `ConfigMap/cm-000: namespace "other"`) {
		t.Fatalf("message (%d bytes) %q", len(msg), msg)
	}
	for _, ev := range e.drainEvents() {
		if len(ev) > maxMessageBytes+100 {
			t.Fatalf("event of %d bytes", len(ev))
		}
	}
}

func appPolicy(name string, sel metav1.LabelSelector, types []networkingv1.PolicyType, egress []networkingv1.NetworkPolicyEgressRule, ingress []networkingv1.NetworkPolicyIngressRule) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "apps"},
		Spec:       networkingv1.NetworkPolicySpec{PodSelector: sel, PolicyTypes: types, Egress: egress, Ingress: ingress},
	}
}

func TestReconcileIsolationBroken(t *testing.T) {
	allowAll := []networkingv1.NetworkPolicyEgressRule{{}}
	allowIn := []networkingv1.NetworkPolicyIngressRule{{}}
	exclude := metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: LabelRender, Operator: metav1.LabelSelectorOpDoesNotExist}}}
	tests := []struct {
		name   string
		policy *networkingv1.NetworkPolicy
		broken bool
	}{
		{"all pods, egress allowed", appPolicy("allow-egress", metav1.LabelSelector{}, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, allowAll, nil), true},
		{"all pods, ingress allowed (default policy types)", appPolicy("allow-in", metav1.LabelSelector{}, nil, nil, allowIn), true},
		{"selects the render label", appPolicy("render", metav1.LabelSelector{MatchLabels: map[string]string{LabelRender: "true"}}, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, allowAll, nil), true},
		{"excludes render pods", appPolicy("app", exclude, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, allowAll, nil), false},
		{"other pods only", appPolicy("web", metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, nil, nil, allowIn), false},
		{"deny only", appPolicy("deny", metav1.LabelSelector{}, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, nil, nil), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t, newRelease(), tt.policy)
			e.reconcile()
			rel := e.release()
			if !tt.broken {
				e.onlyJob()
				wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionUnknown, v1alpha1.ReasonProgressing)
				return
			}
			if jobs := e.jobs(); len(jobs) != 0 {
				t.Fatalf("render Job started although NetworkPolicy %s opens render pods", tt.policy.Name)
			}
			if _, ok := e.configMap("meetme-ct-values-1-1"); ok {
				t.Fatal("values ConfigMap created")
			}
			wantCond(t, rel, v1alpha1.ConditionRendered, metav1.ConditionFalse, v1alpha1.ReasonIsolationBroken)
			if msg := cond(rel, v1alpha1.ConditionRendered).Message; !strings.Contains(msg, tt.policy.Name) {
				t.Fatalf("message %q does not name the policy", msg)
			}
			if ev := strings.Join(e.drainEvents(), "\n"); !strings.Contains(ev, "Warning IsolationBroken") {
				t.Fatalf("events:\n%s", ev)
			}

			// Removing the policy lets the render start after the backoff.
			if err := e.c.Delete(e.ctx, tt.policy); err != nil {
				t.Fatal(err)
			}
			e.reconcile()
			if len(e.jobs()) != 0 {
				t.Fatal("retried before the backoff")
			}
			e.now = e.now.Add(retryDelay(1) + time.Second)
			e.reconcile()
			if job := e.onlyJob(); job.Name != "meetme-render-1-2" {
				t.Fatalf("job %q", job.Name)
			}
		})
	}
}

func TestRestoreIsolationBroken(t *testing.T) {
	rel := newRelease()
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Status.LastRenderedImage = "ghcr.io/krs2k/meetme-ct@" + testDigest
	lastGood := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: []metav1.OwnerReference{ownerRef(rel)}},
		Data:       map[string]string{"values.yaml": "a: 1\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest},
	}
	open := appPolicy("allow-egress", metav1.LabelSelector{}, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, []networkingv1.NetworkPolicyEgressRule{{}}, nil)
	e := newTestEnv(t, rel, lastGood, open)
	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.jobs()) != 0 {
		t.Fatal("restore Job started although isolation is broken")
	}
	if !e.r.restorePending(types.NamespacedName{Namespace: "apps", Name: "meetme"}) {
		t.Fatal("restore not retried later")
	}
}

// TestRestoreSuspended: a suspended CtRelease gets its last good artifact
// back after a restart, and its current spec is not rendered.
func TestRestoreSuspended(t *testing.T) {
	rel := newRelease()
	rel.Generation = 2
	rel.Spec.Suspend = true
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Annotations = map[string]string{annotationAttempt: "1-1"}
	rel.Status = v1alpha1.CtReleaseStatus{
		ObservedGeneration: 1,
		LastRenderedImage:  "ghcr.io/krs2k/meetme-ct@" + testDigest,
		Conditions: []metav1.Condition{{
			Type: v1alpha1.ConditionRendered, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonRendered,
			Message: "rendered", ObservedGeneration: 1, LastTransitionTime: metav1.NewTime(t0.Add(-time.Hour)),
		}},
	}
	lastGood := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: []metav1.OwnerReference{ownerRef(rel)}},
		Data: map[string]string{"values.yaml": "replicas: 2\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest,
			"ref": "ghcr.io/krs2k/meetme-ct:main-abc"},
	}
	e := newTestEnv(t, rel, lastGood)
	if err := e.r.RestoreLastGood(e.ctx); err != nil {
		t.Fatal(err)
	}
	job := e.onlyJob()
	if job.Name != "meetme-render-restore-2" {
		t.Fatalf("job %q, want the restore", job.Name)
	}
	e.finishJob(job, jobLogs(t, okPayload()), testDigest)
	e.reconcile()

	ea, ok := e.externalArtifact()
	if !ok {
		t.Fatal("artifact of a suspended CtRelease not restored")
	}
	wantRev := "main-abc@" + testDigest + "/values@" + valuesHashOf("replicas: 2\n")
	if rev, _, _ := unstructured.NestedString(ea.Object, "status", "artifact", "revision"); rev != wantRev {
		t.Fatalf("revision %q, want %q", rev, wantRev)
	}
	if got := e.release(); got.Status.Artifact == nil || got.Status.Artifact.Revision != wantRev {
		t.Fatalf("status.artifact %+v", got.Status.Artifact)
	}
	if files := storeFiles(t, e.dir); len(files) != 1 {
		t.Fatalf("store files %v", files)
	}
	// The current spec stays unrendered while suspended.
	e.reconcile()
	if jobs := e.jobs(); len(jobs) != 0 {
		t.Fatalf("suspended CtRelease rendered: %s", jobs[0].Name)
	}
}

func TestRestoreIgnoresStaleLastGood(t *testing.T) {
	// A last-good ConfigMap left by an earlier CtRelease of the same name
	// (another UID) is not restored.
	rel := newRelease()
	rel.Finalizers = []string{FinalizerArtifact}
	rel.Status.LastRenderedImage = "ghcr.io/krs2k/meetme-ct@" + testDigest
	old := newRelease()
	old.UID = "uid-old"
	for _, owners := range [][]metav1.OwnerReference{{ownerRef(old)}, nil} {
		lastGood := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "meetme-ct-last-good", Namespace: "apps", OwnerReferences: owners},
			Data:       map[string]string{"values.yaml": "a: 1\n", "image": "ghcr.io/krs2k/meetme-ct@" + testDigest},
		}
		e := newTestEnv(t, rel.DeepCopy(), lastGood)
		if err := e.r.RestoreLastGood(e.ctx); err != nil {
			t.Fatal(err)
		}
		if jobs := e.jobs(); len(jobs) != 0 {
			t.Fatalf("owners %v: restored a stale last-good state: %s", owners, jobs[0].Name)
		}
	}
}

func TestPendingRestoreClearedOnDelete(t *testing.T) {
	key := types.NamespacedName{Namespace: "apps", Name: "meetme"}
	rel := newRelease()
	rel.Finalizers = []string{FinalizerArtifact}
	now := metav1.NewTime(t0)
	rel.DeletionTimestamp = &now
	e := newTestEnv(t, rel)
	e.r.markPendingRestore(key, true)
	e.r.rerender = map[types.NamespacedName]bool{key: true}
	e.reconcile()
	if e.r.restorePending(key) || e.r.rerender[key] {
		t.Fatal("finalize left the pending restore or rerender")
	}

	// A CtRelease that is gone (deleted while the controller was down).
	e = newTestEnv(t)
	e.r.markPendingRestore(key, true)
	e.r.rerender = map[types.NamespacedName]bool{key: true}
	e.reconcile()
	if e.r.restorePending(key) || e.r.rerender[key] {
		t.Fatal("a missing CtRelease left the pending restore or rerender")
	}
}

// A NetworkPolicy that stays broken must not turn the retries into a loop:
// every retry waits again, measured from the last attempt.
func TestReconcileIsolationBrokenBackoffHolds(t *testing.T) {
	policy := appPolicy("allow-egress", metav1.LabelSelector{}, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, []networkingv1.NetworkPolicyEgressRule{{}}, nil)
	e := newTestEnv(t, newRelease(), policy)
	e.reconcile()
	for i := 1; i <= 10; i++ {
		e.now = e.now.Add(retryDelay(i) + time.Second)
		e.reconcile() // the retry: still broken
		before := e.release().Annotations[annotationAttempt]
		e.reconcile() // right after it: must wait, not retry again
		if after := e.release().Annotations[annotationAttempt]; after != before {
			t.Fatalf("retry %d: attempt moved from %s to %s without waiting", i, before, after)
		}
	}
	if len(e.jobs()) != 0 {
		t.Fatal("render Job started although the NetworkPolicy still opens render pods")
	}
}
