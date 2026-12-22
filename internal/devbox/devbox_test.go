package devbox

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"crypto"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/cloudticon/ct/pkg/k8s"
	"github.com/cloudticon/ct/pkg/k8s/k8stest"
)

var (
	sha1  = strings.Repeat("a", 40)
	sha2  = strings.Repeat("b", 40)
	quiet = slog.New(slog.DiscardHandler)
)

func testProject() Project {
	return Project{
		URL: "https://web-dev.example.com", Namespace: "web-dev", Release: "web",
		App: Target{"web", "web"}, Database: Target{"postgres", "postgres"}, Services: []string{"photos"},
		Box: Box{"web-box", "devbox"}, ImagePrefix: "ghcr.io/acme/web:devbox-",
	}
}

// world is an environment on a fake cluster. Pods follow the scale of their
// Deployment, files are what the containers hold.
type world struct {
	*Env
	kube     *fake.Clientset
	cluster  *k8stest.Fake
	clock    time.Time
	replicas map[string]int32
	files    map[string]string // "<container>:<path>"
	execErr  map[string]error  // by container
	execs    []k8stest.ExecCall
	released int
	mu       sync.Mutex
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{cluster: k8stest.NewFake(), clock: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		replicas: map[string]int32{"postgres": 1, "photos": 1, "devbox": 1}, files: map[string]string{}, execErr: map[string]error{}}
	w.kube = fake.NewSimpleClientset(
		deployment("web-dev", "postgres"), deployment("web-dev", "photos"), deployment("web-box", "devbox"),
		pod("web-dev", "postgres", "postgres"), pod("web-dev", "photos", "photos"), boxPod())
	w.kube.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		name := a.(k8stesting.GetAction).GetName()
		return true, &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: autoscalingv1.ScaleSpec{Replicas: w.replicas[name]}}, nil
	})
	w.kube.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return false, nil, nil
		}
		sc := a.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
		w.replicas[sc.Name] = sc.Spec.Replicas
		gvr := corev1.SchemeGroupVersion.WithResource("pods")
		if sc.Spec.Replicas == 0 {
			_ = w.kube.Tracker().Delete(gvr, a.GetNamespace(), sc.Name)
		} else {
			p := pod(a.GetNamespace(), sc.Name, sc.Name)
			if sc.Name == "devbox" {
				p = boxPod()
			}
			_ = w.kube.Tracker().Add(p)
		}
		return true, sc, nil
	})
	w.cluster.DeleteHook = func(ns, release string) (int, error) {
		assert.Zero(t, w.replicas["devbox"], "the box must be gone before the app is deleted")
		assert.Equal(t, "web-dev/web", ns+"/"+release)
		w.released++
		_ = w.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "web-dev", "web")
		_ = w.kube.Tracker().Delete(appsv1.SchemeGroupVersion.WithResource("deployments"), "web-dev", "web")
		return 1, nil
	}
	w.cluster.ExecHook = func(ns, name string, opts k8s.ExecOpts) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.execs = append(w.execs, k8stest.ExecCall{Namespace: ns, Pod: name, Opts: opts})
		if err := w.execErr[opts.Container]; err != nil {
			fmt.Fprint(opts.Stderr, "FATAL: broken\nmore")
			return err
		}
		script := opts.Command[len(opts.Command)-1]
		if list, ok := strings.CutPrefix(script, "for f in "); ok {
			list, _, _ = strings.Cut(list, ";")
			for _, path := range strings.Fields(list) {
				fmt.Fprint(opts.Stdout, w.files[opts.Container+":"+path]+"\x01")
			}
		} else {
			fmt.Fprint(opts.Stdout, "output of "+script)
		}
		return nil
	}
	w.Env = NewEnv("web", testProject(), 48*time.Hour, w.kube, w.cluster, quiet)
	w.Env.now = func() time.Time { return w.clock }
	return w
}

func deployment(ns, name string) *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
}

func pod(ns, app, container string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: app, Labels: map[string]string{"app": app}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: container, Image: "node"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: container, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}},
	}
}

func boxPod() *corev1.Pod {
	p := pod("web-box", "devbox", "devbox")
	git := p.Status.ContainerStatuses[0]
	git.Name = gitContainer
	p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, git)
	return p
}

