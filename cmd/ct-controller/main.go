// Command ct-controller renders CtRelease resources in closed Jobs and
// publishes the results as Flux ExternalArtifacts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/cloudticon/ct/api/v1alpha1"
	"github.com/cloudticon/ct/internal/controller"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// options are the command-line settings.
type options struct {
	MetricsAddr     string
	ProbeAddr       string
	ArtifactAddr    string
	ArtifactDir     string
	ArtifactBaseURL string
	LeaderElect     bool
}

func parseFlags(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("ct-controller", flag.ContinueOnError)
	fs.StringVar(&o.MetricsAddr, "metrics-addr", ":8080", "address of the metrics endpoint")
	fs.StringVar(&o.ProbeAddr, "probe-addr", ":8081", "address of the /healthz and /readyz probes")
	fs.StringVar(&o.ArtifactAddr, "artifact-addr", ":9090", "address of the artifact HTTP server")
	fs.StringVar(&o.ArtifactDir, "artifact-dir", "/data", "directory that holds the artifact packages")
	fs.StringVar(&o.ArtifactBaseURL, "artifact-base-url", "http://ct-controller.ct-system.svc.cluster.local:9090",
		"base URL under which Flux reads the artifacts")
	fs.BoolVar(&o.LeaderElect, "leader-elect", true, "elect a leader so that only one replica reconciles")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	return o, nil
}

func main() {
	opts, err := parseFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}
	ctrl.SetLogger(zap.New())
	if err := run(ctrl.SetupSignalHandler(), opts); err != nil {
		ctrl.Log.Error(err, "ct-controller failed")
		os.Exit(1)
	}
}

func run(ctx context.Context, o options) error {
	log := ctrl.Log.WithName("setup")
	log.Info("starting ct-controller", "version", version)

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: o.MetricsAddr},
		HealthProbeBindAddress: o.ProbeAddr,
		LeaderElection:         o.LeaderElect,
		LeaderElectionID:       "ct-controller.ct.cloudticon.com",
		Cache:                  cacheOptions(),
		// ConfigMaps and NetworkPolicies are read live: the controller has
		// no watch on them (and caching all ConfigMaps would hold the whole
		// cluster's data in memory). NetworkPolicies are listed live for the
		// isolation check.
		Client: client.Options{Cache: &client.CacheOptions{
			DisableFor: []client.Object{&corev1.ConfigMap{}, &networkingv1.NetworkPolicy{}},
		}},
	})
	if err != nil {
		return fmt.Errorf("create manager: %w", err)
	}

	clientset, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		return fmt.Errorf("create clientset: %w", err)
	}
	store := controller.NewStore(o.ArtifactDir, o.ArtifactBaseURL)
	ready := make(chan struct{})
	r := &controller.Reconciler{
		Client:   mgr.GetClient(),
		Logs:     controller.PodLogReader{Clientset: clientset},
		Store:    store,
		Scope:    scopeFunc(mgr.GetRESTMapper()),
		Recorder: mgr.GetEventRecorderFor("ct-controller"), //nolint:staticcheck
		Now:      time.Now,
		Ready:    ready,
	}
	if err := r.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up reconciler: %w", err)
	}
	if err := mgr.Add(&artifactServer{addr: o.ArtifactAddr, handler: store.Handler()}); err != nil {
		return err
	}
	if err := mgr.Add(restoreRunnable(mgr, r, ready)); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctx)
}

// cacheOptions caches only render Jobs and their pods: the controller reads
// no other Job or Pod, and caching every one in the cluster would cost
// memory for nothing.
func cacheOptions() cache.Options {
	render := labels.SelectorFromSet(labels.Set{controller.LabelRender: "true"})
	return cache.Options{ByObject: map[client.Object]cache.ByObject{
		&batchv1.Job{}: {Label: render},
		&corev1.Pod{}:  {Label: render},
	}}
}

// scopeFunc tells from the REST mapper whether a kind is namespaced.
func scopeFunc(mapper meta.RESTMapper) controller.ScopeFunc {
	return func(gvk schema.GroupVersionKind) (bool, error) {
		mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return false, err
		}
		return mapping.Scope.Name() == meta.RESTScopeNameNamespace, nil
	}
}

// restoreRunnable brings the last good artifacts back, then opens the gate
// that lets the reconciler work. It runs only in the leader, after the
// cache has synced, and retries until it succeeds: no reconcile may publish
// before the restore is done.
func restoreRunnable(mgr manager.Manager, r *controller.Reconciler, ready chan struct{}) manager.Runnable {
	return manager.RunnableFunc(func(ctx context.Context) error {
		log := ctrl.Log.WithName("restore")
		if !mgr.GetCache().WaitForCacheSync(ctx) {
			return errors.New("cache did not sync")
		}
		for {
			err := r.RestoreLastGood(ctx)
			if err == nil {
				close(ready)
				log.Info("last good artifacts restored")
				<-ctx.Done()
				return nil
			}
			log.Error(err, "restoring last good artifacts failed, retrying")
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(10 * time.Second):
			}
		}
	})
}

// artifactServer serves the artifact store over HTTP. It does not need the
// leader lease, so a standby replica can serve the files as well.
type artifactServer struct {
	addr    string
	handler http.Handler
}

func (s *artifactServer) NeedLeaderElection() bool { return false }

func (s *artifactServer) Start(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.addr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}
