package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reusego/answers"
	"github.com/sjawhar/legion/tools/reusego/record/convert"
)

const (
	target  = "//packages/envoy/internal/cistore:cistore_test"
	pkgPath = "github.com/sjawhar/envoy/internal/cistore"
	commit  = "0123456789abcdef0123456789abcdef01234567"
	writer  = "full-suite"

	pkgLine  = `{"kind":"pkg","base":0,"path":"github.com/sjawhar/envoy/internal/cistore","decls":["github.com/sjawhar/envoy/internal/cistore.Combine"],"hashes":["h-combine"]}`
	testLine = `{"kind":"test","parts":["TestFoo"],"package":"github.com/sjawhar/envoy/internal/cistore","result":"pass","ids":"AA=="}`
)

func rawDirectory(t *testing.T) string {
	t.Helper()
	raw := filepath.Join(t.TempDir(), "raw")
	if err := os.Mkdir(raw, 0o700); err != nil {
		t.Fatalf("making %s: %v", raw, err)
	}
	if err := os.WriteFile(filepath.Join(raw, "4121.jsonl"), []byte(pkgLine+"\n"+testLine+"\n"), 0o600); err != nil {
		t.Fatalf("writing a raw file: %v", err)
	}
	return raw
}

func flagsFor(store, raw string, extra ...string) []string {
	args := []string{
		"-store", store,
		"-target", target,
		"-run", "run-1",
		"-commit", commit,
		"-writer", writer,
		"-shard", "2",
		"-exit", "0",
	}
	return append(append(args, extra...), raw)
}

// answersFile writes the answers of the commit through the producer's own type, so that the
// command reads the format a producer writes. What the contract between the two really gives is
// proved in tools/testkeys, by a test that runs the producer itself.
func answersFile(t *testing.T, decls map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "answers.json")
	handle, err := os.Create(path)
	if err != nil {
		t.Fatalf("making %s: %v", path, err)
	}
	file := &answers.File{
		Format: answers.Format, Commit: commit, Target: target, Binary: "the-binary",
		Build: "a-build", Startup: "a-startup", Decls: decls,
	}
	if err := errors.Join(file.Write(handle), handle.Close()); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

// TestMain is the command itself where a test runs this binary as one.
func TestMain(m *testing.M) {
	if os.Getenv("REUSE_RECORD_COMMAND") != "" {
		main()
	}
	os.Exit(m.Run())
}

func TestTheProgramExitsWithWhatTheCommandGives(t *testing.T) {
	t.Parallel()
	raw := rawDirectory(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for want, args := range [][]string{
		flagsFor(filepath.Join(t.TempDir(), "store"), raw),
		flagsFor(filepath.Join(t.TempDir(), "store"), filepath.Join(raw, "gone")),
		{"-nothing"},
	} {
		run := exec.CommandContext(t.Context(), binary, args...)
		run.Env = append(os.Environ(), "REUSE_RECORD_COMMAND=1")
		out, _ := run.CombinedOutput()
		if got := run.ProcessState.ExitCode(); got != want {
			t.Errorf("the program exits %d over %q, want %d:\n%s", got, args, want, out)
		}
	}
}

func TestTheCommandWritesTheRecordsOfADirectoryOfRawFiles(t *testing.T) {
	t.Parallel()
	raw := rawDirectory(t)
	store := filepath.Join(t.TempDir(), "store")
	notes := &strings.Builder{}
	if code := command(t.Context(), flagsFor(store, raw), notes); code != 0 {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, 0)
	}
	// Every record of a run the converter leaves a question class open for is incomplete, and the
	// notes say which class, so that a reader of a job's log never takes an incomplete record for
	// a reusable one.
	if !strings.Contains(notes.String(), "no record of this run is complete") {
		t.Fatalf("the command left the notes %q, want them to say that no record is complete", notes)
	}
	records, err := reuse.Dir(store)
	if err != nil {
		t.Fatalf("reuse.Dir(%s): %v", store, err)
	}
	unit := reuse.Unit{Kind: reuse.UnitTest, Name: []string{target, pkgPath, "TestFoo"}}
	set, err := records.Records(t.Context(), unit)
	if err != nil {
		t.Fatalf("Records(%s): %v", unit, err)
	}
	held := set.Records()
	if len(held) != 1 {
		t.Fatalf("the store holds %d records of %s, want 1", len(held), unit)
	}
	want := []reuse.Read{{
		Question: reuse.Question{Kind: convert.SyntaxKind, Name: pkgPath + ".Combine"},
		Answer:   reuse.Answer{Hash: "h-combine"},
	}}
	if !slices.Equal(held[0].Reads, want) {
		t.Fatalf("the reads are %+v, want %+v", held[0].Reads, want)
	}
	if held[0].Complete {
		t.Error("the record of a run given no answers file is complete, and its answers close over nothing")
	}
	if held[0].Run != "run-1/shard-2" || held[0].Commit != commit || held[0].Writer != writer {
		t.Fatalf("the record names run %q, commit %q, writer %q", held[0].Run, held[0].Commit, held[0].Writer)
	}
}

