package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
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

func flagsFor(store, raw string) []string {
	return []string{
		"-store", store,
		"-target", target,
		"-run", "run-1",
		"-commit", commit,
		"-writer", writer,
		"-shard", "2",
		"-exit", "0",
		raw,
	}
}

func TestTheCommandWritesTheRecordsOfADirectoryOfRawFiles(t *testing.T) {
	t.Parallel()
	raw := rawDirectory(t)
	store := filepath.Join(t.TempDir(), "store")
	notes := &strings.Builder{}
	if code := command(t.Context(), flagsFor(store, raw), notes); code != codeWritten {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, codeWritten)
	}
	if notes.String() != "" {
		t.Fatalf("the command left the notes %q, want none", notes)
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
		Question: reuse.Question{Kind: convert.QuestionKind, Name: pkgPath + ".Combine"},
		Answer:   reuse.Answer{Hash: "h-combine"},
	}}
	if !slices.Equal(held[0].Reads, want) {
		t.Fatalf("the reads are %+v, want %+v", held[0].Reads, want)
	}
	if held[0].Run != "run-1/shard-2" || held[0].Commit != commit || held[0].Writer != writer {
		t.Fatalf("the record names run %q, commit %q, writer %q", held[0].Run, held[0].Commit, held[0].Writer)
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
		"a flag it does not know":             {args: []string{"-nothing"}, want: "flag provided but not defined"},
		"the package flag it no longer takes": {args: []string{"-store", "s", "-target", target, "-package", pkgPath, "-run", "r", "-commit", commit, "-writer", writer, "raw"}, want: "flag provided but not defined"},
		"no exit status":                      {args: []string{"-store", "s", "-target", target, "-run", "r", "-commit", commit, "-writer", writer, "raw"}, want: "needs -exit"},
	} {
		t.Run(name, func(t *testing.T) {
			notes := &strings.Builder{}
			if code := command(t.Context(), tc.args, notes); code != codeUsage {
				t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, codeUsage)
			}
			if !strings.Contains(notes.String(), tc.want) {
				t.Fatalf("the notes are %q, want one that holds %q", notes, tc.want)
			}
		})
	}
}

func TestTheCommandFailsOnARawPathItCannotRead(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "raw")
	notes := &strings.Builder{}
	store := filepath.Join(t.TempDir(), "store")
	if code := command(t.Context(), flagsFor(store, missing), notes); code != codeFailed {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, codeFailed)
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
	if code := command(t.Context(), flagsFor(store, raw), notes); code != codeFailed {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, codeFailed)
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
	if code := command(t.Context(), args, notes); code != codeWritten {
		t.Fatalf("the command exits %d with the notes %q, want %d", code, notes, codeWritten)
	}
	if want := "the test binary exited with status 2, so no record of the run is complete, of the 1 it wrote\n"; notes.String() != want {
		t.Fatalf("the notes are %q, want %q", notes, want)
	}
}
