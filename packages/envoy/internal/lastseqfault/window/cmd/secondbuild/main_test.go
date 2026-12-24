package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lastseqfault/window"
)

// planted writes a checkout whose Envoy go.mod requires stock 2.15.4, outside the two-build window,
// its runfiles holding each of its files, and the build directory of that closed window's
// plan; it answers the checkout's root, the runfiles' directory and the build directory.
func planted(t *testing.T) (root, runfiles, build string) {
	t.Helper()
	root, runfiles, build = t.TempDir(), t.TempDir(), t.TempDir()
	files := map[string]string{
		"go.work":                      "go 1.27.3\n\nuse ./packages/envoy\n",
		"packages/envoy/go.mod":        "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n",
		window.CutRecords + "/9e6ca93": "member: no\nbase: no\n",
		"packages/envoy/internal/lastseqfault/cuts/cuts.go":            "package cuts\n",
		"packages/envoy/internal/lastseqfault/window/window.go":        "package window\n",
		"packages/envoy/internal/lastseqfault/window/cmd/plan/main.go": "package main\n",
	}
	for _, path := range []string{
		"packages/envoy/internal/lastseqfault/asks/asks.go",
		"packages/envoy/natsversion/hubbuild.go",
		"packages/envoy/natsversion/natsversion.go",
		window.Declaration,
		"packages/envoy/scripts/forced-order.sh",
		"packages/envoy/scripts/hooked_binaries.bzl",
		"packages/envoy/scripts/hooked-binaries.sh",
		"packages/envoy/scripts/lastseqfault-without-fix.sh",
	} {
		files[path] = path + "\n"
	}
	for path, text := range files {
		for _, dir := range []string{root, runfiles} {
			full := filepath.Join(dir, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	head, err := window.ReadHead(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := head.Plan(window.CurrentRecords())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "plan"), []byte(plan.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, runfiles, build
}

// inputs prints the window of a head whose runfiles hold every input of build (2) and whose build
// directory is its plan's, and fails a head whose runfiles lack one or whose build directory holds
// another plan; report fails a report the check finds wanting, and both exit 2 on a usage error.
func TestSecondBuildChecksTheInputsTheBuildAndTheReport(t *testing.T) {
	root, runfiles, build := planted(t)
	listing := filepath.Join(t.TempDir(), "listing")
	if err := os.WriteFile(listing, []byte("go.work\npackages/envoy/go.mod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	inputs := []string{"inputs", "-root", root, "-runfiles", runfiles, "-build", build, "-listing", listing}

	if code, out, errs := call(inputs...); code != 0 || out != "closed\n" {
		t.Errorf("inputs of a closed window answered %d, %q, %q; want 0 and closed", code, out, errs)
	}

	if err := os.Remove(filepath.Join(runfiles, "packages/envoy/scripts/forced-order.sh")); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := call(inputs...); code != 1 || !strings.Contains(errs, "packages/envoy/scripts/forced-order.sh") {
		t.Errorf("inputs with the wrapper missing from the runfiles answered %d, %q; want 1 naming it", code, errs)
	}

	root, runfiles, build = planted(t)
	inputs = []string{"inputs", "-root", root, "-runfiles", runfiles, "-build", build, "-listing", listing}
	if err := os.WriteFile(filepath.Join(build, "plan"), []byte("window: open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := call(inputs...); code != 1 || !strings.Contains(errs, "another plan") {
		t.Errorf("inputs with another plan in the build directory answered %d, %q; want 1", code, errs)
	}

	digest := strings.Repeat("a", 64)
	if err := os.WriteFile(filepath.Join(build, "source-digest"), []byte(digest+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(t.TempDir(), "report.jsonl")
	line := `{"fault":"transient","variant":"envoy","build":"without-fix","source_digest":"` + digest + `","harm":false,"expected":"no harm"}` + "\n"
	if err := os.WriteFile(report, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	check := []string{"report", "-build", build, "-tests", "TestLastSeqFaultTheCase/transient/envoy", "-report", report}
	if code, _, errs := call(check...); code != 0 {
		t.Errorf("report of a trial on build (2) answered %d, %q; want 0", code, errs)
	}
	if err := os.WriteFile(report, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := call(check...); code != 1 || !strings.Contains(errs, "no trial ran") {
		t.Errorf("report of an empty report answered %d, %q; want 1", code, errs)
	}

	for _, args := range [][]string{nil, {"other"}, {"inputs", "-build", build}, {"report", "-tests", "x"}} {
		if code, _, _ := call(args...); code != 2 {
			t.Errorf("%q answered %d, want the usage error 2", args, code)
		}
	}
}
