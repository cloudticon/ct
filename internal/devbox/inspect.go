package devbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cloudticon/ct/pkg/k8s"
)

// Files the box and the app write about themselves. `error` files disappear
// when the problem does, `last-error` files stay.
const (
	appRunning   = "/tmp/devbox/running"
	appError     = "/tmp/devbox/error"
	appLastError = "/tmp/devbox/last-error"
	appRestart   = "/tmp/devbox/restart"
	boxMark      = "/work/src/zz.devbox-commit"
	gitError     = "/work/git-error"
	gitLastError = "/work/git-last-error"
	boxError     = "/work/box-error"
	boxLastError = "/work/box-last-error"
	// What the two containers of the box started with.
	gitFollows = "/work/git-follows"
	boxFollows = "/work/box-follows"
	// boxContainer runs commands; the other container of the box holds the
	// GitHub token and is never entered.
	boxContainer = "devbox"
	gitContainer = "git"
)

const (
	probeTimeout = 10 * time.Second
	maxOutput    = 64 << 10
)

// Part is one of the database, the app and the box.
type Part struct {
	Running   bool   `json:"running"`
	Commit    string `json:"commit,omitempty" jsonschema:"the app: the commit that really answers; the box: the last commit it fetched"`
	Error     string `json:"error,omitempty" jsonschema:"what is wrong now"`
	LastError string `json:"lastError,omitempty" jsonschema:"the last thing that went wrong, possibly fixed since"`
}