func (w *world) add(t *testing.T, objs ...runtime.Object) {
	t.Helper()
	for _, o := range objs {
		require.NoError(t, w.kube.Tracker().Add(o))
	}
}

func (w *world) on(t *testing.T) {
	t.Helper()
	require.NoError(t, w.TurnOn(t.Context(), "release/1.0.0"))
	require.NoError(t, w.reconcile(t.Context()))
	w.add(t, deployment("web-dev", "web"), pod("web-dev", "web", "web"))
	w.files["web:"+appRunning] = sha1
	w.files["devbox:"+boxMark] = sha1 + "\na.txt\n#end"
}

func TestNeverTurnedOnIsOff(t *testing.T) {
	w := newWorld(t)
	require.NoError(t, w.reconcile(t.Context()))
	assert.Equal(t, map[string]int32{"postgres": 0, "photos": 0, "devbox": 0}, w.replicas)
	st, err := w.Status(t.Context())
	require.NoError(t, err)
	assert.False(t, st.Enabled)
	assert.Zero(t, st.Pods)
}

func TestTurnOnAndOff(t *testing.T) {
	w := newWorld(t)
	require.NoError(t, w.reconcile(t.Context()))
	w.on(t)
	assert.Equal(t, map[string]int32{"postgres": 1, "photos": 1, "devbox": 1}, w.replicas)
	cm, err := w.kube.CoreV1().ConfigMaps("web-box").Get(t.Context(), stateConfigMap, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "release/1.0.0", cm.Data["BRANCH"])

	// Made by hand from the box: gone too.
	w.add(t, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "web-dev", Name: "once"}},
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "web-dev", Name: "cron"}}, deployment("web-dev", "extra"))
	require.NoError(t, w.TurnOff(t.Context(), "done"))
	require.NoError(t, w.reconcile(t.Context()))
	assert.Equal(t, map[string]int32{"postgres": 0, "photos": 0, "devbox": 0}, w.replicas)
	left, _ := w.kube.AppsV1().Deployments("web-dev").List(t.Context(), metav1.ListOptions{})
	assert.Len(t, left.Items, 2, "only the Deployments of GitOps stay")
	jobs, _ := w.kube.BatchV1().Jobs("web-dev").List(t.Context(), metav1.ListOptions{})
	assert.Empty(t, jobs.Items)
	st, err := w.Status(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "done", st.Note)
	assert.Zero(t, st.Pods)

	released := w.released
	require.NoError(t, w.reconcile(t.Context()))
	assert.Equal(t, released, w.released, "nothing to do when everything is gone")
	w.add(t, pod("web-dev", "stray", "x"))
	require.NoError(t, w.reconcile(t.Context()))
	assert.Greater(t, w.released, released)
}

func TestTurnOn_RefusesOddBranches(t *testing.T) {
	w := newWorld(t)
	for _, b := range []string{"", "-x", "a b", "a;b", "refs/heads/x", "a..b", "$(x)", "x\ny"} {
		require.Error(t, w.TurnOn(t.Context(), b), b)
	}
}

func TestIdle(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	ctx := t.Context()
	require.NoError(t, w.reconcile(ctx)) // sees sha1

	w.clock = w.clock.Add(47 * time.Hour)
	w.files["devbox:"+boxMark] = sha2 // a push
	require.NoError(t, w.reconcile(ctx))
	w.clock = w.clock.Add(47 * time.Hour)
	_, err := w.RunCommand(ctx, "app", "true", time.Second) // a tool
	require.NoError(t, err)
	w.clock = w.clock.Add(47 * time.Hour)
	_, err = w.Status(ctx) // looking is not use
	require.NoError(t, err)
	require.NoError(t, w.reconcile(ctx))
	assert.EqualValues(t, 1, w.replicas["devbox"])

	w.clock = w.clock.Add(2 * time.Hour)
	require.NoError(t, w.reconcile(ctx))
	assert.Zero(t, w.replicas["devbox"])
	assert.Zero(t, w.replicas["postgres"])
	st, _ := w.Status(ctx)
	assert.False(t, st.Enabled)
	assert.Contains(t, st.Note, "without use")
	_, err = w.RunCommand(ctx, "app", "true", time.Second)
	require.ErrorIs(t, err, errOff)
}

