package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// golangciCaptureRoot is the directory the fixtures of testdata/golist were captured under: each
// shape's module stood at <golangciCaptureRoot>/<shape>, and a capture names that directory in
// its Dir and in its errors. testdata/golist/README.md gives the command and the environment of
// each capture, and each shape's README its working directory and what go list printed.
const golangciCaptureRoot = "/legion/scratch/tmp/golist-capture.B6YAQl"

// golangciOff is a call over patterns of module outside any workspace, as the captures were made.
func golangciOff(module string, patterns ...string) golangciCall {
	return golangciCall{Module: module, Patterns: patterns, GoWork: "off"}
}

// golangciShapes copies the module of each shape of testdata/golist to <root>/<shape>, where its
// capture had it, and returns root. The source of the syntax error is stored as p.go.planted, so
// no tool that reads Go meets it there, and is p.go in the copy, as it was when it was captured.
func golangciShapes(t *testing.T, shapes ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, shape := range shapes {
		dir := filepath.Join(root, shape)
		if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "golist", shape))); err != nil {
			t.Fatal(err)
		}
		// A shape that stores no p.go.planted has nothing to rename; any other error fails the test.
		planted := filepath.Join(dir, "p.go.planted")
		if err := os.Rename(planted, filepath.Join(dir, "p.go")); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return root
}

// golangciCaptured is golangciInventoryOf testdata/golist/<capture>, read as go list's answer to
// call in the directory the capture was made under, for the changed files.
func golangciCaptured(t *testing.T, capture string, call golangciCall, files ...string) ([]golangciCall, []string, error) {
	t.Helper()
	list, err := os.ReadFile(filepath.Join("testdata", "golist", filepath.FromSlash(capture)))
	if err != nil {
		t.Fatal(err)
	}
	return golangciInventoryOf(golangciCaptureRoot, files, []golangciCall{call}, [][]byte{list})
}

// golangciBoth is the inventory of one call for the changed files, taken from the capture
// testdata/golist/<capture> and from go list itself over the copy of the capture's module under
// root. The two must agree: where they do not, the capture no longer says what go list prints,
// and the test fails naming both.
func golangciBoth(t *testing.T, root, capture string, call golangciCall, files ...string) ([]golangciCall, []string, error) {
	t.Helper()
	calls, unread, err := golangciCaptured(t, capture, call, files...)
	listedCalls, listedUnread, listedErr := golangciInventory(context.Background(), root, files, []golangciCall{call})
	if !reflect.DeepEqual(calls, listedCalls) || !reflect.DeepEqual(unread, listedUnread) || fmt.Sprint(err) != fmt.Sprint(listedErr) {
		t.Fatalf("the capture %s gives calls %+v, unread %v and error %v\ngo list gives calls %+v, unread %v and error %v",
			capture, calls, unread, err, listedCalls, listedUnread, listedErr)
	}
	return calls, unread, err
}

// golangciRequireInventory fails the test unless an inventory kept the calls want and named the
// files unread, with no error.
func golangciRequireInventory(t *testing.T, calls []golangciCall, unread []string, err error, want []golangciCall, wantUnread ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("inventory: %v", err)
	}
	if !reflect.DeepEqual(calls, want) || !reflect.DeepEqual(unread, wantUnread) {
		t.Fatalf("inventory = calls %+v and unread %v, want calls %+v and unread %v", calls, unread, want, wantUnread)
	}
}

// golangciRequireUnreadable fails the test unless err is a side that could not be read, whose
// reason names each of parts.
func golangciRequireUnreadable(t *testing.T, err error, parts ...string) {
	t.Helper()
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
	for _, part := range parts {
		if !strings.Contains(unreadable.Reason, part) {
			t.Errorf("reason %q does not name %q", unreadable.Reason, part)
		}
	}
}