// Status is the answer of the status tool.
type Status struct {
	Project    string `json:"project"`
	Enabled    bool   `json:"enabled"`
	Note       string `json:"note,omitempty"`
	URL        string `json:"url,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Mode       string `json:"mode,omitempty" jsonschema:"source (files of the branch) or image (built by CI)"`
	Image      string `json:"image,omitempty"`
	Ready      bool   `json:"ready" jsonschema:"the app answers with the last commit the box fetched and nothing is wrong"`
	TurnsOffAt string `json:"turnsOffAt,omitempty" jsonschema:"when it switches itself off if nobody uses it"`
	Problem    string `json:"problem,omitempty" jsonschema:"why the environment cannot be switched on or off now; it keeps trying"`
	Pods       int    `json:"pods" jsonschema:"pods that still exist, all parts together"`
	Database   Part   `json:"database"`
	App        Part   `json:"app"`
	Box        Part   `json:"box"`
}

// Status looks at the three parts. It does not count as use.
func (e *Env) Status(ctx context.Context) (Status, error) {
	st, err := e.loadState(ctx)
	if err != nil {
		return Status{}, err
	}
	p := e.project
	out := Status{Project: e.name, Enabled: st.Enabled, Note: st.Note}
	e.problemMu.Lock()
	out.Problem = e.problem
	e.problemMu.Unlock()
	if out.Pods, err = e.countPods(ctx); err != nil {
		return Status{}, err
	}
	if !st.Enabled {
		return out, nil
	}
	out.URL, out.Branch, out.Image, out.Mode = p.URL, st.Branch, st.Image, "source"
	if st.Image != "" {
		out.Mode = "image"
	}
	out.TurnsOffAt = st.LastUsed.Add(e.idle).UTC().Format(time.RFC3339)

	var wg sync.WaitGroup
	for _, f := range []func(){
		func() { out.Database = e.databaseStatus(ctx) },
		func() { out.App = e.appStatus(ctx, st) },
		func() { out.Box = e.boxStatus(ctx, st) },
	} {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	wg.Wait()
	want := out.Box.Commit
	if st.Commit != "" {
		want = st.Commit
	}
	out.Ready = !st.Cleanup && out.App.Running && out.App.Error == "" && out.Database.Running && out.Box.Error == "" &&
		want != "" && out.App.Commit == want
	return out, nil
}

func (e *Env) databaseStatus(ctx context.Context) Part {
	t := e.project.Database
	pod, part := e.findPod(ctx, e.project.Namespace, t.Deployment, t.Container)
	if pod == nil || part.Error != "" {
		return part
	}
	// A query, not pg_isready: that one is happy with a broken data directory.
	out, err := e.exec(ctx, pod, t.Container, probeTimeout,
		`psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "select 1" 2>&1`)
	if err != nil {
		part.Error = firstNonEmpty(oneLine(out), err.Error())
		return part
	}
	part.Running = true
	return part
}

func (e *Env) appStatus(ctx context.Context, st state) Part {
	t := e.project.App
	pod, part := e.findPod(ctx, e.project.Namespace, t.Deployment, t.Container)
	if pod == nil || part.Error != "" {
		return part
	}
	problem := e.rolloutProblem(ctx, e.project.Namespace, t.Deployment)
	image := containerImage(pod, t.Container)
	if prefix := e.project.ImagePrefix; prefix != "" && strings.HasPrefix(image, prefix) {
		// A CI image keeps its probes: ready means that it answers.
		part.Running, part.Commit = podReady(pod), strings.TrimPrefix(image, prefix)
		switch {
		case problem != "":
			part.Error = problem
		case image != st.Image:
			part.Error = "still runs the image " + image
		case !part.Running:
			part.Error = "the image does not answer its readiness probe yet"
		}
		return part
	}
	files, err := e.readFiles(ctx, pod, t.Container, appRunning, appError, appLastError)
	if err != nil {
		part.Error = err.Error()
		return part
	}
	part.Commit = files[appRunning]
	part.Running = part.Commit != ""
	part.Error = joinNonEmpty(problem, files[appError])
	switch {
	case part.Error != "":
	case st.Image != "":
		part.Error = "still runs the sources, not the image"
	case !part.Running:
		part.Error = "starting"
	}
	part.LastError = firstNonEmpty(files[appLastError], part.LastError)
	return part
}

func (e *Env) boxStatus(ctx context.Context, st state) Part {
	b := e.project.Box
	pod, part := e.findPod(ctx, b.Namespace, b.Deployment, boxContainer)
	if pod == nil || part.Error != "" {
		return part
	}
	git := containerPart(pod, gitContainer)
	files, err := e.readFiles(ctx, pod, boxContainer, boxMark, gitError, boxError, gitLastError, boxLastError, gitFollows, boxFollows)
	if err != nil {
		part.Error = err.Error()
		return part
	}
	if git.Error != "" {
		git.Error = "fetching the branch: " + git.Error
	}
	part.Running = git.Error == ""
	part.Error = joinNonEmpty(git.Error, files[gitError], files[boxError])
	part.LastError = firstNonEmpty(joinNonEmpty(files[gitLastError], files[boxLastError]), part.LastError, git.LastError)
	if !followsState(files, st) {
		part.Error = joinNonEmpty("restarting to follow the new branch or image", part.Error)
		return part // its commit says nothing about the wanted branch
	}
	part.Commit, _, _ = strings.Cut(files[boxMark], "\n")
	return part
}

// followsState tells whether the box started with this state. A file that is
// not there yet does not count against it: the box is starting.
func followsState(files map[string]string, st state) bool {
	git, box := files[gitFollows], files[boxFollows]
	return (git == "" || git == "branch="+st.Branch+" commit="+st.Commit) &&
		(box == "" || box == "image="+st.Image)
}

// findPod returns the newest live pod of a Deployment and what Kubernetes
// says about its container. Without a pod the Part tells why.
func (e *Env) findPod(ctx context.Context, ns, app, container string) (*corev1.Pod, Part) {
	pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=" + app})
	if err != nil {
		return nil, Part{Error: err.Error()}
	}
	var pod *corev1.Pod
	for i := range pods.Items {
		c := &pods.Items[i]
		if c.DeletionTimestamp == nil && (pod == nil || pod.CreationTimestamp.Before(&c.CreationTimestamp)) {
			pod = c
		}
	}
	if pod == nil {
		return nil, Part{Error: e.whyNoPod(ctx, ns, app)}
	}
	return pod, containerPart(pod, container)
}

// containerPart is what Kubernetes says about one container.
func containerPart(pod *corev1.Pod, container string) Part {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
			return Part{Error: "cannot be scheduled: " + cond.Message}
		}
	}
	part := Part{Error: "the container is starting"}
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != container {
			continue
		}
		if t := cs.LastTerminationState.Terminated; t != nil {
			part.LastError = fmt.Sprintf("%s the container ended: %s, exit code %d",
				t.FinishedAt.UTC().Format(time.RFC3339), t.Reason, t.ExitCode)
		}
		switch {
		case cs.State.Running != nil:
			part.Error = ""
		case cs.State.Waiting != nil:
			part.Error = strings.TrimSpace(cs.State.Waiting.Reason + " " + cs.State.Waiting.Message)
		case cs.State.Terminated != nil:
			part.Error = fmt.Sprintf("the container ended: %s, exit code %d", cs.State.Terminated.Reason, cs.State.Terminated.ExitCode)
		}
	}
	return part
}

func (e *Env) whyNoPod(ctx context.Context, ns, app string) string {
	d, err := e.kube.AppsV1().Deployments(ns).Get(ctx, app, metav1.GetOptions{})
	if err != nil {
		if ns == e.project.Namespace && app == e.project.App.Deployment {
			return "not deployed yet (the box deploys it, see its error)"
		}
		return err.Error()
	}
	return firstNonEmpty(replicaFailure(d), "no pod yet")
}

// rolloutProblem tells why a new version of a Deployment does not come up
// while the pod of the old one still answers.
func (e *Env) rolloutProblem(ctx context.Context, ns, app string) string {
	d, err := e.kube.AppsV1().Deployments(ns).Get(ctx, app, metav1.GetOptions{})
	if err != nil {
		return err.Error()
	}
	return replicaFailure(d)
}

// replicaFailure is set when a quota or an admission rule refuses the pods.
func replicaFailure(d *appsv1.Deployment) string {
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue {
			return c.Message
		}
	}
	return ""
}

func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func containerImage(pod *corev1.Pod, name string) string {
	for _, c := range pod.Spec.Containers {
		if c.Name == name {
			return c.Image
		}
	}
	return ""
}

// readFiles returns the trimmed contents of small files; missing = "".
func (e *Env) readFiles(ctx context.Context, pod *corev1.Pod, container string, paths ...string) (map[string]string, error) {
	out, err := e.exec(ctx, pod, container, probeTimeout,
		`for f in `+strings.Join(paths, " ")+`; do head -c 2000 "$f" 2>/dev/null; printf '\001'; done`)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(out, "\x01")
	files := make(map[string]string, len(paths))
	for i, path := range paths {
		if i < len(parts) {
			files[path] = strings.TrimSpace(parts[i])
		}
	}
	return files, nil
}

// exec runs a shell script in a container. `timeout` ends it in the pod too:
// closing the stream would leave it running.
func (e *Env) exec(ctx context.Context, pod *corev1.Pod, container string, limit time.Duration, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit+5*time.Second)
	defer cancel()
	out := &tailBuffer{max: maxOutput}
	err := e.cluster.ExecPod(ctx, pod.Namespace, pod.Name, k8s.ExecOpts{
		Container: container,
		Command:   []string{"timeout", "-k", "2", fmt.Sprint(int(limit.Seconds())), "sh", "-c", script},
		Stdout:    out,
		Stderr:    out,
	})
	return out.String(), err
}

// RunCommand runs a script in the app or in the box.
func (e *Env) RunCommand(ctx context.Context, where, script string, limit time.Duration) (string, error) {
	if _, err := e.touch(ctx); err != nil {
		return "", err
	}
	ns, app, container := e.project.Namespace, e.project.App.Deployment, e.project.App.Container
	switch where {
	case "app":
	case "box":
		ns, app, container = e.project.Box.Namespace, e.project.Box.Deployment, boxContainer
	default:
		return "", errors.New(`where must be "app" or "box"`)
	}
	pod, part := e.findPod(ctx, ns, app, container)
	if pod == nil || part.Error != "" {
		return "", fmt.Errorf("the %s does not run: %s", where, part.Error)
	}
	return e.exec(ctx, pod, container, limit, script)
}

// Logs returns the end of the log of one part.
func (e *Env) Logs(ctx context.Context, of string, lines int64, previous bool) (string, error) {
	if _, err := e.touch(ctx); err != nil {
		return "", err
	}
	p := e.project
	ns, app, container := p.Namespace, p.App.Deployment, p.App.Container
	switch of {
	case "app":
	case "database":
		app, container = p.Database.Deployment, p.Database.Container
	case "box":
		ns, app, container = p.Box.Namespace, p.Box.Deployment, boxContainer
	case "git":
		ns, app, container = p.Box.Namespace, p.Box.Deployment, gitContainer
	default:
		return "", errors.New("of must be app, database, box or git")
	}
	pod, part := e.findPod(ctx, ns, app, container)
	if pod == nil {
		return "", errors.New(part.Error)
	}
	stream, err := e.kube.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container: container, TailLines: &lines, Previous: previous, Timestamps: true,
	}).Stream(ctx)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	out := &tailBuffer{max: maxOutput}
	_, err = io.Copy(out, stream)
	return out.String(), err
}

// Restart restarts one part. The app restarts in place, keeping its installed
// libraries, unless clean asks for a new pod.
func (e *Env) Restart(ctx context.Context, what string, clean bool) error {
	st, err := e.touch(ctx)
	if err != nil {
		return err
	}
	p := e.project
	switch what {
	case "box":
		return e.deletePods(ctx, p.Box.Namespace, p.Box.Deployment)
	case "app":
		if clean || st.Image != "" || !e.restartInPlace(ctx) {
			return e.deletePods(ctx, p.Namespace, p.App.Deployment)
		}
		return nil
	}
	return errors.New(`what must be "app" or "box"`)
}

// restartInPlace asks the supervisor of the sources (dev-run.sh) for a
// restart. The app does not count as running from this moment on.
func (e *Env) restartInPlace(ctx context.Context) bool {
	t := e.project.App
	pod, part := e.findPod(ctx, e.project.Namespace, t.Deployment, t.Container)
	if pod == nil || part.Error != "" {
		return false
	}
	_, err := e.exec(ctx, pod, t.Container, probeTimeout, "rm -f "+appRunning+" && touch "+appRestart)
	return err == nil
}

// ClearDatabase replaces the database with an empty one and restarts the app,
// which migrates it.
func (e *Env) ClearDatabase(ctx context.Context) error {
	st, err := e.touch(ctx)
	if err != nil {
		return err
	}
	p := e.project
	old, _ := e.findPod(ctx, p.Namespace, p.Database.Deployment, p.Database.Container)
	if err := e.deletePods(ctx, p.Namespace, p.Database.Deployment); err != nil {
		return err
	}
	if old != nil { // or the app would come back to it and migrate nothing
		if err := e.waitGone(ctx, old); err != nil {
			return err
		}
	}
	if _, err := e.changeState(ctx, func(s *state) (bool, error) { s.DatabaseID = ""; return true, nil }); err != nil {
		return err
	}
	if st.Image != "" || !e.restartInPlace(ctx) {
		return e.deletePods(ctx, e.project.Namespace, e.project.App.Deployment)
	}
	return nil
}

// tailBuffer keeps the last max bytes. Exec writes from two goroutines.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
	cut bool
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Write(p)
	if over := b.buf.Len() - b.max; over > 0 {
		b.buf.Next(over)
		b.cut = true
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := strings.ToValidUTF8(b.buf.String(), "")
	if b.cut {
		s = fmt.Sprintf("[only the last %d bytes]\n", b.max) + s
	}
	return s
}

func oneLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func joinNonEmpty(values ...string) string {
	var kept []string
	for _, v := range values {
		if v != "" {
			kept = append(kept, v)
		}
	}
	return strings.Join(kept, "; ")
}