// With -answers each mark is answered by the content key of its declaration, which closes over
// what the declaration refers to, and the run also asks how its binary was built and what ran
// before any test.
func TestTheCommandAnswersEachMarkFromTheFileOfItsCommit(t *testing.T) {
	t.Parallel()
	raw := rawDirectory(t)
	store := filepath.Join(t.TempDir(), "store")
	file := answersFile(t, map[string]string{pkgPath + ".Combine": "a-combine"})
	notes := &strings.Builder{}
	if code := command(t.Context(), flagsFor(store, raw, "-answers", file), notes); code != codeWritten {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, codeWritten)
	}
	if strings.Contains(notes.String(), "given no answers file") {
		t.Fatalf("the command read no answers file: %q", notes)
	}
	records, err := reuse.Dir(store)
	if err != nil {
		t.Fatalf("reuse.Dir(%s): %v", store, err)
	}
	unit := reuse.Unit{Kind: reuse.UnitTest, Name: []string{target, pkgPath, "TestFoo"}}
	set, err := records.Records(t.Context(), unit)
	if err != nil {
		t.Fatalf("Records(%s): %v", unit, err)
	}
	held := set.Records()
	if len(held) != 1 {
		t.Fatalf("the store holds %d records of %s, want 1", len(held), unit)
	}
	want := []reuse.Read{
		{Question: reuse.Question{Kind: answers.DeclKind, Name: pkgPath + ".Combine"}, Answer: reuse.Answer{Hash: "a-combine"}},
		{Question: reuse.Question{Kind: answers.BuildKind, Name: target}, Answer: reuse.Answer{Hash: "a-build"}},
		{Question: reuse.Question{Kind: answers.StartupKind, Name: target}, Answer: reuse.Answer{Hash: "a-startup"}},
	}
	if !slices.Equal(held[0].Reads, want) {
		t.Fatalf("the reads are %+v, want %+v", held[0].Reads, want)
	}
}

func TestTheCommandRefusesFlagsItCannotUse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no store":                            {args: []string{"-target", target, "raw"}, want: "needs -store"},
		"no target":                           {args: []string{"-store", "s", "raw"}, want: "needs -target"},
		"no run":                              {args: []string{"-store", "s", "-target", target, "raw"}, want: "needs -run"},
		"no commit":                           {args: []string{"-store", "s", "-target", target, "-run", "r", "raw"}, want: "needs -commit"},
		"no writer":                           {args: []string{"-store", "s", "-target", target, "-run", "r", "-commit", commit, "raw"}, want: "needs -writer"},
		"a short commit":                      {args: []string{"-store", "s", "-target", target, "-run", "r", "-commit", "abc", "-writer", writer, "raw"}, want: "needs 40 hex digits in -commit"},
		"a commit that is not hex":            {args: []string{"-store", "s", "-target", target, "-run", "r", "-commit", strings.Repeat("z", 40), "-writer", writer, "raw"}, want: "needs 40 hex digits in -commit"},
		"a shard before the first":            {args: []string{"-store", "s", "-target", target, "-run", "r", "-commit", commit, "-writer", writer, "-shard", "-1", "raw"}, want: "counts a shard from 1"},
		"no raw path":                         {args: []string{"-store", "s", "-target", target, "-run", "r", "-commit", commit, "-writer", writer, "-exit", "0"}, want: "needs the path of a raw file"},
		"a flag it does not know":             {args: append(flagsFor(t.TempDir(), "-nothing"), rawDirectory(t)), want: "flag provided but not defined"},
		"a store that is no absolute path":    {args: flagsFor("s", "raw"), want: "is not an absolute path"},
		"the package flag it no longer takes": {args: []string{"-store", "s", "-target", target, "-package", pkgPath, "-run", "r", "-commit", commit, "-writer", writer, "raw"}, want: "flag provided but not defined"},
		"no exit status":                      {args: []string{"-store", "s", "-target", target, "-run", "r", "-commit", commit, "-writer", writer, "raw"}, want: "needs -exit"},
	} {
		t.Run(name, func(t *testing.T) {
			notes := &strings.Builder{}
			if code := command(t.Context(), tc.args, notes); code != 2 {
				t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, 2)
			}
			if !strings.Contains(notes.String(), tc.want) {
				t.Fatalf("the notes are %q, want one that holds %q", notes, tc.want)
			}
		})
	}
}

