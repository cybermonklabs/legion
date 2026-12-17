package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
)

// updateNativeGolden rewrites nativeGolden from the writer's output instead of comparing them.
var updateNativeGolden = flag.Bool("update-native-golden", false, "rewrite the merge bot's native failed-target fixture")

// nativeGolden is the file the writer writes for nativeFixture's failed example.com/mod/a, which
// the merge bot's cause reader reads in its own test (mergebot's
// TestMergeBotRedGroupReadsANativeLegsFile), so the two hold the same file.
const nativeGolden = "../../../../packages/envoy/internal/dispatch/mergebot/testdata/native-failed-targets.json"

// nativeFixture is a workspace whose Go module mod (example.com/mod) holds mod/a, whose test
// reads mod/a/testdata/golden.txt and which imports mod/lib, and mod/b; and a stand-in go that
// logs its directory and arguments and answers `go list ... <package>` from answers/<package>,
// where example.com/mod/broken answers an error.
type nativeFixture struct {
	root, events, out, gocmd, calls string
}

// goEvents is a go test -json report in which each package of failed failed a test and each
// other package of the module passed.
func goEvents(failed ...string) string {
	var b strings.Builder
	for _, pkg := range []string{"a", "b", "broken", "z"} {
		ip := "example.com/mod/" + pkg
		action := "pass"
		if slices.Contains(failed, pkg) {
			action = "fail"
		}
		b.WriteString(`{"Action":"start","Package":"` + ip + `"}` + "\n")
		b.WriteString(`{"Action":"run","Package":"` + ip + `","Test":"TestIt"}` + "\n")
		b.WriteString(`{"Action":"` + action + `","Package":"` + ip + `","Test":"TestIt","Elapsed":0.01}` + "\n")
		b.WriteString(`{"Action":"` + action + `","Package":"` + ip + `","Elapsed":0.02}` + "\n")
	}
	return b.String()
}

func newNativeFixture(t *testing.T, failed ...string) nativeFixture {
	t.Helper()
	dir := t.TempDir()
	f := nativeFixture{root: filepath.Join(dir, "workspace"), events: filepath.Join(dir, "events", "database-skips-1.jsonl"),
		out: filepath.Join(dir, "out", "failed-targets.json"), gocmd: filepath.Join(dir, "go"), calls: filepath.Join(dir, "calls")}
	for path, content := range map[string]string{
		"MODULE.bazel":              "module(name = \"fixture\")\n",
		"BUILD.bazel":               "",
		".github/workflows/ci.yaml": "name: CI\n",
		"mod/go.mod":                "module example.com/mod\n\ngo 1.25\n",
		"mod/a/BUILD.bazel":         "",
		"mod/a/a.go":                "",
		"mod/a/a_test.go":           "",
		"mod/a/testdata/golden.txt": "",
		"mod/lib/BUILD.bazel":       "",
		"mod/lib/lib.go":            "",
		"mod/b/BUILD.bazel":         "",
		"mod/b/b_test.go":           "",
	} {
		fixtureWrite(t, filepath.Join(f.root, path), []byte(content))
	}
	fixtureWrite(t, f.events, []byte(goEvents(failed...)))
	answers := filepath.Join(dir, "answers")
	fixtureWrite(t, filepath.Join(answers, "example.com_mod_a"), []byte(strings.Join([]string{
		`{"ImportPath":"fmt","Dir":"/usr/lib/go/src/fmt","Standard":true,"GoFiles":["print.go"]}`,
		`{"ImportPath":"example.com/dep","Dir":"/gomodcache/example.com/dep@v1.0.0","GoFiles":["dep.go"]}`,
		`{"ImportPath":"example.com/mod/lib","Dir":"` + f.root + `/mod/lib","GoFiles":["lib.go"]}`,
		`{"ImportPath":"example.com/mod/a","Dir":"` + f.root + `/mod/a","GoFiles":["a.go"],"TestGoFiles":["a_test.go"]}`,
		`{"ImportPath":"example.com/mod/a.test","Dir":"` + f.root + `/mod/a","GoFiles":["/gocache/9f/9fc2-d"]}`,
	}, "\n")+"\n"))
	fixtureWrite(t, filepath.Join(answers, "example.com_mod_broken"), []byte(`{"ImportPath":"example.com/mod/broken","Dir":"`+f.root+`/mod/broken","Error":{"Err":"no Go files in mod/broken"}}`+"\n"))
	fixtureWrite(t, f.gocmd, []byte("#!/bin/sh\nprintf '%s %s\\n' \"$(pwd)\" \"$*\" >> '"+f.calls+"'\n"+
		"for last in \"$@\"; do :; done\nanswer='"+answers+"'/$(printf '%s' \"$last\" | tr / _)\n[ -f \"$answer\" ] || exit 1\ncat \"$answer\"\n"))
	if err := os.Chmod(f.gocmd, 0755); err != nil {
		t.Fatal(err)
	}
	return f
}

// args is the writer's command line over the fixture, with extra after it.
func (f nativeFixture) args(extra ...string) []string {
	return append([]string{"failed-targets", "--go-events", f.events, "--go-module", "mod", "--out", f.out,
		"--workspace", f.root, "--go", f.gocmd, "--go-flag=-race"}, extra...)
}

func (f nativeFixture) run(t *testing.T, args []string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := execute(t.Context(), args, &stdout, &stderr)
	return status, stdout.String() + stderr.String()
}

