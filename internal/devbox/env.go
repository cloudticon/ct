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
		s.Enabled, s.Commit, s.Image, s.Note = false, "", "", note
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
		if err := e.reconcile(ctx); err != nil && ctx.Err() == nil {
			e.log.Error("reconcile", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-e.wake:
		}
	}
}

func (e *Env) reconcile(ctx context.Context) error {
	st, err := e.loadState(ctx)
	if err != nil {
		return err
	}
	if !st.Enabled {
		return e.ensureOff(ctx)
	}
	e.isOff = false
	commit := e.boxCommit(ctx)
	st, err = e.changeState(ctx, func(s *state) (bool, error) {
		switch {
		case !s.Enabled:
			return false, nil
		case commit != "" && commit != s.LastCommit: // a push is use too
			s.LastCommit, s.LastUsed = commit, e.now()
		case e.now().Sub(s.LastUsed) > e.idle:
			s.Enabled, s.Commit, s.Image = false, "", ""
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
		return e.ensureOff(ctx)
	}
	return errors.Join(e.scale(ctx, 1, e.project.Namespace, e.services()...),
		e.scale(ctx, 1, e.project.Box.Namespace, e.project.Box.Deployment))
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
	if _, err := e.cluster.DeleteRelease(ctx, p.Namespace, p.Release, k8s.DeleteOpts{}); err != nil {
		return err
	}
	if err := e.deleteLeftovers(ctx); err != nil {
		return err
	}
	if err := e.scale(ctx, 0, p.Namespace, e.services()...); err != nil {
		return err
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
	var errs []error
	for _, pod := range pods.Items {
		errs = append(errs, ignoreNotFound(e.kube.CoreV1().Pods(ns).Delete(ctx, pod.Name, metav1.DeleteOptions{})))
	}
	return errors.Join(errs...)
}

func (e *Env) waitNoPods(ctx context.Context, ns, app string) error {
	ctx, cancel := context.WithTimeout(ctx, boxGoneWait)
	defer cancel()
	for {
		pods, err := e.kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=" + app})
		if err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("pods of %s/%s are still there: %w", ns, app, ctx.Err())
		case <-time.After(pollEvery):
		}
	}
}
