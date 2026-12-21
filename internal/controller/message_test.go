package controller

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncate(t *testing.T) {
	tests := []struct {
		in   string
		max  int
		want string
	}{
		{"short", 10, "short"},
		{"exactly10!", 10, "exactly10!"},
		{"0123456789abc", 10, "0123456…"},
		{"ąąąąąą", 8, "ąą…"}, // 2-byte runes: no rune is split
	}
	for _, tt := range tests {
		got := truncate(tt.in, tt.max)
		if got != tt.want || len(got) > tt.max || !utf8.ValidString(got) {
			t.Errorf("truncate(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
		}
	}
}

func TestJoinCapped(t *testing.T) {
	if got := joinCapped([]string{"a", "b"}, "; ", 100); got != "a; b" {
		t.Fatalf("got %q", got)
	}
	var items []string
	for i := 0; i < 600; i++ {
		items = append(items, fmt.Sprintf("ConfigMap/cm-%03d: namespace \"other\" is not \"apps\"", i))
	}
	got := joinCapped(items, "; ", 1024)
	if len(got) > 1024 || !strings.HasPrefix(got, items[0]+"; ") {
		t.Fatalf("len %d: %q", len(got), got)
	}
	kept := strings.Count(got, "ConfigMap/")
	if want := fmt.Sprintf("; … and %d more", 600-kept); !strings.HasSuffix(got, want) {
		t.Fatalf("%q does not end with %q", got, want)
	}
	huge := []string{strings.Repeat("x", 5000), "y"}
	got = joinCapped(huge, "; ", 1024)
	if len(got) > 1024 || !strings.HasSuffix(got, "…; … and 1 more") {
		t.Fatalf("len %d: %q", len(got), got[len(got)-40:])
	}
}