func TestStatus(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	st, err := w.Status(t.Context())
	require.NoError(t, err)
	assert.True(t, st.Ready)
	assert.Equal(t, Part{Running: true, Commit: sha1}, st.App)
	assert.Equal(t, Part{Running: true, Commit: sha1}, st.Box)
	assert.Equal(t, Part{Running: true}, st.Database)

	w.files["devbox:"+boxMark] = sha2 // pushed, the app still answers with the old one
	w.files["web:"+appLastError] = "npm ci failed"
	w.files["devbox:"+gitError] = "cannot fetch"
	w.execErr["postgres"] = utilexec.CodeExitError{Err: fmt.Errorf("x"), Code: 2}
	st, err = w.Status(t.Context())
	require.NoError(t, err)
	assert.False(t, st.Ready)
	assert.Equal(t, sha1, st.App.Commit)
	assert.Equal(t, "npm ci failed", st.App.LastError)
	assert.Equal(t, "cannot fetch", st.Box.Error)
	assert.Equal(t, Part{Error: "FATAL: broken"}, st.Database)
}

func TestStatus_ContainerProblems(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	p := pod("web-dev", "web", "web")
	p.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "no such image"}}
	p.Status.ContainerStatuses[0].LastTerminationState = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}
	require.NoError(t, w.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), p, "web-dev"))
	st, err := w.Status(t.Context())
	require.NoError(t, err)
	assert.False(t, st.App.Running)
	assert.Equal(t, "ImagePullBackOff no such image", st.App.Error)
	assert.Contains(t, st.App.LastError, "OOMKilled")
}

func TestCIImageAndBack(t *testing.T) {
	w := newWorld(t)
	require.ErrorIs(t, w.UseImage(t.Context(), sha2), errOff)
	w.on(t)
	require.Error(t, w.UseImage(t.Context(), "main-abc"))
	require.NoError(t, w.UseImage(t.Context(), sha2))
	cm, _ := w.kube.CoreV1().ConfigMaps("web-box").Get(t.Context(), stateConfigMap, metav1.GetOptions{})
	assert.Equal(t, sha2, cm.Data["COMMIT"])
	assert.Equal(t, "ghcr.io/acme/web:devbox-"+sha2, cm.Data["CI_IMAGE"])
	_, err := w.kube.CoreV1().Pods("web-box").Get(t.Context(), "devbox", metav1.GetOptions{})
	require.Error(t, err, "the box restarts to read the change")
	w.add(t, boxPod())
	_, err = w.kube.CoreV1().Pods("web-dev").Get(t.Context(), "postgres", metav1.GetOptions{})
	require.NoError(t, err, "the database stays")

	p := pod("web-dev", "web", "web")
	p.Spec.Containers[0].Image = cm.Data["CI_IMAGE"]
	gvr := corev1.SchemeGroupVersion.WithResource("pods")
	require.NoError(t, w.kube.Tracker().Update(gvr, p, "web-dev"))
	st, _ := w.Status(t.Context())
	assert.False(t, st.Ready)
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	require.NoError(t, w.kube.Tracker().Update(gvr, p, "web-dev"))
	st, _ = w.Status(t.Context())
	assert.True(t, st.Ready)
	assert.Equal(t, "image", st.Mode)
	assert.Equal(t, sha2, st.App.Commit)

	require.NoError(t, w.UseSource(t.Context()))
	cm, _ = w.kube.CoreV1().ConfigMaps("web-box").Get(t.Context(), stateConfigMap, metav1.GetOptions{})
	assert.Empty(t, cm.Data["CI_IMAGE"])
	assert.Equal(t, "release/1.0.0", cm.Data["BRANCH"])
}

func TestRunCommand(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	out, err := w.RunCommand(t.Context(), "box", "psql", 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "output of psql", out)
	last := w.execs[len(w.execs)-1]
	assert.Equal(t, "web-box", last.Namespace)
	assert.Equal(t, "devbox", last.Opts.Container)
	assert.Equal(t, []string{"timeout", "-k", "2", "5", "sh", "-c", "psql"}, last.Opts.Command)
	_, err = w.RunCommand(t.Context(), "git", "env", time.Second)
	require.Error(t, err, "the container with the GitHub token is closed")
}