func TestACommitIsTakenInEitherCase(t *testing.T) {
	t.Parallel()
	for _, given := range []string{"0123456789abcdefABCDEF0123456789abcdefAB", commit} {
		if !isCommit(given) {
			t.Errorf("%s is refused, and it is 40 hex digits", given)
		}
	}
	for _, given := range []string{"`", "g", "@", "G", "/", ":"} {
		if given = strings.Repeat(given, 40); isCommit(given) {
			t.Errorf("%s is taken for a commit", given)
		}
	}
}

func TestARunOfNoShardIsNamedAlone(t *testing.T) {
	t.Parallel()
	store, notes := filepath.Join(t.TempDir(), "store"), &strings.Builder{}
	args := []string{"-store", store, "-target", target, "-run", "run-1", "-commit", commit, "-writer", writer, "-exit", "0", rawDirectory(t)}
	if code := command(t.Context(), args, notes); code != 0 {
		t.Fatalf("the command exits %d with the notes %q, want 0", code, notes)
	}
	records, err := reuse.Dir(store)
	if err != nil {
		t.Fatal(err)
	}
	set, err := records.Records(t.Context(), reuse.Unit{Kind: reuse.UnitTest, Name: []string{target, pkgPath, "TestFoo"}})
	if err != nil {
		t.Fatal(err)
	}
	if held := set.Records(); len(held) != 1 || held[0].Run != "run-1" {
		t.Fatalf("the store holds %+v, want one record of run-1", held)
	}
}

func TestTheCommandFailsOnARawPathItCannotRead(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "raw")
	notes := &strings.Builder{}
	store := filepath.Join(t.TempDir(), "store")
	if code := command(t.Context(), flagsFor(store, missing), notes); code != 1 {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, 1)
	}
	if !strings.Contains(notes.String(), missing) {
		t.Fatalf("the notes are %q, want ones that name %s", notes, missing)
	}
}

func TestTheCommandFailsWhereTheStoreCannotHoldARecord(t *testing.T) {
	t.Parallel()
	raw := rawDirectory(t)
	store := filepath.Join(t.TempDir(), "store")
	if err := os.WriteFile(store, []byte("a file where the store belongs\n"), 0o600); err != nil {
		t.Fatalf("writing %s: %v", store, err)
	}
	notes := &strings.Builder{}
	if code := command(t.Context(), flagsFor(store, raw), notes); code != 1 {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, 1)
	}
	if !strings.Contains(notes.String(), "TestFoo") {
		t.Fatalf("the notes are %q, want ones that name the record they could not write", notes)
	}
}

func TestTheCommandNamesTheExitStatusOfARunThatDidNotEndCleanly(t *testing.T) {
	t.Parallel()
	raw := rawDirectory(t)
	store := filepath.Join(t.TempDir(), "store")
	notes := &strings.Builder{}
	args := []string{"-store", store, "-target", target, "-run", "run-1", "-commit", commit, "-writer", writer, "-exit", "2", raw}
	if code := command(t.Context(), args, notes); code != 0 {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, 0)
	}
	if want := "the test binary exited with status 2, so no record of the run is complete, of the 1 it wrote\n"; !strings.HasPrefix(notes.String(), want) {
		t.Fatalf("the notes are %q, want them to start with %q", notes, want)
	}
}
