package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

// meaningBoundsResidencyFile is where a Dispatch build's store holds its exact-read bound, and
// meaningConstantsDispatch the directory of the Dispatch packages -constant names.
const (
	meaningBoundsResidencyFile = "packages/envoy/internal/dispatch/store/meaning_vectors_residency.go"
	meaningConstantsDispatch   = "packages/envoy/internal/dispatch/"
)

// meaningBoundsGit is an empty git repository of the test's own, git run in it, and a writer of a
// file at its path from the repository's root. The test process's GIT_* variables are taken out
// first, and the machine's and the user's configuration with them, as namedChangeRepo does.
func meaningBoundsGit(t *testing.T) (dir string, git func(args ...string) string, write func(path, src string)) {
	t.Helper()
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			fixtureenv.Unset(t, name)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	dir = t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=loadgen test", "-c", "user.email=loadgen@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write = func(path, src string) {
		t.Helper()
		path = filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	return dir, git, write
}

// meaningBoundsRepo is a git repository of the test's own with three commits of the store's
// residency file: one holding the one constant, MeaningVectorExactWindows = 10000, after another
// integer constant and beside a comment that names it with another value; one where the constant is
// gone; and one that keeps the constant beside a function of the kind that returns its bound, the
// per-kind form.
func meaningBoundsRepo(t *testing.T) (dir, withConstant, without, perKind string) {
	t.Helper()
	dir, git, write := meaningBoundsGit(t)
	write(meaningBoundsResidencyFile, `package store

// meaningVectorRowsBatch is how many windows one statement reads.
const meaningVectorRowsBatch = 2000

// MeaningVectorExactWindows = 1 is no value of it; the constant below is.
const (
	MeaningVectorGraphSuffix  = "_hnsw"
	MeaningVectorExactWindows = 10000
)
`)
	git("add", "-A")
	git("commit", "-q", "-m", "the one constant")
	withConstant = git("rev-parse", "HEAD")
	write(meaningBoundsResidencyFile, `package store

const meaningVectorRowsBatch = 2000
`)
	git("commit", "-q", "-am", "no bound")
	without = git("rev-parse", "HEAD")
	write(meaningBoundsResidencyFile, `package store

const MeaningVectorExactWindows = 10000

func MeaningVectorExactBound(kind string) int64 {
	if kind == "issue" {
		return 5100
	}
	return MeaningVectorExactWindows
}
`)
	git("commit", "-q", "-am", "per kind")
	perKind = git("rev-parse", "HEAD")
	return dir, withConstant, without, perKind
}

// meaningConstantsRepo is a git repository of the test's own whose one commit holds the store's
// bound and the declarations -constant reads or refuses: in the store's files, a literal after a
// comment that names it with another value, an expression of constants of other files, a name
// declared in two files for two builds and an exported variable, and a constant of a package below
// the store's directory; in api's, a literal, a variable that only a test file assigns and that a
// function shadows, variables a function assigns, increments and points to, a constant of another
// package's constant, a string, a constant of iota, and in a test file a constant of its own.
func meaningConstantsRepo(t *testing.T) (dir, commit string) {
	t.Helper()
	dir, git, write := meaningBoundsGit(t)
	store, api := meaningConstantsDispatch+"store/", meaningConstantsDispatch+"api/"
	write(meaningBoundsResidencyFile, `package store

// MeaningVectorWalkLimit = 5 is no value of it; the declaration below is.
const (
	MeaningVectorExactWindows = 10000
	MeaningVectorWalkLimit    = 3000
)
`)
	write(store+"walk.go", `package store

const meaningVectorPerArm = (MeaningVectorWalkLimit + 0x10) / meaningVectorArms << 1

var MeaningVectorWalkVar = 3000
`)
	write(store+"arms.go", "package store\n\nconst meaningVectorArms = 5\n")
	write(store+"twice_linux.go", "//go:build linux\n\npackage store\n\nconst meaningVectorTwice = 1\n")
	write(store+"twice_other.go", "//go:build !linux\n\npackage store\n\nconst meaningVectorTwice = 2\n")
	write(store+"below/below.go", "package below\n\nconst meaningVectorBelow = 9\n")
	write(api+"search.go", `package api

import "example.com/contracts"

const searchBM25RescoreDepth = 20

var meaningVectorWalkDepth = 3000

var (
	searchAssigned    = 40
	searchIncremented = 40
	searchPointed     = 40
)

const (
	searchWindowCandidates = 10 * contracts.SearchKindDepth
	searchName             = "walk"
	searchFirst            = iota
)

func shadow() int {
	meaningVectorWalkDepth := 1
	return meaningVectorWalkDepth
}

func lower() *int {
	searchAssigned = 20
	searchIncremented++
	return &searchPointed
}
`)
	write(api+"search_test.go", `package api

const searchTestDepth = 7

func init() { meaningVectorWalkDepth = 15 }
`)
	git("add", "-A")
	git("commit", "-q", "-m", "constants")
	return dir, git("rev-parse", "HEAD")
}

// meaningBoundsOutput is what runMeaningBounds prints for args, and its error.
func meaningBoundsOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	runErr := runMeaningBounds(args)
	os.Stdout = stdout
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

// meaningBoundsOneConstantFlags is the first line meaning-bounds prints of a store whose one
// constant is 10000.
const meaningBoundsOneConstantFlags = "-bound ask_part>10000 -bound comment_block>10000 -bound document_block>10000 -bound issue>10000 -bound message_block>10000"

// TestMeaningBoundsReadsTheOneConstantForEveryKind: a build whose store holds the one constant has
// that bound for every kind, large above it, as its parsed source declares it, not as any text that
// names it; the first line is the -bound flag graph-walkable reads back to the same bounds, and the
// record after it names the commit as git resolves it, the file and the symbol.
func TestMeaningBoundsReadsTheOneConstantForEveryKind(t *testing.T) {
	dir, withConstant, _, _ := meaningBoundsRepo(t)
	out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", withConstant[:12])
	if err != nil {
		t.Fatalf("meaning-bounds: %v", err)
	}
	flags, record, _ := strings.Cut(out, "\n")
	if flags != meaningBoundsOneConstantFlags {
		t.Errorf("the first line is %q, want %q", flags, meaningBoundsOneConstantFlags)
	}
	var r meaningBoundsRecord
	if err := json.Unmarshal([]byte(record), &r); err != nil {
		t.Fatalf("the lines after the first are no JSON record: %v: %s", err, record)
	}
	want := meaningBoundSource{Bound: 10000, LargeWhen: ">", File: meaningBoundsResidencyFile, Symbol: "MeaningVectorExactWindows"}
	if r.Commit != withConstant || r.Form != "one-constant" || len(r.Bounds) != 5 {
		t.Errorf("the record is %+v, want commit %s, the one-constant form and the five kinds", r, withConstant)
	}
	for _, kind := range meaningVectorKinds {
		if r.Bounds[kind] != want {
			t.Errorf("the record's %s is %+v, want %+v", kind, r.Bounds[kind], want)
		}
	}
	parsed := meaningBoundsFlag{}
	fs := flag.NewFlagSet("graph-walkable", flag.ContinueOnError)
	fs.Var(parsed, "bound", "")
	if err := fs.Parse(strings.Fields(flags)); err != nil {
		t.Fatalf("graph-walkable's -bound refuses the printed flags: %v", err)
	}
	for kind, b := range r.Bounds {
		if parsed[kind] != (meaningBound{Bound: b.Bound, LargeWhen: b.LargeWhen}) {
			t.Errorf("the printed flag gives %s %+v, the record %+v", kind, parsed[kind], b)
		}
	}
	if len(parsed) != len(r.Bounds) {
		t.Errorf("the printed flag gives %v, the record %v", parsed, r.Bounds)
	}
}

// TestMeaningBoundsRefusesABuildWithNoBound: a commit whose store holds no form of the bound, one
// whose store holds a function of the kind beside the constant, which the one constant would
// misread, and a commit the repository does not hold, are refused by name, and nothing is printed.
func TestMeaningBoundsRefusesABuildWithNoBound(t *testing.T) {
	dir, _, without, perKind := meaningBoundsRepo(t)
	for _, tc := range []struct{ commit, want string }{
		{without, "MeaningVectorExactWindows"},
		{without, meaningBoundsResidencyFile},
		{perKind, "MeaningVectorExactBound"},
		{"0123456789abcdef0123456789abcdef01234567", "0123456789abcdef0123456789abcdef01234567"},
	} {
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", tc.commit)
		if err == nil || !strings.Contains(err.Error(), tc.want) || out != "" {
			t.Errorf("meaning-bounds of %s printed %q and ended with %v, want a refusal naming %s and nothing printed", tc.commit, out, err, tc.want)
		}
	}
}

// TestMeaningBoundsRefusesBadFlags: the flags are judged before git runs.
func TestMeaningBoundsRefusesBadFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-commit", "HEAD"}, "-repo"},
		{[]string{"-repo", t.TempDir()}, "-commit"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "extra"}, "extra"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "MeaningVectorWalkLimit"}, "MeaningVectorWalkLimit"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "../store.MeaningVectorWalkLimit"}, "../store.MeaningVectorWalkLimit"},
		{[]string{"-repo", t.TempDir(), "-commit", "HEAD", "-constant", "store.1x"}, "store.1x"},
	} {
		if out, err := meaningBoundsOutput(t, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) || out != "" {
			t.Errorf("meaning-bounds %v printed %q and ended with %v, want a refusal naming %s", tc.args, out, err, tc.want)
		}
	}
}