func TestRestartAndClear(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	ctx := t.Context()
	exists := func(ns, name string) bool {
		_, err := w.kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		return err == nil
	}
	require.NoError(t, w.Restart(ctx, "app", false))
	assert.True(t, exists("web-dev", "web"), "restarts in place")
	assert.Contains(t, w.execs[len(w.execs)-1].Opts.Command[6], "touch "+appRestart)
	require.NoError(t, w.ClearDatabase(ctx))
	assert.False(t, exists("web-dev", "postgres"))
	assert.True(t, exists("web-dev", "web"))
	require.NoError(t, w.Restart(ctx, "app", true))
	assert.False(t, exists("web-dev", "web"))
	require.NoError(t, w.Restart(ctx, "box", false))
	assert.False(t, exists("web-box", "devbox"))
	require.Error(t, w.Restart(ctx, "database", false))
}

// A release that cannot be deleted (a kind the server may not read) keeps
// nothing running and does not block the next runs.
func TestTurnOff_ForbiddenRelease(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	ctx := t.Context()
	w.add(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "web-dev", Name: "ct-inventory-web"}})
	w.cluster.DeleteHook = func(string, string) (int, error) {
		return 0, fmt.Errorf("deleting resources: %w", apierrors.NewForbidden(schema.GroupResource{Resource: "roles"}, "x", nil))
	}
	require.NoError(t, w.TurnOff(ctx, "done"))
	require.NoError(t, w.reconcile(ctx))
	_, err := w.kube.CoreV1().ConfigMaps("web-dev").Get(ctx, "ct-inventory-web", metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err))
	assert.Equal(t, map[string]int32{"postgres": 0, "photos": 0, "devbox": 0}, w.replicas)

	w = newWorld(t)
	w.on(t)
	w.add(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "web-dev", Name: "ct-inventory-web"}})
	w.cluster.DeleteHook = func(string, string) (int, error) {
		return 0, fmt.Errorf("deleting: %w", errors.Join(apierrors.NewForbidden(schema.GroupResource{Resource: "roles"}, "x", nil), errors.New("the API is down")))
	}
	require.NoError(t, w.TurnOff(ctx, "done"))
	require.Error(t, w.reconcile(ctx), "tries again")
	assert.Zero(t, w.replicas["postgres"], "the rest goes anyway")
	_, err = w.kube.CoreV1().ConfigMaps("web-dev").Get(ctx, "ct-inventory-web", metav1.GetOptions{})
	require.NoError(t, err, "an object may still be there")
}

func TestQuickOffAndOnStartsClean(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	require.NoError(t, w.TurnOff(t.Context(), "done"))
	require.NoError(t, w.TurnOn(t.Context(), "release/2.0.0"))
	released := w.released
	require.NoError(t, w.reconcile(t.Context()))
	assert.Equal(t, released+1, w.released, "the old release and database went first")
	assert.EqualValues(t, 1, w.replicas["postgres"])
	st, err := w.loadState(t.Context())
	require.NoError(t, err)
	assert.False(t, st.Cleanup)
	require.NoError(t, w.reconcile(t.Context()))
	assert.Equal(t, released+1, w.released, "once")
}

func (w *world) podExists(ns, name string) bool {
	_, err := w.kube.CoreV1().Pods(ns).Get(context.Background(), name, metav1.GetOptions{})
	return err == nil
}

func TestBoxWithAnOldStateRestarts(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	w.files["devbox:"+gitFollows] = "branch=release/1.0.0 commit="
	w.files["devbox:"+boxFollows] = "image="
	require.NoError(t, w.reconcile(t.Context()))
	assert.True(t, w.podExists("web-box", "devbox"))
	w.files["devbox:"+gitFollows] = "branch=release/0.9.0 commit="
	st, err := w.Status(t.Context())
	require.NoError(t, err)
	assert.False(t, st.Ready, "the commit of the other branch does not count")
	assert.Contains(t, st.Box.Error, "restarting to follow")
	require.NoError(t, w.reconcile(t.Context()))
	assert.False(t, w.podExists("web-box", "devbox"))
}

