package devbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/cloudticon/ct/pkg/k8s"
)

var (
	errOff      = errors.New("the environment is off: call turn_on first")
	branchRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	commitRe    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	boxGoneWait = 90 * time.Second
	pollEvery   = time.Second
)

// Env is one environment. Tools write the wanted state and wake the worker
// (Run), the only place that scales and deletes objects.
type Env struct {
	name    string
	project Project
	idle    time.Duration
	kube    kubernetes.Interface
	cluster k8s.Cluster
	log     *slog.Logger
	now     func() time.Time

	stateMu sync.Mutex
	wake    chan struct{}
	isOff   bool // the worker's: everything was removed and nothing appeared since

	problemMu sync.Mutex
	problem   string // what the last run of the worker failed on
}

// NewEnv returns the environment of one project.
func NewEnv(name string, p Project, idle time.Duration, kube kubernetes.Interface, cluster k8s.Cluster, log *slog.Logger) *Env {
	return &Env{name: name, project: p, idle: idle, kube: kube, cluster: cluster,
		log: log.With("project", name), now: time.Now, wake: make(chan struct{}, 1)}
}

func (e *Env) wakeUp() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// TurnOn starts the environment on a branch, or moves a running one to it.
func (e *Env) TurnOn(ctx context.Context, branch string) error {
	if !branchRe.MatchString(branch) || strings.Contains(branch, "..") || strings.HasPrefix(branch, "refs/") {
		return fmt.Errorf("%q is not a branch name", branch)
	}
	return e.switchTo(ctx, func(s *state) error {
		s.Enabled, s.Branch, s.Commit, s.Image, s.Note = true, branch, "", "", ""
		return nil
	})
}

// UseImage runs the image CI built from commit; the database stays.
func (e *Env) UseImage(ctx context.Context, commit string) error {
	if e.project.ImagePrefix == "" {
		return errors.New("this project has no CI image (imagePrefix in the settings)")
	}
	if !commitRe.MatchString(commit) {
		return errors.New("commit must be the full 40-character hash")
	}
	return e.switchTo(ctx, func(s *state) error {
		if !s.Enabled {
			return errOff
		}
		s.Commit, s.Image = commit, e.project.ImagePrefix+commit
		return nil
	})
}

// UseSource goes back from a CI image to the sources of the branch.
func (e *Env) UseSource(ctx context.Context) error {
	return e.switchTo(ctx, func(s *state) error {
		if !s.Enabled {
			return errOff
		}
		s.Commit, s.Image = "", ""
		return nil
	})
}

// switchTo changes what the box follows. The box reads it when it starts.
func (e *Env) switchTo(ctx context.Context, change func(*state) error) error {
	restartBox := false
	_, err := e.changeState(ctx, func(s *state) (bool, error) {
		old := *s
		if err := change(s); err != nil {
			return false, err
		}
		s.LastUsed = e.now()
		restartBox = old.Enabled && (old.Branch != s.Branch || old.Commit != s.Commit || old.Image != s.Image)
		return true, nil
	})
	if err != nil {
		return err
	}
	e.wakeUp()
	if restartBox {
		return e.deletePods(ctx, e.project.Box.Namespace, e.project.Box.Deployment)
	}
	return nil
}

// TurnOff switches the environment off; the worker does the rest.
func (e *Env) TurnOff(ctx context.Context, note string) error {
	_, err := e.changeState(ctx, func(s *state) (bool, error) {
		s.Enabled, s.Cleanup, s.Commit, s.Image, s.Note = false, true, "", "", note
		return true, nil
	})
	e.wakeUp()
	return err
}

// Run keeps the cluster in the wanted state until ctx ends.
func (e *Env) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		err := e.reconcile(ctx)
		if err != nil && ctx.Err() == nil {
			e.log.Error("reconcile", "error", err)
		}
		e.setProblem(err)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-e.wake:
		}
	}
}

func (e *Env) setProblem(err error) {
	e.problemMu.Lock()
	defer e.problemMu.Unlock()
	e.problem = ""
	if err != nil {
		e.problem = err.Error()
	}
}