// meaningConstantRecord is a constant as meaning-bounds' record holds it.
type meaningConstantRecord struct {
	Value  int64  `json:"value"`
	Decl   string `json:"decl"`
	File   string `json:"file"`
	Symbol string `json:"symbol"`
}

// TestMeaningBoundsRecordsEachNamedConstant: each -constant PKG.NAME, given more than once, is read
// from the declarations of PKG's files outside its tests at the commit: a literal, not a comment
// that names it with another value; an expression of the package's constants of other files,
// divided as Go divides integers; an unexported name; and a variable only a test assigns, which a
// local of its name in a function does not hide. The record holds each by the name given, with its
// value, declaration, file and symbol, and the first line is the bounds as without -constant.
func TestMeaningBoundsRecordsEachNamedConstant(t *testing.T) {
	dir, commit := meaningConstantsRepo(t)
	store, api := meaningConstantsDispatch+"store/", meaningConstantsDispatch+"api/"
	cases := []struct {
		what, constant string
		want           meaningConstantRecord
	}{
		{"a literal", "store.MeaningVectorWalkLimit", meaningConstantRecord{3000, "const", meaningBoundsResidencyFile, "MeaningVectorWalkLimit"}},
		{"an expression of constants", "store.meaningVectorPerArm", meaningConstantRecord{1206, "const", store + "walk.go", "meaningVectorPerArm"}},
		{"an unexported name", "api.searchBM25RescoreDepth", meaningConstantRecord{20, "const", api + "search.go", "searchBM25RescoreDepth"}},
		{"a variable only a test assigns", "api.meaningVectorWalkDepth", meaningConstantRecord{3000, "var", api + "search.go", "meaningVectorWalkDepth"}},
	}
	args := []string{"-repo", dir, "-commit", commit}
	for _, tc := range cases {
		args = append(args, "-constant", tc.constant)
	}
	out, err := meaningBoundsOutput(t, args...)
	if err != nil {
		t.Fatalf("meaning-bounds: %v", err)
	}
	flags, record, _ := strings.Cut(out, "\n")
	if flags != meaningBoundsOneConstantFlags {
		t.Errorf("the first line is %q, want %q", flags, meaningBoundsOneConstantFlags)
	}
	var r struct {
		Constants map[string]meaningConstantRecord `json:"constants"`
	}
	if err := json.Unmarshal([]byte(record), &r); err != nil {
		t.Fatalf("the lines after the first are no JSON record: %v: %s", err, record)
	}
	for _, tc := range cases {
		if got, ok := r.Constants[tc.constant]; !ok || got != tc.want {
			t.Errorf("%s: the record holds %s as %+v (present: %t), want %+v", tc.what, tc.constant, got, ok, tc.want)
		}
	}
	if len(r.Constants) != len(cases) {
		t.Errorf("the record holds the constants %v, want the %d named", r.Constants, len(cases))
	}
}