func TestReplacedDatabaseRestartsTheImage(t *testing.T) {
	w := newWorld(t)
	w.on(t)
	ctx := t.Context()
	pods := corev1.SchemeGroupVersion.WithResource("pods")
	db := pod("web-dev", "postgres", "postgres")
	setUID := func(uid string) {
		db.UID = types.UID(uid)
		require.NoError(t, w.kube.Tracker().Update(pods, db, "web-dev"))
	}
	setUID("one")
	require.NoError(t, w.reconcile(ctx))
	setUID("two")
	require.NoError(t, w.reconcile(ctx))
	assert.True(t, w.podExists("web-dev", "web"), "the sources look themselves")
	require.NoError(t, w.UseImage(ctx, sha2))
	require.NoError(t, w.reconcile(ctx))
	assert.True(t, w.podExists("web-dev", "web"))
	setUID("three")
	require.NoError(t, w.reconcile(ctx))
	assert.False(t, w.podExists("web-dev", "web"))
}

func TestStatus_NotReady(t *testing.T) {
	ready := func(change func(*world)) Status {
		w := newWorld(t)
		w.on(t)
		change(w)
		st, err := w.Status(t.Context())
		require.NoError(t, err)
		return st
	}
	assert.True(t, ready(func(*world) {}).Ready)
	pods, deployments := corev1.SchemeGroupVersion.WithResource("pods"), appsv1.SchemeGroupVersion.WithResource("deployments")

	// The box asked for the image, the pod of the sources still answers with that commit.
	st := ready(func(w *world) { require.NoError(t, w.UseImage(t.Context(), sha1)) })
	assert.False(t, st.Ready)
	assert.Contains(t, st.App.Error, "still runs the sources")
	// And the other way round.
	st = ready(func(w *world) {
		p := pod("web-dev", "web", "web")
		p.Spec.Containers[0].Image = testProject().ImagePrefix + sha1
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		require.NoError(t, w.kube.Tracker().Update(pods, p, "web-dev"))
	})
	assert.False(t, st.Ready)
	assert.Contains(t, st.App.Error, "still runs the image")

	st = ready(func(w *world) {
		d := deployment("web-dev", "web")
		d.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Message: "exceeded quota"}}
		require.NoError(t, w.kube.Tracker().Update(deployments, d, "web-dev"))
	})
	assert.False(t, st.Ready)
	assert.Equal(t, "exceeded quota", st.App.Error)

	st = ready(func(w *world) { w.files["devbox:"+boxError] = "ct dev ended: exceeded quota" })
	assert.False(t, st.Ready, "the code is new, the manifests are not")

	st = ready(func(w *world) {
		p := pod("web-box", "devbox", "devbox")
		p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{Name: gitContainer,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError"}}})
		require.NoError(t, w.kube.Tracker().Update(pods, p, "web-box"))
	})
	assert.False(t, st.Box.Running)
	assert.Contains(t, st.Box.Error, "CreateContainerConfigError")
}

func TestTailBuffer(t *testing.T) {
	b := &tailBuffer{max: 4}
	_, _ = io.WriteString(b, "abc")
	_, _ = io.WriteString(b, "def")
	assert.Equal(t, "[only the last 4 bytes]\ncdef", b.String())
}

func TestLoadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	good := `
publicURL: https://box.example.com
auth: { teamDomain: "https://t.cloudflareaccess.com", audience: aud, allowedEmails: [me@example.com] }
idleAfter: 5m
projects:
  web:
    url: https://web-dev.example.com
    namespace: web-dev
    release: web
    app: { deployment: web, container: web }
    database: { deployment: postgres, container: postgres }
    box: { namespace: web-box, deployment: devbox }
`
	load := func(s string) (*Config, error) {
		require.NoError(t, os.WriteFile(path, []byte(s), 0o600))
		return LoadConfig(path)
	}
	cfg, err := load(good)
	require.NoError(t, err)
	assert.Equal(t, 5*time.Minute, cfg.IdleAfter.Duration)
	for _, bad := range []string{
		strings.Replace(good, "[me@example.com]", "[]", 1),
		strings.Replace(good, "idleAfter", "idleafter2", 1),
		strings.Replace(good, "namespace: web-box", "namespace: web-dev", 1),
		strings.Replace(good, "audience: aud", `audience: ""`, 1),
		strings.Replace(good, "https://box", "http://box", 1),
	} {
		_, err := load(bad)
		require.Error(t, err)
	}
}