func (f nativeFixture) requireRun(t *testing.T, args []string) cievidence.FailedTargetsFile {
	t.Helper()
	if status, output := f.run(t, args); status != 0 {
		t.Fatalf("exit %d: %s", status, output)
	}
	return writerFixture{out: f.out}.read(t)
}

func targetLabels(file cievidence.FailedTargetsFile) []string {
	var labels []string
	for _, target := range file.Targets {
		labels = append(labels, target.Label)
	}
	return labels
}

// A failed package is a target named by its import path, which reads what go builds of it and of
// each package of the repository it imports (the standard library, the module cache and the
// generated test main are no file of the repository), each such package's BUILD file, every file
// under its own directory, its testdata among them, and what CI executes. The file is never
// complete: the leg's packages share one Postgres and one NATS.
func TestNativeFailedTargetsNameWhatTheFailedPackageReads(t *testing.T) {
	f := newNativeFixture(t, "a")
	got := f.requireRun(t, f.args())
	target := requireFailure(t, got, "example.com/mod/a", "FAILED")
	want := []string{".github/workflows/ci.yaml", "mod/a", "mod/a/BUILD.bazel", "mod/a/a.go", "mod/a/a_test.go", "mod/a/testdata/golden.txt", "mod/lib/BUILD.bazel", "mod/lib/lib.go"}
	if !slices.Equal(target.Inputs, want) {
		t.Fatalf("inputs %q, want %q", target.Inputs, want)
	}
	if got.Complete || !strings.Contains(got.Reason, "one Postgres and one NATS") || !slices.Contains(got.Packages, "mod/a") {
		t.Fatalf("written %+v, want an incomplete file naming the shared Postgres and NATS, with mod/a a package", got)
	}
	calls, err := os.ReadFile(f.calls)
	if wantCall := filepath.Join(f.root, "mod") + " list -deps -test -json -race example.com/mod/a\n"; err != nil || string(calls) != wantCall {
		t.Fatalf("go was run as %q (%v), want %q", calls, err, wantCall)
	}
	written, err := os.ReadFile(f.out)
	if err != nil {
		t.Fatal(err)
	}
	if *updateNativeGolden {
		fixtureWrite(t, nativeGolden, written)
	}
	golden, err := os.ReadFile(nativeGolden)
	if err != nil || !bytes.Equal(written, golden) {
		t.Fatalf("the writer wrote\n%s\nand %s holds\n%s (%v): run go test -run %s -update-native-golden", written, nativeGolden, golden, err, t.Name())
	}
}

// A package whose list does not read whole is left out, as a Bazel leg's target is, and the file
// names it; every other failed package keeps its target.
func TestNativeFailedTargetsLeaveOutAPackageThatDoesNotReadWhole(t *testing.T) {
	f := newNativeFixture(t, "a", "broken", "b")
	got := f.requireRun(t, f.args())
	if got.Complete || !slices.Equal(targetLabels(got), []string{"example.com/mod/a"}) ||
		!strings.Contains(got.Reason, "example.com/mod/broken") || !strings.Contains(got.Reason, "example.com/mod/b:") {
		t.Fatalf("written %+v, want example.com/mod/a alone, naming the two packages left out", got)
	}
}

// A package that failed and then passed is FLAKY, and one whose last result failed is FAILED.
func TestNativeFailedTargetsReadAFlakyPackage(t *testing.T) {
	f := newNativeFixture(t, "a")
	fixtureWrite(t, f.events, []byte(goEvents("a")+`{"Action":"start","Package":"example.com/mod/a"}`+"\n"+`{"Action":"pass","Package":"example.com/mod/a","Elapsed":0.02}`+"\n"))
	got := f.requireRun(t, f.args())
	requireFailure(t, got, "example.com/mod/a", "FLAKY")
}

// A report the step cut short, one that names no failed package, and one that is no go test
// report say so.
func TestNativeFailedTargetsNeedEveryPackageToFinish(t *testing.T) {
	for _, tc := range []struct {
		name, events, reason string
		labels               []string
	}{
		{"a package that never ended", goEvents("a") + `{"Action":"start","Package":"example.com/mod/long"}` + "\n", "example.com/mod/long", []string{"example.com/mod/a"}},
		{"no failed package", goEvents(), "no failed package", nil},
		{"a line that is no event", goEvents("a") + "panic: lost\n", "line", []string{"example.com/mod/a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeFixture(t)
			fixtureWrite(t, f.events, []byte(tc.events))
			got := f.requireRun(t, f.args())
			if got.Complete || !strings.Contains(got.Reason, tc.reason) || !slices.Equal(targetLabels(got), tc.labels) {
				t.Fatalf("written %+v, want targets %q, a reason naming %q", got, tc.labels, tc.reason)
			}
		})
	}
}

// The native mode reads a leg's go test events in place of a Bazel leg's evidence, so the two
// modes' inputs are refused together, and the native mode needs its module and its output.
func TestNativeModeRefusesAnIncompleteCommandLine(t *testing.T) {
	f := newNativeFixture(t, "a")
	for name, args := range map[string][]string{
		"beside --leg":   f.args("--leg", t.TempDir()),
		"beside --part":  f.args("--part", f.events),
		"no module":      slices.Delete(f.args(), 3, 5),
		"no output file": slices.Delete(f.args(), 5, 7),
	} {
		t.Run(name, func(t *testing.T) {
			if status, output := f.run(t, args); status != 2 {
				t.Fatalf("exit %d, want 2: %s", status, output)
			}
		})
	}
}
