package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	runCommit   = "1111111111111111111111111111111111111111"
	otherCommit = "2222222222222222222222222222222222222222"
)

// writeReceipt writes a current-build receipt as twobuild_consumption_test.go writes one, with
// the commit and tree status given (the fields this reader checks), below dir.
func writeReceipt(t *testing.T, dir, name, commitField, treeField string) {
	t.Helper()
	content := `{
  "schema": 1,
  "kind": "current-build",
  "run_id": "0193b6c4-0000-7000-8000-000000000001",
  "receipt_id": "0193b6c4-0000-7000-8000-000000000002",
  "component": "envoy-dispatch",
  "path": "/tmp/envoy-dispatch",
  "sha256": "` + strings.Repeat("a", 64) + `",
  "bytes": 1024,
  "builder": "cmdtest.BuildStamped",
  "builder_directory": "/checkout/packages/envoy",
  ` + commitField + `
  "tree_status_sha256": "` + strings.Repeat("e", 64) + `",
  ` + treeField + `
}
`
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "twobuild-current-build-"+name+".json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func reader(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestAReceiptOfTheRunsCommitIsBound(t *testing.T) {
	dir := t.TempDir()
	writeReceipt(t, filepath.Join(dir, "test.outputs"), "a", `"commit": "`+runCommit+`",`, `"tree_status_bytes": 0`)
	code, out, errs := reader(t, "--commit", runCommit, dir)
	if code != 0 || !strings.Contains(out, "1 receipt(s), each bound to "+runCommit) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and the receipt bound", code, out, errs)
	}
}

// The two refusals the commit binding rests on: a receipt of another commit, which is also what a
// result the cache served from a run at another commit holds, and a receipt that names none.
func TestAReceiptOfAnotherCommitIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeReceipt(t, dir, "a", `"commit": "`+otherCommit+`",`, `"tree_status_bytes": 0`)
	code, out, _ := reader(t, "--commit", runCommit, dir)
	if code != 1 || !strings.Contains(out, "it names commit "+otherCommit+", and the run tested "+runCommit) {
		t.Fatalf("exit %d, stdout %q; want 1 and the other commit named", code, out)
	}
}

func TestAReceiptThatNamesNoCommitIsRefused(t *testing.T) {
	for name, field := range map[string]string{
		"empty":  `"commit": "",`,
		"absent": ``,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeReceipt(t, dir, "a", field, `"tree_status_bytes": 0`)
			code, out, _ := reader(t, "--commit", runCommit, dir)
			if code != 1 || !strings.Contains(out, "it names no commit") {
				t.Fatalf("exit %d, stdout %q; want 1 and no commit named", code, out)
			}
		})
	}
}

func TestOneRefusedReceiptRefusesTheRun(t *testing.T) {
	dir := t.TempDir()
	writeReceipt(t, dir, "a", `"commit": "`+runCommit+`",`, `"tree_status_bytes": 0`)
	writeReceipt(t, filepath.Join(dir, "shard_2"), "b", `"commit": "`+otherCommit+`",`, `"tree_status_bytes": 0`)
	code, out, _ := reader(t, "--commit", runCommit, dir)
	if code != 1 || !strings.Contains(out, "refused 1 of 2 receipt(s)") {
		t.Fatalf("exit %d, stdout %q; want 1 and one of two refused", code, out)
	}
}

func TestAReceiptOfAChangedCheckoutIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeReceipt(t, dir, "a", `"commit": "`+runCommit+`",`, `"tree_status_bytes": 42`)
	code, out, _ := reader(t, "--commit", runCommit, dir)
	if code != 1 || !strings.Contains(out, "its checkout had changes (git status held 42 bytes)") {
		t.Fatalf("exit %d, stdout %q; want 1 and the changed checkout named", code, out)
	}
}

func TestNoReceiptIsNoPass(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "test.log"), []byte("PASS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := reader(t, "--commit", runCommit, dir)
	if code != 1 || !strings.Contains(out, "found no current-build receipt") {
		t.Fatalf("exit %d, stdout %q; want 1 and no receipt found", code, out)
	}
}

func TestAMalformedReceiptIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "twobuild-current-build-x.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := reader(t, "--commit", runCommit, dir)
	if code != 1 || !strings.Contains(out, "it is no JSON receipt") {
		t.Fatalf("exit %d, stdout %q; want 1 and the malformed receipt named", code, out)
	}
}

func TestACommitThatIsNoShaIsAUsageError(t *testing.T) {
	for _, commit := range []string{"", "HEAD", strings.Repeat("A", 40), runCommit[:12]} {
		if code, _, errs := reader(t, "--commit", commit, t.TempDir()); code != 2 || !strings.Contains(errs, "is no commit") {
			t.Errorf("--commit %q: exit %d, stderr %q; want 2", commit, code, errs)
		}
	}
	if code, _, _ := reader(t, "--commit", runCommit); code != 2 {
		t.Errorf("no directory: exit %d, want 2", code)
	}
}
