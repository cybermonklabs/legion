//go:build !linux

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeFollowRejectsUnsupportedPlatform(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"verdict", "--follow", "--failure-marker", filepath.Join(dir, "marker"), "--requested", filepath.Join(dir, "labels"), filepath.Join(dir, "events")}
	if status := execute(context.Background(), args, &stdout, &stderr); status != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "only on Linux") {
		t.Fatalf("unsupported follow: status %d, stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}
}
