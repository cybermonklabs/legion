package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectionCommandsExposeHelpAndRejectMissingInputs(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"population", "census", "collect", "next-at"} {
		t.Run(command+" help", func(t *testing.T) {
			var stderr bytes.Buffer
			if exit := run([]string{command, "-h"}, &stderr); exit != 0 || !strings.Contains(stderr.String(), "-dir") && command != "next-at" || command == "next-at" && !strings.Contains(stderr.String(), "-state") {
				t.Fatalf("exit %d help %s", exit, &stderr)
			}
		})
		t.Run(command+" requires inputs", func(t *testing.T) {
			var stderr bytes.Buffer
			if exit := run([]string{command}, &stderr); exit != 2 {
				t.Fatalf("exit %d: %s", exit, &stderr)
			}
		})
	}
}
func TestNextAtPrintsTheSavedTimestamp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"next_at":"2026-12-08T01:00:00Z"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if exit := collectionCommand([]string{"next-at", "-state", path}, &stdout, &stderr); exit != 0 {
		t.Fatalf("exit %d: %s", exit, &stderr)
	}
	if stdout.String() != "2026-12-08T01:00:00Z\n" {
		t.Fatalf("next-at output %q", stdout.String())
	}
}
