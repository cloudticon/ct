package main

import (
	"reflect"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/cloudticon/ct/internal/controller"
)

func TestFlagsDefaults(t *testing.T) {
	got, err := parseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := options{
		MetricsAddr:     ":8080",
		ProbeAddr:       ":8081",
		ArtifactAddr:    ":9090",
		ArtifactDir:     "/data",
		ArtifactBaseURL: "http://ct-controller.ct-system.svc.cluster.local:9090",
		LeaderElect:     true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
}

func TestFlagsOverride(t *testing.T) {
	got, err := parseFlags([]string{"--leader-elect=false", "--artifact-dir=/tmp/x", "--artifact-addr=:1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.LeaderElect || got.ArtifactDir != "/tmp/x" || got.ArtifactAddr != ":1" {
		t.Fatalf("overrides not applied: %+v", got)
	}
}

func TestFlagsUnknown(t *testing.T) {
	if _, err := parseFlags([]string{"--nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func TestCacheOnlyRenderJobsAndPods(t *testing.T) {
	opts := cacheOptions()
	render := labels.Set{controller.LabelRender: "true"}
	for _, obj := range []string{"Job", "Pod"} {
		var found bool
		for o, by := range opts.ByObject {
			switch o.(type) {
			case *batchv1.Job:
				found = found || obj == "Job"
			case *corev1.Pod:
				found = found || obj == "Pod"
			default:
				continue
			}
			if by.Label == nil || !by.Label.Matches(render) || by.Label.Matches(labels.Set{"app": "web"}) {
				t.Fatalf("%T cache selector %v", o, by.Label)
			}
		}
		if !found {
			t.Fatalf("no cache selector for %s", obj)
		}
	}
}
