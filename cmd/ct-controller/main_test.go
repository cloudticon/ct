package main

import (
	"reflect"
	"testing"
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