func (e *Env) reconcile(ctx context.Context) error {
	st, err := e.loadState(ctx)
	if err != nil {
		return err
	}
	if !st.Enabled || st.Cleanup {
		if err := e.ensureOff(ctx); err != nil {
			return err
		}
		if st, err = e.cleanedUp(ctx); err != nil || !st.Enabled {
			return err
		}
	}
	e.isOff = false
	commit := e.boxStatus(ctx, st).Commit
	st, err = e.changeState(ctx, func(s *state) (bool, error) {
		switch {
		case !s.Enabled:
			return false, nil
		case commit != "" && commit != s.LastCommit: // a push is use too
			s.LastCommit, s.LastUsed = commit, e.now()
		case e.now().Sub(s.LastUsed) > e.idle:
			s.Enabled, s.Cleanup, s.Commit, s.Image = false, true, "", ""
			s.Note = fmt.Sprintf("switched off after %s without use", e.idle)
			e.log.Info("idle, switching off", "lastUsed", s.LastUsed)
		default:
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if !st.Enabled {
		if err := e.ensureOff(ctx); err != nil {
			return err
		}
		_, err := e.cleanedUp(ctx)
		return err
	}
	return errors.Join(e.scale(ctx, 1, e.project.Namespace, e.services()...),
		e.scale(ctx, 1, e.project.Box.Namespace, e.project.Box.Deployment),
		e.refollow(ctx, st), e.checkDatabase(ctx))
}

func (e *Env) cleanedUp(ctx context.Context) (state, error) {
	return e.changeState(ctx, func(s *state) (bool, error) {
		write := s.Cleanup
		s.Cleanup, s.DatabaseID = false, ""
		return write, nil
	})
}

// refollow restarts a box that started before the last change of the state.
func (e *Env) refollow(ctx context.Context, st state) error {
	b := e.project.Box
	pod, part := e.findPod(ctx, b.Namespace, b.Deployment, boxContainer)
	if pod == nil || part.Error != "" {
		return nil
	}
	files, err := e.readFiles(ctx, pod, boxContainer, gitFollows, boxFollows)
	if err != nil || followsState(files, st) {
		return nil // a box that cannot answer shows in the status
	}
	e.log.Info("the box follows an old state, restarting it")
	return e.deletePods(ctx, b.Namespace, b.Deployment)
}

// checkDatabase restarts a CI image when its database was replaced: only a
// start of the app migrates the new, empty one. The sources look themselves.
func (e *Env) checkDatabase(ctx context.Context) error {
	t := e.project.Database
	pod, part := e.findPod(ctx, e.project.Namespace, t.Deployment, t.Container)
	if pod == nil || part.Error != "" {
		return nil
	}
	id := string(pod.UID)
	st, err := e.loadState(ctx)
	if err != nil || !st.Enabled || st.DatabaseID == id {
		return err
	}
	if st.DatabaseID != "" && st.Image != "" {
		e.log.Info("the database was replaced, restarting the app")
		if err := e.deletePods(ctx, e.project.Namespace, e.project.App.Deployment); err != nil {
			return err // the old ID stays: tried again
		}
	}
	_, err = e.changeState(ctx, func(s *state) (bool, error) {
		s.DatabaseID = id
		return s.Enabled, nil
	})
	return err
}

// services are the Deployments of the app's namespace that GitOps owns.
func (e *Env) services() []string {
	return append([]string{e.project.Database.Deployment}, e.project.Services...)
}

// ensureOff removes everything that runs. The box goes first: it would put
// the app back.
func (e *Env) ensureOff(ctx context.Context) error {
	p := e.project
	if e.isOff {
		n, err := e.countPods(ctx)
		if err != nil || n == 0 {
			return err
		}
		e.isOff = false
	}
	if err := e.scale(ctx, 0, p.Box.Namespace, p.Box.Deployment); err != nil {
		return err
	}
	if err := e.waitNoPods(ctx, p.Box.Namespace, p.Box.Deployment); err != nil {
		return err
	}
	// Each step runs whatever the others say: nothing may keep pods alive.
	_, err := e.cluster.DeleteRelease(ctx, p.Namespace, p.Release, k8s.DeleteOpts{})
	if allForbidden(err) {
		// The branch rendered a kind the box may not create, so there is
		// nothing to delete; the inventory still names it.
		e.log.Warn("dropping the inventory of the release", "error", err)
		err = ignoreNotFound(e.kube.CoreV1().ConfigMaps(p.Namespace).Delete(ctx, "ct-inventory-"+p.Release, metav1.DeleteOptions{}))
	}
	if err := errors.Join(err, e.deleteLeftovers(ctx), e.scale(ctx, 0, p.Namespace, e.services()...)); err != nil {
		return err
	}
	// Scaled back up too soon, the old database pod would simply stay.
	for _, name := range e.services() {
		if err := e.waitNoPods(ctx, p.Namespace, name); err != nil {
			return err
		}
	}
	e.isOff = true
	return nil
}

func (e *Env) countPods(ctx context.Context) (int, error) {
	n := 0
	for _, ns := range []string{e.project.Namespace, e.project.Box.Namespace} {
		pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return 0, err
		}
		n += len(pods.Items)
	}
	return n, nil
}

// deleteLeftovers removes workloads that somebody made by hand.
func (e *Env) deleteLeftovers(ctx context.Context) error {
	ns := e.project.Namespace
	background := metav1.DeletePropagationBackground
	opts := metav1.DeleteOptions{PropagationPolicy: &background}
	var errs []error
	deployments, err := e.kube.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, d := range deployments.Items {
		if !slices.Contains(e.services(), d.Name) {
			errs = append(errs, ignoreNotFound(e.kube.AppsV1().Deployments(ns).Delete(ctx, d.Name, opts)))
		}
	}
	crons, err := e.kube.BatchV1().CronJobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, c := range crons.Items {
		errs = append(errs, ignoreNotFound(e.kube.BatchV1().CronJobs(ns).Delete(ctx, c.Name, opts)))
	}
	jobs, err := e.kube.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, j := range jobs.Items {
		errs = append(errs, ignoreNotFound(e.kube.BatchV1().Jobs(ns).Delete(ctx, j.Name, opts)))
	}
	return errors.Join(errs...)
}

// allForbidden tells whether every error joined in err is a refusal.
func allForbidden(err error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		return !slices.ContainsFunc(e.Unwrap(), func(err error) bool { return !allForbidden(err) })
	case interface{ Unwrap() error }:
		return allForbidden(e.Unwrap())
	}
	return apierrors.IsForbidden(err)
}

func ignoreNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (e *Env) scale(ctx context.Context, replicas int32, ns string, names ...string) error {
	var errs []error
	for _, name := range names {
		sc, err := e.kube.AppsV1().Deployments(ns).GetScale(ctx, name, metav1.GetOptions{})
		if err == nil && sc.Spec.Replicas != replicas {
			sc.Spec.Replicas = replicas
			_, err = e.kube.AppsV1().Deployments(ns).UpdateScale(ctx, name, sc, metav1.UpdateOptions{})
			e.log.Info("scaled", "namespace", ns, "deployment", name, "replicas", replicas, "error", err)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("scaling %s/%s: %w", ns, name, err))
		}
	}
	return errors.Join(errs...)
}

