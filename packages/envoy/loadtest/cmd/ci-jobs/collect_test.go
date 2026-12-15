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
	for _, command := range []string{"population", "census", "collect", "upload", "next-at"} {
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

func TestUploadCommandRunsWithoutAGitHubGrant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ci-collection-state-1.json"), []byte(`{"version":1,"installation":"1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	exit := collectionCommand([]string{"upload", "-dir", dir, "-installation", "1", "-issue", "ISSUE-1"}, &stdout, &stderr)
	if exit != 0 || stdout.String() != "upload complete\n" || stderr.Len() != 0 {
		t.Fatalf("upload without a GitHub grant: exit=%d stderr=%s", exit, &stderr)
	}
}

func TestCollectRejectsTheRemovedUploadAndFlushFlags(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"-upload-issue", "-flush"} {
		var stdout, stderr bytes.Buffer
		if exit := collectionCommand([]string{"collect", flag}, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), "flag provided but not defined") {
			t.Fatalf("collect retained %s: exit=%d stderr=%s", flag, exit, &stderr)
		}
	}
}

func TestCollectRefusesAnActionsStateOutsideTheFormatBeforeTheGitHubGrant(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	exit := collectionCommand([]string{"collect", "-dir", t.TempDir(), "-installation", "1", "-window-end", "2026-12-08T00:00:00Z", "-actions-state", t.TempDir()}, &stdout, &stderr)
	if exit != 2 || !strings.Contains(stderr.String(), "-actions-state:") || !strings.Contains(stderr.String(), "owner") {
		t.Fatalf("collect with a directory that names no owner: exit=%d stderr=%s", exit, &stderr)
	}
}

func TestCollectRefusesActionsRecordsItCannotReadBeforeTheGitHubGrant(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	for name, content := range map[string]string{"owner": "owner-a\n", "listed.tsv": "", "runs.tsv": ""} {
		if err := os.WriteFile(filepath.Join(state, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(state, "jobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "records")
	for _, row := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"records without the Actions-history directory", []string{"-actions-records", t.TempDir()}, "-actions-records needs -actions-state"},
		{"a records directory that is not there", []string{"-actions-state", state, "-actions-records", missing}, "-actions-records: stat " + missing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			exit := collectionCommand(append([]string{"collect", "-dir", t.TempDir(), "-installation", "1", "-window-end", "2026-12-08T00:00:00Z"}, row.flags...), &stdout, &stderr)
			if exit != 2 || !strings.Contains(stderr.String(), row.want) {
				t.Fatalf("exit=%d stderr=%s, want exit 2 naming %q", exit, &stderr, row.want)
			}
		})
	}
}
