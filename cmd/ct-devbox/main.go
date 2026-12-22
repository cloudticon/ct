// Command ct-devbox is an MCP server that switches development environments
// (a git branch running through `ct dev`) on and off.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/cloudticon/ct/internal/devbox"
	"github.com/cloudticon/ct/pkg/k8s"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	config := flag.String("config", "/etc/ct-devbox/config.yaml", "settings file")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(*config, log); err != nil {
		log.Error("stopped", "error", err)
		os.Exit(1)
	}
}

func run(path string, log *slog.Logger) error {
	cfg, err := devbox.LoadConfig(path)
	if err != nil {
		return err
	}
	// In the cluster this is the pod's service account.
	rest, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
	if err != nil {
		return err
	}
	kube, err := kubernetes.NewForConfig(rest)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	envs := map[string]*devbox.Env{}
	var workers sync.WaitGroup
	for name, p := range cfg.Projects {
		cluster, err := k8s.NewLiveCluster(k8s.LiveOpts{DefaultNamespace: p.Namespace})
		if err != nil {
			return err
		}
		env := devbox.NewEnv(name, p, cfg.IdleAfter.Duration, kube, cluster, log)
		envs[name] = env
		workers.Add(1)
		go func() { defer workers.Done(); env.Run(ctx, time.Minute) }()
	}

	verifier := devbox.NewAccessVerifier(ctx, cfg.Auth, &http.Client{Timeout: 30 * time.Second}, log)
	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           devbox.Handler(cfg, devbox.NewServer(envs, log, version), verifier.Verify, log),
		ReadHeaderTimeout: 10 * time.Second,
	}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	log.Info("listening", "addr", cfg.Listen, "public", cfg.PublicURL, "projects", cfg.ProjectNames(), "version", version)
	select {
	case err = <-failed:
		stop()
	case <-ctx.Done():
		grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = server.Shutdown(grace)
	}
	workers.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