// TestMeaningBoundsRefusesAConstantItCannotRead: a -constant the commit's source does not declare
// once, outside PKG's tests, as an integer of literals and PKG's constants is refused, naming what
// could not be read, and nothing is printed, though another -constant is readable: a name no file
// declares, one only a package below PKG's directory declares, one only a test file declares, one
// two files declare for two builds, a variable a function assigns, increments or points to, an
// exported variable, a constant of another package's constant, of iota or of a string, and a
// package the commit does not hold.
func TestMeaningBoundsRefusesAConstantItCannotRead(t *testing.T) {
	dir, commit := meaningConstantsRepo(t)
	for _, tc := range []struct {
		what, constant string
		want           []string
	}{
		{"a name no file declares", "store.meaningVectorNone", []string{"meaningVectorNone"}},
		{"a name of a package below", "store.meaningVectorBelow", []string{"meaningVectorBelow"}},
		{"a name only a test declares", "api.searchTestDepth", []string{"searchTestDepth"}},
		{"a name declared twice", "store.meaningVectorTwice", []string{"meaningVectorTwice", "twice_linux.go", "twice_other.go"}},
		{"an assigned variable", "api.searchAssigned", []string{"searchAssigned"}},
		{"an incremented variable", "api.searchIncremented", []string{"searchIncremented"}},
		{"a variable pointed to", "api.searchPointed", []string{"searchPointed"}},
		{"an exported variable", "store.MeaningVectorWalkVar", []string{"MeaningVectorWalkVar"}},
		{"another package's constant", "api.searchWindowCandidates", []string{"contracts.SearchKindDepth"}},
		{"a constant of iota", "api.searchFirst", []string{"iota"}},
		{"a string", "api.searchName", []string{`"walk"`}},
		{"a package the commit does not hold", "nowhere.Depth", []string{meaningConstantsDispatch + "nowhere"}},
	} {
		out, err := meaningBoundsOutput(t, "-repo", dir, "-commit", commit, "-constant", "store.MeaningVectorWalkLimit", "-constant", tc.constant)
		named := err != nil
		for _, want := range tc.want {
			named = named && strings.Contains(err.Error(), want)
		}
		if !named || out != "" {
			t.Errorf("%s: meaning-bounds -constant %s printed %q and ended with %v, want a refusal naming %v and nothing printed", tc.what, tc.constant, out, err, tc.want)
		}
	}
}