// The whole way in: Access JWT, host, identity, tool, audit log.
func TestHTTP(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	cfg := &Config{PublicURL: "https://box.example.com",
		Auth: Auth{TeamDomain: "https://t.cloudflareaccess.com", Audience: "aud", AllowedEmails: []string{"Me@example.com"}}}
	token := func(key *rsa.PrivateKey, change func(map[string]any)) string {
		claims := map[string]any{"iss": cfg.Auth.TeamDomain, "aud": []string{"aud"}, "email": "me@example.com",
			"exp": time.Now().Add(time.Hour).Unix(), "sub": "x"}
		if change != nil {
			change(claims)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
		require.NoError(t, err)
		payload, _ := json.Marshal(claims)
		jws, err := signer.Sign(payload)
		require.NoError(t, err)
		s, err := jws.CompactSerialize()
		require.NoError(t, err)
		return s
	}
	w := newWorld(t)
	w.on(t)
	var audit strings.Builder
	log := slog.New(slog.NewJSONHandler(&audit, nil))
	verifier := newAccessVerifier(cfg.Auth, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{key.Public()}}, quiet)
	h := Handler(cfg, NewServer(map[string]*Env{"web": w.Env}, log, "test"), verifier.Verify, log)

	call := func(host, header, token, tool string, args map[string]any) (int, string) {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args}})
		r := httptest.NewRequest(http.MethodPost, "https://"+host+"/mcp", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			r.Header.Set(header, token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	const jwt = "Cf-Access-Jwt-Assertion"
	web := map[string]any{"project": "web"}

	code, body := call("box.example.com", jwt, token(key, nil), "status", web)
	require.Equal(t, 200, code, body)
	assert.Contains(t, body, sha1)
	assert.Contains(t, audit.String(), `"login":"me@example.com"`)

	w.cluster.ExecHook = func(_, _ string, o k8s.ExecOpts) error {
		fmt.Fprint(o.Stderr, "boom")
		return utilexec.CodeExitError{Err: fmt.Errorf("x"), Code: 3}
	}
	code, body = call("box.example.com", jwt, token(key, nil), "run_command", map[string]any{"project": "web", "where": "app", "command": "false"})
	require.Equal(t, 200, code, body)
	assert.Contains(t, body, `exit code 3\nboom`)
	assert.Contains(t, audit.String(), `"command":"false"`)
	assert.NotContains(t, audit.String(), "boom", "results are not logged")

	for name, c := range map[string]struct{ host, header, token string }{
		"no token":       {"box.example.com", jwt, ""},
		"authorization":  {"box.example.com", "Authorization", "Bearer " + token(key, nil)},
		"other key":      {"box.example.com", jwt, token(other, nil)},
		"other audience": {"box.example.com", jwt, token(key, func(c map[string]any) { c["aud"] = []string{"else"} })},
		"other team":     {"box.example.com", jwt, token(key, func(c map[string]any) { c["iss"] = "https://x.cloudflareaccess.com" })},
		"expired":        {"box.example.com", jwt, token(key, func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() })},
		"other person":   {"box.example.com", jwt, token(key, func(c map[string]any) { c["email"] = "you@example.com" })},
		"service token":  {"box.example.com", jwt, token(key, func(c map[string]any) { delete(c, "email") })},
	} {
		code, _ := call(c.host, c.header, c.token, "status", web)
		assert.Equal(t, 401, code, name)
	}
	code, _ = call("evil.example.com", jwt, token(key, nil), "status", web)
	assert.Equal(t, 403, code)
}

func TestToolSchemas(t *testing.T) {
	ct, st := mcp.NewInMemoryTransports()
	srv := NewServer(map[string]*Env{}, quiet, "test")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = srv.Run(ctx, st) }()
	c, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	tools, err := c.ListTools(ctx, nil)
	require.NoError(t, err)
	names := []string{}
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		schema, _ := json.Marshal(tool.InputSchema)
		if tool.Name != "list_projects" {
			assert.Contains(t, string(schema), `"project":{`, tool.Name)
		}
	}
	assert.ElementsMatch(t, []string{"list_projects", "status", "turn_on", "turn_off", "restart", "clear_database", "logs", "run_command", "use_ci_image", "use_source"}, names)
	res, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "list_projects"})
	require.NoError(t, err)
	assert.True(t, res.IsError, "no identity, no answer")
}