// golangciHeadCalls plans a change whose every file is modified, as golangciChanged's is, and
// returns its head side and that side's calls.
func golangciHeadCalls(t *testing.T, env run.Env, changes []gitx.Change) (run.Side, []golangciCall) {
	t.Helper()
	side := run.Side{Name: "head", Root: env.HeadRoot}
	for _, c := range changes {
		side.Files = append(side.Files, c.Path)
	}
	plan, err := NewGolangci().Plan(context.Background(), env, side.Files, side.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := golangciCalls(context.Background(), env, side, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	return side, calls
}

// TestGolangciUnreadNamesAChangedFileTheDefaultTagsLeaveOut: golangci-lint loads packages with
// the default build tags, so a changed file whose constraint needs a tag is never linted. Its
// package holds a file those tags build, so the package's call stays.
func TestGolangciUnreadNamesAChangedFileTheDefaultTagsLeaveOut(t *testing.T) {
	env, repo, tagged := golangciTaggedFixture(t)
	side := run.Side{Name: "head", Root: repo, Files: []string{tagged}}
	plan, err := NewGolangci().Plan(context.Background(), env, nil, side.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := golangciCalls(context.Background(), env, side, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	loadable, unread, err := golangciInventory(context.Background(), repo, side.Files, calls)
	golangciRequireInventory(t, loadable, unread, err, []golangciCall{golangciOff("app", "./p")}, tagged)
}

// TestGolangciIgnoredReadsGoList: the inventory names each changed file go list reports as
// ignored, whether a build tag or the file's own name leaves it out, and no other file of the
// package or of one beside it.
func TestGolangciIgnoredReadsGoList(t *testing.T) {
	files := map[string]string{
		"app/go.mod":          golangciGoMod("example.com/app"),
		"app/p/p.go":          "package p\n",
		"app/p/p_e2e_test.go": "//go:build e2e\n\npackage p\n",
		"app/p/p_windows.go":  "package p\n",
		"app/q/q.go":          "package q\n",
	}
	root := t.TempDir()
	testgit.Write(t, root, files)
	calls := []golangciCall{golangciOff("app", "./p", "./q")}
	loadable, unread, err := golangciInventory(context.Background(), root, slices.Sorted(maps.Keys(files)), calls)
	golangciRequireInventory(t, loadable, unread, err, calls, "app/p/p_e2e_test.go", "app/p/p_windows.go")
}

// TestGolangciInventoryDropsATagOnlyPackageAndNamesItsFiles: golangci-lint exits 7 on a package
// whose every Go file a build constraint leaves out, so the inventory gives golangci-lint no such
// package and names the package's changed files as not read. A package beside it stays.
func TestGolangciInventoryDropsATagOnlyPackageAndNamesItsFiles(t *testing.T) {
	// tagonly.json: go list of "." in a module whose one Go file needs the smoke tag.
	calls, unread, err := golangciBoth(t, golangciShapes(t, "tagonly"), "tagonly/tagonly.json", golangciOff("tagonly", "."), "tagonly/p_test.go")
	golangciRequireInventory(t, calls, unread, err, nil, "tagonly/p_test.go")

	// Such a package beside a program the default tags build, in one module, as a change to both
	// selects them.
	env, changes := golangciTagOnlyChange(t, false)
	side, calls := golangciHeadCalls(t, env, changes)
	if want := []golangciCall{golangciOff("app", "./cmd/tidy", "./tagged")}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %+v, want %+v", calls, want)
	}
	calls, unread, err = golangciInventory(context.Background(), side.Root, side.Files, calls)
	golangciRequireInventory(t, calls, unread, err, []golangciCall{golangciOff("app", "./cmd/tidy")}, golangciTagOnly)
}

// TestGolangciInventoryKeepsAnUntaggedTestOnlyPackage: a package whose one file is a test the
// default tags build holds no GoFiles and is no package left out: golangci-lint reads its test.
func TestGolangciInventoryKeepsAnUntaggedTestOnlyPackage(t *testing.T) {
	// testonly.json: go list of "." in a module whose one Go file is an untagged test of its own
	// package. It lists the file in TestGoFiles, and no Error.
	call := golangciOff("testonly", ".")
	calls, unread, err := golangciBoth(t, golangciShapes(t, "testonly"), "testonly/testonly.json", call, "testonly/p_test.go")
	golangciRequireInventory(t, calls, unread, err, []golangciCall{call})
}

// TestGolangciInventoryKeepsAnExternalTestOnlyPackage: so is a package whose one file is a test
// in the package's _test package.
func TestGolangciInventoryKeepsAnExternalTestOnlyPackage(t *testing.T) {
	// externalonly.json: go list of "." in a module whose one Go file is an untagged test in
	// package externalonly_test. It lists the file in XTestGoFiles, and no Error.
	call := golangciOff("externalonly", ".")
	calls, unread, err := golangciBoth(t, golangciShapes(t, "externalonly"), "externalonly/externalonly.json", call, "externalonly/p_test.go")
	golangciRequireInventory(t, calls, unread, err, []golangciCall{call})
}

// TestGolangciInventoryProbesAChangedTagOnlyDirectoryUnderAWildcard: the whole-module pattern
// lists no package whose every Go file a build constraint leaves out, so the inventory asks go
// list for the directory of each changed Go file too, and names the files left out there. The
// probe is no pattern of the call: golangci-lint is given the whole-module pattern alone.
func TestGolangciInventoryProbesAChangedTagOnlyDirectoryUnderAWildcard(t *testing.T) {
	// tagonly-wildcard.json: go list of "./... ." in the tag-only module. The whole-module
	// pattern matched no package, as its stderr warns, and "." gave the package and its file.
	calls, unread, err := golangciBoth(t, golangciShapes(t, "tagonly"), "tagonly/tagonly-wildcard.json", golangciOff("tagonly", "./..."), "tagonly/go.mod", "tagonly/p_test.go")
	golangciRequireInventory(t, calls, unread, err, nil, "tagonly/p_test.go")

	// A module that also holds a program the default tags build keeps its whole-module pattern.
	env, changes := golangciTagOnlyChange(t, true)
	side, calls := golangciHeadCalls(t, env, changes)
	whole := []golangciCall{golangciOff("app", "./...")}
	if !reflect.DeepEqual(calls, whole) {
		t.Fatalf("calls = %+v, want %+v", calls, whole)
	}
	calls, unread, err = golangciInventory(context.Background(), side.Root, side.Files, calls)
	golangciRequireInventory(t, calls, unread, err, whole, golangciTagOnly)
}

// TestGolangciInventoryPutsANestedModulesDirectoryUnderThatModule: a module's whole-module
// pattern stops at a nested module, and so do its probes: the directory of a changed Go file is
// listed in the module that holds it, where go list loads its package, and never as a directory
// of the module above, which holds no such package.
func TestGolangciInventoryPutsANestedModulesDirectoryUnderThatModule(t *testing.T) {
	root := golangciShapes(t, "nestedmodule")
	outer, inner := golangciOff("nestedmodule", "./..."), golangciOff("nestedmodule/inner", ".")
	// A change to the outer go.mod and to the inner module's file: the inner call names the
	// file's directory itself, and the outer call gets no probe of it.
	files := []string{"nestedmodule/go.mod", "nestedmodule/inner/p.go"}
	if probes := golangciProbes(files, []golangciCall{outer, inner}); len(probes) != 0 {
		t.Fatalf("probes = %v, want none: nestedmodule/inner is the inner module's directory, which its own call names", probes)
	}
	// With the inner go.mod changed too, the inner call is a whole module, and the probe is its.
	innerWhole := golangciOff("nestedmodule/inner", "./...")
	probes := golangciProbes(append(files, "nestedmodule/inner/go.mod"), []golangciCall{outer, innerWhole})
	if want := map[string][]string{"nestedmodule/inner": {"."}}; !reflect.DeepEqual(probes, want) {
		t.Fatalf("probes = %v, want %v", probes, want)
	}

	// nestedmodule.json: go list of "./..." in the outer module, which lists the outer package
	// alone. nestedmodule-inner.json: go list of "." in the inner module, its own package.
	calls, unread, err := golangciBoth(t, root, "nestedmodule/nestedmodule.json", outer, "nestedmodule/go.mod")
	golangciRequireInventory(t, calls, unread, err, []golangciCall{outer})
	calls, unread, err = golangciBoth(t, root, "nestedmodule/nestedmodule-inner.json", inner, "nestedmodule/inner/p.go")
	golangciRequireInventory(t, calls, unread, err, []golangciCall{inner})
	calls, unread, err = golangciInventory(context.Background(), root, files, []golangciCall{outer, inner})
	golangciRequireInventory(t, calls, unread, err, []golangciCall{outer, inner})
}

// TestGolangciInventoryFailsOnAPackageError: an error of a package that a pattern of the call
// matched, other than every file left out by a build constraint, is a side that cannot be read.
// The same error of a package only a probe matched fails nothing: golangci-lint never reads it.
func TestGolangciInventoryFailsOnAPackageError(t *testing.T) {
	root := golangciShapes(t, "nestedmodule")
	// nestedmodule-outer-probe.json: go list of "./inner" in the outer module, which holds no such
	// package: a record with an Error, no Dir and no Go file.
	const capture = "nestedmodule/nestedmodule-outer-probe.json"
	_, _, err := golangciBoth(t, root, capture, golangciOff("nestedmodule", "./inner"), "nestedmodule/inner/p.go")
	golangciRequireUnreadable(t, err, "go list could not load ./inner in nestedmodule",
		"main module (example.com/golist/nestedmodule) does not contain package example.com/golist/nestedmodule/inner")

	// A whole-module call did not ask for ./inner, so the record is a probe's: no error, and no
	// package of the pattern in this capture.
	outer := golangciOff("nestedmodule", "./...")
	calls, unread, err := golangciCaptured(t, capture, outer, "nestedmodule/inner/p.go")
	golangciRequireInventory(t, calls, unread, err, nil)
	// A side with no call for the inner module probes the directory under the outer one, and go
	// list answers the probe with that error beside the outer package.
	calls, unread, err = golangciInventory(context.Background(), root, []string{"nestedmodule/go.mod", "nestedmodule/inner/p.go"}, []golangciCall{outer})
	golangciRequireInventory(t, calls, unread, err, []golangciCall{outer})

	// tagonly.json with its error's directory changed to one that is not the package's: no longer
	// the error go list gives a package whose every file a build constraint leaves out, so it is
	// an error of the package like any other.
	list, err := os.ReadFile(filepath.Join("testdata", "golist", "tagonly", "tagonly.json"))
	if err != nil {
		t.Fatal(err)
	}
	other := bytes.ReplaceAll(list, []byte("Go files in "+golangciCaptureRoot+"/tagonly"), []byte("Go files in "+golangciCaptureRoot+"/other"))
	if bytes.Equal(other, list) {
		t.Fatal("tagonly.json holds no build constraint error of its package's directory")
	}
	_, err = golangciLoadable(golangciOff("tagonly", "."), other, map[string]bool{})
	golangciRequireUnreadable(t, err, "go list could not load example.com/golist/tagonly in tagonly",
		"build constraints exclude all Go files in "+golangciCaptureRoot+"/other")
}

// TestGolangciInventoryFailsOnADependencyError: a package whose import go list cannot resolve is
// a side that cannot be read, though go list exits 0 and names every file of the package.
func TestGolangciInventoryFailsOnADependencyError(t *testing.T) {
	// unresolvedimport.json: go list of "." in a module whose p.go imports example.com/missing,
	// which no module provides: GoFiles, no Error, and one DepsErrors entry at p.go:3:8.
	_, _, err := golangciBoth(t, golangciShapes(t, "unresolvedimport"), "unresolvedimport/unresolvedimport.json", golangciOff("unresolvedimport", "."), "unresolvedimport/p.go")
	golangciRequireUnreadable(t, err, "go list could not load a dependency of example.com/golist/unresolvedimport in unresolvedimport",
		"p.go:3:8: no required module provides package example.com/missing")
}

// TestGolangciInventoryLeavesASyntaxErrorToTheLinter: go list parses a file's package clause and
// imports alone, so a syntax error below them is none of its errors. The package stays in the
// call, and golangci-lint fails on it.
func TestGolangciInventoryLeavesASyntaxErrorToTheLinter(t *testing.T) {
	// syntaxerror.json: go list of "." in a module whose p.go is `func Invalid( {` under a valid
	// package clause. It lists p.go in GoFiles, with no Error.
	call := golangciOff("syntaxerror", ".")
	calls, unread, err := golangciBoth(t, golangciShapes(t, "syntaxerror"), "syntaxerror/syntaxerror.json", call, "syntaxerror/p.go")
	golangciRequireInventory(t, calls, unread, err, []golangciCall{call})
}

// TestGolangciInventoryProbesNoTestdataDirectory: the whole-module pattern reads no directory
// named testdata, and none whose name starts with "_" or ".", at any depth, whatever the build
// constraints of the Go files there. So the inventory probes none, and names none of their files
// as left out by a build constraint.
func TestGolangciInventoryProbesNoTestdataDirectory(t *testing.T) {
	root := golangciShapes(t, "tagonly")
	tagged, err := os.ReadFile(filepath.Join(root, "tagonly", "p_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	// The module's tag-only file again in each kind of directory the pattern skips.
	skipped := []string{"tagonly/.hidden/p_test.go", "tagonly/_generated/p_test.go", "tagonly/sub/testdata/deep/p_test.go", "tagonly/testdata/p_test.go"}
	copies := map[string]string{}
	for _, f := range skipped {
		copies[f] = string(tagged)
	}
	testgit.Write(t, root, copies)
	call := golangciOff("tagonly", "./...")
	changed := append([]string{"tagonly/go.mod", "tagonly/p_test.go"}, skipped...)
	if probes, want := golangciProbes(changed, []golangciCall{call}), (map[string][]string{"tagonly": {"."}}); !reflect.DeepEqual(probes, want) {
		t.Fatalf("probes = %v, want %v", probes, want)
	}
	// tagonly-wildcard.json is go list's answer to "./... .": a probe of a skipped directory
	// would add that directory's package to it, and its file to the files left out.
	calls, unread, err := golangciBoth(t, root, "tagonly/tagonly-wildcard.json", call, changed...)
	golangciRequireInventory(t, calls, unread, err, nil, "tagonly/p_test.go")
}

// TestGolangciInventoryRefusesACutCapture: a list cut inside a package, or one that holds no
// package for a directory the call names, is refused, never read as a call with fewer packages.
func TestGolangciInventoryRefusesACutCapture(t *testing.T) {
	// normal.json: go list of "." in a module of one package the default tags build.
	list, err := os.ReadFile(filepath.Join("testdata", "golist", "normal", "normal.json"))
	if err != nil {
		t.Fatal(err)
	}
	call := golangciOff("normal", ".")
	patterns, err := golangciLoadable(call, list, map[string]bool{})
	if err != nil || !reflect.DeepEqual(patterns, call.Patterns) {
		t.Fatalf("golangciLoadable(whole) = %v, %v; want %v", patterns, err, call.Patterns)
	}
	for name, cut := range map[string][]byte{"inside the package": list[:len(list)/2], "before the package": nil} {
		if patterns, err := golangciLoadable(call, cut, map[string]bool{}); err == nil {
			t.Errorf("golangciLoadable(cut %s) = %v with no error: a cut capture read as a list", name, patterns)
		} else {
			golangciRequireUnreadable(t, err, "go list", "normal")
		}
	}
}

// TestGolangciLintClearsTheCallersGoFlags: go list and golangci-lint both run with no GOFLAGS,
// so tags the caller builds with reach neither, and the linter loads what the inventory listed.
func TestGolangciLintClearsTheCallersGoFlags(t *testing.T) {
	root := golangciShapes(t, "normal", "tagonly")
	t.Setenv("GOFLAGS", "-tags=smoke")

	// tagonly.json was captured with no GOFLAGS. A go list that took the caller's -tags=smoke
	// would build the module's one file, and the inventory would keep its package.
	calls, unread, err := golangciBoth(t, root, "tagonly/tagonly.json", golangciOff("tagonly", "."), "tagonly/p_test.go")
	golangciRequireInventory(t, calls, unread, err, nil, "tagonly/p_test.go")

	// A stand-in for golangci-lint records the GOFLAGS and GOWORK it is started with, and writes
	// a report of no issue where --output.json.path says.
	bin := filepath.Join(t.TempDir(), "golangci-lint")
	stub := `#!/bin/sh
printf 'GOFLAGS=%s GOWORK=%s' "${GOFLAGS-unset}" "${GOWORK-unset}" > "$0.started"
while [ $# -gt 1 ]; do
	[ "$1" != --output.json.path ] || printf '{"Issues":[]}' > "$2"
	shift
done
`
	if err := os.WriteFile(bin, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	findings, err := golangciRunCall(context.Background(), run.Env{Temp: t.TempDir()}, bin, filepath.Join(root, golangciConfig), root, golangciOff("normal", "."))
	if err != nil || len(findings) != 0 {
		t.Fatalf("golangciRunCall = %v, %v; want the stand-in's report of no issue", findings, err)
	}
	started, err := os.ReadFile(bin + ".started")
	if err != nil {
		t.Fatal(err)
	}
	if want := "GOFLAGS= GOWORK=off"; string(started) != want {
		t.Fatalf("golangci-lint started with %q, want %q: the caller's GOFLAGS is -tags=smoke", started, want)
	}
}

// TestGolangciASideWithEveryFileUnreadReadsNoInput: a side whose every changed file a build
// constraint leaves out gives golangci-lint nothing: it installs and runs no linter, reads no
// input, and the executor fails the row naming the files.
func TestGolangciASideWithEveryFileUnreadReadsNoInput(t *testing.T) {
	// tagonly.json: go list of "." in the module this row changes, whose one Go file needs the
	// smoke tag. The inventory keeps no call of it.
	const tagged = "tagonly/p_test.go"
	calls, unread, err := golangciCaptured(t, "tagonly/tagonly.json", golangciOff("tagonly", "."), tagged)
	golangciRequireInventory(t, calls, unread, err, nil, tagged)

	files := map[string]string{".gitattributes": golangciAttributes}
	for _, name := range []string{"go.mod", "p_test.go"} {
		content, err := os.ReadFile(filepath.Join("testdata", "golist", "tagonly", name))
		if err != nil {
			t.Fatal(err)
		}
		files["tagonly/"+name] = string(content)
	}
	repo := testgit.Init(t, files)
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{tagged: files[tagged] + "\n// A comment is a change to the file.\n"}, nil, "edit the tagged test")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", baseRoot, base)
	env := golangciTestEnv(t, repo, base, head)
	env.BaseRoot = baseRoot
	// No module proxy and an empty module cache: an install of golangci-lint would fail at once.
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	row := run.Execute(context.Background(), NewGolangci(), env, []gitx.Change{{Status: 'M', Path: tagged}})
	if row.Status != run.StatusFailed {
		t.Fatalf("status = %s (%s), want %s", row.Status, row.Reason, run.StatusFailed)
	}
	for _, part := range []string{"base: read 0 inputs, with 1 changed files of its classes", "it reads none of " + tagged} {
		if !strings.Contains(row.Reason, part) {
			t.Errorf("reason %q does not name %q", row.Reason, part)
		}
	}
}