func (e *Env) deletePods(ctx context.Context, ns, app string) error {
	pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=" + app})
	if err != nil {
		return err
	}
	grace := int64(2) // Postgres would wait for its clients
	var errs []error
	for _, pod := range pods.Items {
		errs = append(errs, ignoreNotFound(e.kube.CoreV1().Pods(ns).Delete(ctx, pod.Name, metav1.DeleteOptions{GracePeriodSeconds: &grace})))
	}
	return errors.Join(errs...)
}

func (e *Env) waitNoPods(ctx context.Context, ns, app string) error {
	return poll(ctx, "pods of "+ns+"/"+app, func(ctx context.Context) (bool, error) {
		pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=" + app})
		return err == nil && len(pods.Items) == 0, err
	})
}

func (e *Env) waitGone(ctx context.Context, pod *corev1.Pod) error {
	return poll(ctx, "pod "+pod.Name, func(ctx context.Context) (bool, error) {
		now, err := e.kube.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return err == nil && now.UID != pod.UID, err
	})
}

// poll waits until gone says so.
func poll(ctx context.Context, what string, gone func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, boxGoneWait)
	defer cancel()
	for {
		done, err := gone(ctx)
		if done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: still there: %w", what, ctx.Err())
		case <-time.After(pollEvery):
		}
	}
}
