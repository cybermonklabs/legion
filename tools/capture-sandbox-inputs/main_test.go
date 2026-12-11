package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func testRecorder(t *testing.T) *recorder {
	t.Helper()
	out := t.TempDir()
	for _, name := range []string{"host", "requests"} {
		if err := os.Mkdir(filepath.Join(out, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &recorder{root: out, out: out, architecture: "amd64", stdout: io.Discard, stderr: io.Discard}
}

func TestNativeManifestSelection(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	other := "sha256:" + strings.Repeat("b", 64)
	native := fmt.Sprintf(`{"digest":%q,"platform":{"os":"linux","architecture":"amd64"}}`, digest)
	for _, tc := range []struct {
		name, arch, index, want string
	}{
		{"amd64-ignores-attestations-and-other-platforms", "amd64", fmt.Sprintf(`{"manifests":[%s,{"digest":%q,"platform":{"os":"linux","architecture":"arm64"}},{"digest":"attestation","platform":{"os":"unknown","architecture":"unknown"},"annotations":{"vnd.docker.reference.type":"attestation-manifest"}},{"digest":"windows","platform":{"os":"windows","architecture":"amd64"}}]}`, native, other), digest},
		{"arm64", "arm64", fmt.Sprintf(`{"manifests":[%s,{"digest":%q,"platform":{"os":"linux","architecture":"arm64","variant":"v8"}}]}`, native, other), other},
		{"zero", "arm64", `{"manifests":[` + native + `]}`, ""},
		{"duplicate", "amd64", `{"manifests":[` + native + `,` + native + `]}`, ""},
		{"short-digest", "amd64", strings.ReplaceAll(`{"manifests":[`+native+`]}`, digest, "sha256:a"), ""},
		{"uppercase-digest", "amd64", strings.ReplaceAll(`{"manifests":[`+native+`]}`, digest, "sha256:"+strings.Repeat("A", 64)), ""},
		{"missing-digest", "amd64", `{"manifests":[{"platform":{"os":"linux","architecture":"amd64"}}]}`, ""},
		{"non-string-digest", "amd64", `{"manifests":[{"digest":42,"platform":{"os":"linux","architecture":"amd64"}}]}`, ""},
		{"malformed-json", "amd64", `{"manifests":[`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRecorder(t)
			r.architecture = tc.arch
			writeTestFile(t, filepath.Join(r.out, "requests", "case-index.stdout"), tc.index)
			got, err := r.platform(testContext(t), "case")
			if tc.want == "" {
				if err == nil || readTestFile(t, filepath.Join(r.out, "requests", "case-platform.status")) == "0\n" {
					t.Fatalf("accepted invalid native selection: %q, %v", got, err)
				}
				if readTestFile(t, filepath.Join(r.out, "requests", "case-platform.stderr")) == "" {
					t.Fatal("selection failure retained no diagnostic")
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("platform = %q, %v; want %s; stderr: %s", got, err, tc.want, readTestFile(t, filepath.Join(r.out, "requests", "case-platform.stderr")))
			}
		})
	}
}

func TestCapturePreservesProcessArtifacts(t *testing.T) {
	r := testRecorder(t)
	var stdout, stderr bytes.Buffer
	r.stdout, r.stderr = &stdout, &stderr
	const script = `printf '%s\000tail\n' "$1"; printf 'diagnostic\n' >&2; exit 23`
	status, err := r.capture(testContext(t), "requests", "process", "sh", "-c", script, "sh", "it's real")
	if err != nil || status != 23 {
		t.Fatalf("capture = %d, %v", status, err)
	}
	prefix := filepath.Join(r.out, "requests", "process")
	wantCommand := "# command: 'sh' '-c' 'printf '\\''%s\\000tail\\n'\\'' \"$1\"; printf '\\''diagnostic\\n'\\'' >&2; exit 23' 'sh' 'it'\\''s real'\n"
	for suffix, want := range map[string]string{
		".command": wantCommand,
		".stdout":  "it's real\x00tail\n",
		".stderr":  "diagnostic\n",
		".status":  "23\n",
		".txt":     wantCommand + "it's real\x00tail\n",
	} {
		if got := readTestFile(t, prefix+suffix); got != want {
			t.Errorf("%s = %q, want %q", suffix, got, want)
		}
	}
	if stdout.String() != "it's real\x00tail\n" || stderr.String() != "diagnostic\n" {
		t.Fatalf("forwarded streams = %q, %q", stdout.String(), stderr.String())
	}
	status, err = r.capture(testContext(t), "requests", "signal", "sh", "-c", "kill -TERM $$")
	if err != nil || status != 143 || readTestFile(t, filepath.Join(r.out, "requests", "signal.status")) != "143\n" {
		t.Fatalf("signal capture = %d, %v", status, err)
	}
}

func TestHostObservationsContinueAfterMissingTool(t *testing.T) {
	r := testRecorder(t)
	input := filepath.Join(r.root, "observation")
	writeTestFile(t, input, "observed bytes\n")
	err := r.observe(testContext(t), []observation{
		{"missing", []string{filepath.Join(r.root, "absent-program")}},
		{"present", []string{"cat", input}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, filepath.Join(r.out, "host", "statuses")); got != "missing 127\npresent 0\n" {
		t.Fatalf("host statuses = %q", got)
	}
	if got := readTestFile(t, filepath.Join(r.out, "host", "present.stdout")); got != "observed bytes\n" {
		t.Fatalf("later observation = %q", got)
	}
	if readTestFile(t, filepath.Join(r.out, "host", "missing.stderr")) == "" {
		t.Fatal("absent program retained no launch error")
	}
}

func TestCaptureRefusesNonemptyOutput(t *testing.T) {
	out := t.TempDir()
	marker := filepath.Join(out, ".previous-capture")
	writeTestFile(t, marker, "do not replace\n")
	var stderr bytes.Buffer
	status := execute(testContext(t), []string{t.TempDir(), "amd64", out}, io.Discard, &stderr)
	if status != 2 || !strings.Contains(stderr.String(), "not empty") {
		t.Fatalf("execute = %d, %q", status, stderr.String())
	}
	entries, err := os.ReadDir(out)
	if err != nil || len(entries) != 1 || readTestFile(t, marker) != "do not replace\n" {
		t.Fatalf("refusal changed the old capture: %v, %v", entries, err)
	}
}

// The graph tests run the real metadata parser and real checksum processes.
// Each process requires its predecessors' completed receipts; these are not APT
// locks or simulated Docker captures and claim nothing about image resolution.
func testWalker(t *testing.T) (*requestWalker, *[]string) {
	t.Helper()
	r := testRecorder(t)
	library, err := filepath.Abs("../../scripts/apt-lock-lib.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(r.root, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(library, filepath.Join(r.root, "scripts", "apt-lock-lib.sh")); err != nil {
		t.Fatal(err)
	}
	var order []string
	w := &requestWalker{root: r.root, out: r.out, architecture: "amd64", stderr: io.Discard}
	w.generate = func(ctx context.Context, req request) error {
		order = append(order, req.stem)
		args := []string{"sh", "-c", `out=$1; stem=$2; shift 2; for earlier do test -s "$out/$earlier.receipt" || exit 31; done; sha256sum "$out/requests/$stem.metadata" > "$out/$stem.receipt"`, "sh", r.out, req.stem}
		args = append(args, req.after...)
		status, err := r.capture(ctx, "requests", req.stem+"-checksum", args...)
		if err != nil {
			return err
		}
		if status != 0 {
			return fmt.Errorf("checksum process exited %d", status)
		}
		return nil
	}
	return w, &order
}

func addRequest(t *testing.T, w *requestWalker, stem, architectures, after string) string {
	t.Helper()
	path := filepath.Join(w.root, "packages", "envoy", "docker", "apt", stem+".request")
	text := "base: debian@sha256:" + strings.Repeat("a", 64) + "\nsuite: bookworm\nsnapshot: 20261101T000000Z\narchitectures: " + architectures + "\npackages: ca-certificates\n"
	if after != "" {
		text += "after: " + after + "\n"
	}
	writeTestFile(t, path, "# parser must omit this comment\n\n"+text)
	return path
}

func TestRequestsRunPrerequisitesRecursively(t *testing.T) {
	w, order := testWalker(t)
	leaf := addRequest(t, w, "a-leaf", "amd64 arm64", "z-middle z-root")
	middle := addRequest(t, w, "z-middle", "amd64", "z-root")
	root := addRequest(t, w, "z-root", "amd64", "")
	if err := w.all(testContext(t), []string{leaf, middle, root}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(*order, []string{"z-root", "z-middle", "a-leaf"}) {
		t.Fatalf("generation order = %v", *order)
	}
	metadata := readTestFile(t, filepath.Join(w.out, "requests", "a-leaf.metadata"))
	original := readTestFile(t, leaf)
	if metadata != strings.TrimPrefix(original, "# parser must omit this comment\n\n") {
		t.Fatalf("metadata bytes = %q", metadata)
	}
	if readTestFile(t, filepath.Join(w.out, "a-leaf.receipt")) == "" {
		t.Fatal("dependent checksum process did not complete")
	}
}

func TestRequestsRefuseCycles(t *testing.T) {
	w, order := testWalker(t)
	a := addRequest(t, w, "a", "amd64", "b")
	addRequest(t, w, "b", "amd64", "c")
	addRequest(t, w, "c", "amd64", "a")
	err := w.all(testContext(t), []string{a})
	if err == nil || !strings.Contains(err.Error(), "cyclic after relationship") || len(*order) != 0 {
		t.Fatalf("cyclic graph = %v, generation order %v", err, *order)
	}
}

func TestRequestsContinueAfterIndependentFailure(t *testing.T) {
	w, order := testWalker(t)
	dependent := addRequest(t, w, "dependent", "amd64", "broken")
	broken := addRequest(t, w, "broken", "amd64", "")
	independent := addRequest(t, w, "independent", "amd64", "")
	generate := w.generate
	w.generate = func(ctx context.Context, req request) error {
		if req.stem == "broken" {
			// A real prerequisite-check process fails, rather than an injected
			// callback error or a fabricated Docker/lock response.
			req.after = []string{"missing-receipt"}
		}
		return generate(ctx, req)
	}
	err := w.all(testContext(t), []string{dependent, broken, independent})
	if err == nil || !strings.Contains(err.Error(), "exited 31") || !slices.Equal(*order, []string{"broken", "independent"}) {
		t.Fatalf("failure traversal = %v, generation order %v", err, *order)
	}
	if readTestFile(t, filepath.Join(w.out, "requests", "broken-checksum.status")) != "31\n" {
		t.Fatal("failed prerequisite lost its actual process status")
	}
	if readTestFile(t, filepath.Join(w.out, "independent.receipt")) == "" {
		t.Fatal("independent request did not finish")
	}
}

func TestRequestsSkipOtherArchitecture(t *testing.T) {
	w, order := testWalker(t)
	path := addRequest(t, w, "foreign", "arm64", "absent")
	if err := w.all(testContext(t), []string{path}); err != nil || len(*order) != 0 {
		t.Fatalf("foreign request = %v, generation order %v", err, *order)
	}
	if got := readTestFile(t, filepath.Join(w.out, "requests", "foreign.metadata")); !strings.Contains(got, "architectures: arm64\n") {
		t.Fatalf("skipped request lost its metadata: %q", got)
	}
}

func TestCaptureCancellationStopsStartedProcess(t *testing.T) {
	r := testRecorder(t)
	fifo := filepath.Join(r.root, "ready")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	// RDWR lets the test own the descriptor before the child starts, without a
	// blocking open or a timing-based guess at when cancellation may happen.
	ready, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	type result struct {
		status int
		err    error
	}
	finished := make(chan result, 1)
	go func() {
		status, err := r.capture(ctx, "requests", "cancel", "sh", "-c", `printf ready > "$1"; exec sleep 600`, "sh", fifo)
		finished <- result{status, err}
	}()
	announced := make(chan error, 1)
	go func() {
		var data [5]byte
		_, err := io.ReadFull(ready, data[:])
		announced <- err
	}()
	select {
	case err := <-announced:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("child did not announce its start")
	}
	cancel()
	select {
	case got := <-finished:
		if got.err != nil || got.status != 137 || readTestFile(t, filepath.Join(r.out, "requests", "cancel.status")) != "137\n" {
			t.Fatalf("canceled process = %d, %v", got.status, got.err)
		}
	case <-testContext(t).Done():
		t.Fatal("capture did not reap its canceled process")
	}
}
