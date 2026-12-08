package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSweepReadingsRequiresRuntimeIdentityAndWindow(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if code := run([]string{"sweep-readings", "-h"}, &stderr); code != 0 || !strings.Contains(stderr.String(), "-relay-service") || !strings.Contains(stderr.String(), "-project") {
		t.Fatalf("sweep-readings help exit %d: %s", code, &stderr)
	}
	for _, args := range [][]string{
		{"sweep-readings"},
		{"sweep-readings", "-project", "project-example", "-relay-service", "relay-example", "-from", "2026-12-07T00:00:00Z", "-to", "2026-12-07T00:00:00Z", "-dir", t.TempDir()},
		{"sweep-readings", "-project", "project-example", "-from", "2026-12-07T00:00:00Z", "-to", "2026-12-07T01:00:00Z", "-dir", t.TempDir()},
	} {
		stderr.Reset()
		if code := run(args, &stderr); code != 2 {
			t.Fatalf("%v exit %d, want 2: %s", args, code, &stderr)
		}
	}
}
