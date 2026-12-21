package controller

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Caps on text from a render (its output, diagnostics, the kubelet) before it
// reaches the CtRelease status or an Event: an oversized status would fail
// the status update after the Job is gone and render again forever.
const (
	// maxMessageBytes caps a condition or event message.
	maxMessageBytes = 1024
	// maxDiagnosticMessageBytes caps the message of one status diagnostic.
	maxDiagnosticMessageBytes = 512
	// maxFieldBytes caps a short field: the file and code of a status
	// diagnostic, the ct version.
	maxFieldBytes = 256
)

const ellipsis = "…"

// truncate shortens s to at most max bytes, cutting at a rune boundary and
// ending with "…" when it cut.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len(ellipsis)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + ellipsis
}

// joinCapped joins items with sep into at most max bytes: as many whole
// items as fit, then "… and N more" for the rest. A first item that does not
// fit on its own is truncated.
func joinCapped(items []string, sep string, max int) string {
	if s := strings.Join(items, sep); len(s) <= max {
		return s
	}
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			it = sep + it
		}
		more := fmt.Sprintf("%s… and %d more", sep, len(items)-i-1)
		if b.Len()+len(it)+len(more) > max {
			if i == 0 {
				// The first item is shown in part.
				return truncate(items[0], max-len(more)) + more
			}
			return b.String() + fmt.Sprintf("%s… and %d more", sep, len(items)-i)
		}
		b.WriteString(it)
	}
	return b.String() // not reached: the whole join did not fit
}
