package convert

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reusego/answers"
)

const (
	target  = "//packages/envoy/internal/cistore:cistore_test"
	pkgPath = "github.com/sjawhar/envoy/internal/cistore"
	runPath = "github.com/sjawhar/envoy/internal/cirun"
	commit  = "0123456789abcdef0123456789abcdef01234567"
	writer  = "full-suite"

	binaryName = "the-binary-of-the-commit"
	buildKey   = "a-build"
	startupKey = "a-startup"
)

// decl is one declaration of a fixture package: the hash of its own syntax, which the running
// binary writes in its package line, and the content key the answers of the commit give it.
type decl struct{ name, syntax, answer string }

var (
	combine = decl{pkgPath + ".Combine", "h-combine", "a-combine"}
	readAll = decl{pkgPath + ".(Reader).Read", "h-read", "a-read"}
	start   = decl{runPath + ".Start", "h-start", "a-start"}
	setup   = decl{runPath + ".init#run.go#0", "h-init", "a-init"}
)

// read is the read a run that had the answers of its commit makes of the declaration, and
// syntaxRead the one a run given no answers file makes.
func (d decl) read() reuse.Read {
	return reuse.Read{Question: reuse.Question{Kind: answers.DeclKind, Name: d.name}, Answer: reuse.Answer{Hash: d.answer}}
}

func (d decl) syntaxRead() reuse.Read {
	return reuse.Read{Question: reuse.Question{Kind: SyntaxKind, Name: d.name}, Answer: reuse.Answer{Hash: d.syntax}}
}

// answered are the reads of a record of a run that had the answers of its commit: one for each
// declaration its test marked, and then the two that every test of the binary makes.
func answered(decls ...decl) []reuse.Read {
	reads := make([]reuse.Read, 0, len(decls)+2)
	for _, d := range decls {
		reads = append(reads, d.read())
	}
	return append(reads,
		reuse.Read{Question: reuse.Question{Kind: answers.BuildKind, Name: target}, Answer: reuse.Answer{Hash: buildKey}},
		reuse.Read{Question: reuse.Question{Kind: answers.StartupKind, Name: target}, Answer: reuse.Answer{Hash: startupKey}})
}

// answersOfCommit is the file testkeys writes for the commit, answering those declarations.
func answersOfCommit(decls ...decl) *answers.File {
	file := &answers.File{
		Format: answers.Format, Commit: commit, Target: target, Binary: binaryName,
		Build: buildKey, Startup: startupKey, Decls: map[string]string{},
	}
	for _, d := range decls {
		file.Decls[d.name] = d.answer
	}
	return file
}

func options() Options {
	return Options{Target: target, Run: "run-1", Commit: commit, Writer: writer, Answers: answersOfCommit(combine, readAll, start, setup)}
}

func rawJSON(t *testing.T, fields map[string]any) string {
	t.Helper()
	text, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("a raw line of %v: %v", fields, err)
	}
	return string(text) + "\n"
}

func pkgJSON(t *testing.T, base int, path string, decls ...decl) string {
	t.Helper()
	return rawJSON(t, pkgFields(base, path, decls))
}

// holesJSON is the line of a package some of whose declarations carry no mark.
func holesJSON(t *testing.T, base int, path string, skipped int, decls ...decl) string {
	t.Helper()
	fields := pkgFields(base, path, decls)
	fields["skipped"] = skipped
	return rawJSON(t, fields)
}

func pkgFields(base int, path string, decls []decl) map[string]any {
	names, hashes := []string{}, []string{}
	for _, d := range decls {
		names, hashes = append(names, d.name), append(hashes, d.syntax)
	}
	return map[string]any{"kind": "pkg", "base": base, "path": path, "decls": names, "hashes": hashes}
}

func testJSONOf(t *testing.T, pkg, name, result string, ids ...uint64) string {
	t.Helper()
	var parts []string
	if name != "" {
		parts = strings.Split(name, "/")
	}
	return partsJSON(t, pkg, parts, result, ids...)
}

// partsJSON is a test line that names its test by its parts, as a run writes it.
func partsJSON(t *testing.T, pkg string, parts []string, result string, ids ...uint64) string {
	t.Helper()
	return rawJSON(t, map[string]any{"kind": "test", "parts": parts, "package": pkg, "result": result, "ids": encodeIDs(ids...)})
}

func testJSON(t *testing.T, name, result string, ids ...uint64) string {
	t.Helper()
	return testJSONOf(t, pkgPath, name, result, ids...)
}

func unattributedJSON(t *testing.T, ids ...uint64) string {
	t.Helper()
	return rawJSON(t, map[string]any{"kind": "unattributed", "ids": encodeIDs(ids...)})
}

func encodeIDs(ids ...uint64) string {
	var raw []byte
	var last uint64
	for _, id := range ids {
		raw = binary.AppendUvarint(raw, id-last)
		last = id
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func twoPackages(t *testing.T) string {
	t.Helper()
	return pkgJSON(t, 0, pkgPath, combine, readAll) + pkgJSON(t, 2, runPath, start, setup)
}

func writeRaw(t *testing.T, dir, name string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

func convertWith(t *testing.T, opts Options, missing []string, paths ...string) (reuse.Store, string, error) {
	t.Helper()
	store, err := reuse.Dir(filepath.Join(t.TempDir(), "records"))
	if err != nil {
		t.Fatalf("reuse.Dir: %v", err)
	}
	notes := &strings.Builder{}
	err = run(t.Context(), store, opts, paths, notes, missing)
	return store, notes.String(), err
}

// converted is a run that had the answers of its commit and whose converter has no question class
// left open, which is where a complete record is possible.
func converted(t *testing.T, wantNotes string, paths ...string) reuse.Store {
	t.Helper()
	store, notes, err := convertWith(t, options(), nil, paths...)
	if err != nil {
		t.Fatalf("the conversion failed: %v", err)
	}
	if notes != wantNotes {
		t.Fatalf("the notes are %q, want %q", notes, wantNotes)
	}
	return store
}

func unitIn(pkg string, parts ...string) reuse.Unit {
	return reuse.Unit{Kind: reuse.UnitTest, Name: append([]string{target, pkg}, parts...)}
}

func recordsOf(t *testing.T, store reuse.Store, unit reuse.Unit) []reuse.Record {
	t.Helper()
	set, err := store.Records(t.Context(), unit)
	if err != nil {
		t.Fatalf("Records(%s): %v", unit, err)
	}
	if unreadable := set.Unreadable(); len(unreadable) > 0 {
		t.Fatalf("the store could not read %v", unreadable)
	}
	return set.Records()
}

func wantRecord(t *testing.T, store reuse.Store, unit reuse.Unit, complete bool, reads ...reuse.Read) reuse.Record {
	t.Helper()
	held := recordsOf(t, store, unit)
	if len(held) != 1 {
		t.Fatalf("the store holds %d records of %s, want 1", len(held), unit)
	}
	if held[0].Complete != complete {
		t.Errorf("the record of %s is complete=%t, want %t", unit, held[0].Complete, complete)
	}
	if !slices.Equal(held[0].Reads, reads) {
		t.Errorf("the reads of %s are %+v, want %+v", unit, held[0].Reads, reads)
	}
	return held[0]
}

func TestARecordHoldsWhatItsTestLineSaid(t *testing.T) {
	t.Parallel()
	for word, kind := range map[string]reuse.ResultKind{"pass": reuse.ResultPass, "fail": reuse.ResultFailure} {
		t.Run(word, func(t *testing.T) {
			path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", word, 0, 3), unattributedJSON(t, 1, 3))
			rec := wantRecord(t, converted(t, "", path), unitIn(pkgPath, "TestFoo"), true, answered(combine, readAll, setup)...)
			if rec.Result != (reuse.Result{Kind: kind}) {
				t.Errorf("the result is %+v, want %q", rec.Result, kind)
			}
			if rec.Run != "run-1" || rec.Commit != commit || rec.Writer != writer {
				t.Errorf("the record names run %q, commit %q and writer %q", rec.Run, rec.Commit, rec.Writer)
			}
		})
	}
}

func TestASkipIsRecordedAsNeitherAPassNorAFailure(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "skip", 0))
	store := converted(t, path+": TestFoo skipped itself, so its record is incomplete\n", path)
	rec := wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, answered(combine)...)
	if want := (reuse.Result{Kind: reuse.ResultValue, Hash: "skip"}); rec.Result != want {
		t.Fatalf("the result is %+v, want %+v", rec.Result, want)
	}
}

// A run writes the parts of each test it ran, so a subtest whose own name holds a slash is not
// the test a nesting of that name would be.
func TestAUnitNamesATestByTheRunsOwnParts(t *testing.T) {
	t.Parallel()
	for name, parts := range map[string][]string{
		"a test":                    {"TestFoo"},
		"a subtest":                 {"TestFoo", "sub"},
		"a nesting":                 {"TestFoo", "sub#01", "deep"},
		"a name that holds a slash": {"TestFoo", "sub/deep"},
		"a name of odd bytes":       {"TestFoo", `a|b\c`, `\|`},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), partsJSON(t, pkgPath, parts, "pass", 0))
			want := unitIn(pkgPath, parts...)
			rec := wantRecord(t, converted(t, "", path), want, true, answered(combine)...)
			back, err := reuse.ParseUnit(rec.Unit.String())
			if err != nil {
				t.Fatalf("ParseUnit(%q): %v", rec.Unit, err)
			}
			if back.Kind != want.Kind || !slices.Equal(back.Name, want.Name) {
				t.Fatalf("the unit's stored name reads back as %q, want %q", back.Name, want.Name)
			}
		})
	}
	nested := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t),
		partsJSON(t, pkgPath, []string{"TestFoo", "sub", "deep"}, "pass", 0),
		partsJSON(t, pkgPath, []string{"TestFoo", "sub/deep"}, "pass", 1))
	store := converted(t, "", nested)
	wantRecord(t, store, unitIn(pkgPath, "TestFoo", "sub", "deep"), true, answered(combine)...)
	wantRecord(t, store, unitIn(pkgPath, "TestFoo", "sub/deep"), true, answered(readAll)...)
}

func TestAFaultOfOneTestLineLeavesItsRecordAloneIncomplete(t *testing.T) {
	t.Parallel()
	undecodable := rawJSON(t, map[string]any{"kind": "test", "parts": []string{"TestFoo"}, "package": pkgPath, "result": "pass", "ids": "AIA="})
	const beyond = "marks 1 declarations that no package line of the file names, the first "
	falling := rawJSON(t, map[string]any{"kind": "test", "parts": []string{"TestFoo"}, "package": pkgPath, "result": "pass", "ids": "AAA="})
	for name, tc := range map[string]struct {
		line  string
		pkg   string
		cause string
		reads []decl
	}{
		"a mark no package line names": {testJSON(t, "TestFoo", "pass", 0, 7, 9), pkgPath, "marks 2 declarations that no package line of the file names, the first 7", []decl{combine, readAll}},
		"one mark past the last one":   {testJSON(t, "TestFoo", "pass", 0, 4), pkgPath, beyond + "4", []decl{combine, readAll}},
		"no package":                   {testJSONOf(t, "", "TestFoo", "pass", 0), "", "names no package", []decl{combine, readAll}},
		"a skip":                       {testJSON(t, "TestFoo", "skip", 0), pkgPath, "skipped itself", []decl{combine, readAll}},
		"no mark":                      {testJSON(t, "TestFoo", "pass"), pkgPath, "marks no declaration", []decl{readAll}},
		"a mark cut short":             {undecodable, pkgPath, "holds marks that do not decode (mark 2 is no whole number)", []decl{combine, readAll}},
		"a mark that does not rise":    {falling, pkgPath, "holds marks that do not decode (mark 2 does not rise from 0)", []decl{combine, readAll}},
	} {
		t.Run(name, func(t *testing.T) {
			// Every real run has marks that no record held, so the fixture has them too: a guard
			// over the test's own marks and the file's together could not fail without them.
			path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), tc.line, testJSON(t, "TestBar", "pass", 2), unattributedJSON(t, 1))
			store := converted(t, path+": TestFoo "+tc.cause+", so its record is incomplete\n", path)
			wantRecord(t, store, unitIn(tc.pkg, "TestFoo"), false, answered(tc.reads...)...)
			wantRecord(t, store, unitIn(pkgPath, "TestBar"), true, answered(readAll, start)...)
		})
	}
}

func TestAFaultOfAFileLeavesEachOfItsRecordsIncomplete(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line  string
		cause string
		lost  bool
	}{
		"it ends one byte into a line":  {"{", "ends mid-line, at line 4", true},
		"it ends mid-line":              {strings.TrimSuffix(testJSON(t, "TestCut", "pass", 1), "\"}\n"), "ends mid-line, at line 4", true},
		"a line that does not parse":    {"{]\n", "line 4 does not parse", true},
		"an unknown kind":               {"{\"kind\":\"bench\"}\n", "line 4 is of an unknown kind", true},
		"an unknown result":             {testJSON(t, "TestOdd", "odd", 1), "line 4 gives a test an unknown result", true},
		"a test with no name":           {testJSON(t, "", "pass", 1), "line 4 gives a test no name", true},
		"a test with an empty part":     {partsJSON(t, pkgPath, []string{"TestFoo", ""}, "pass", 1), "line 4 gives a test a name with an empty part", true},
		"a package that holds a hole":   {holesJSON(t, 9, "example.com/holes", 1), "runs 1 declarations of example.com/holes that carry no mark", false},
		"two packages at one index":     {pkgJSON(t, 1, "example.com/other", start), "gives declaration 1 to both " + pkgPath + " and example.com/other", false},
		"two later ones at one index":   {pkgJSON(t, 3, "example.com/other", start), "gives declaration 3 to both " + runPath + " and example.com/other", false},
		"fewer hashes than names":       {rawJSON(t, map[string]any{"kind": "pkg", "base": 9, "path": "p", "decls": []string{"p.F"}}), "line 4 gives a package 1 declarations and 0 hashes", false},
		"an unnamed mark outside tests": {unattributedJSON(t, 7, 9) + unattributedJSON(t, 7), "marks declaration 7 outside every test, and no package line names it", false},
		"undecodable marks outside tests": {
			rawJSON(t, map[string]any{"kind": "unattributed", "ids": "!"}), "line 4 holds marks that do not decode", false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeRaw(t, dir, "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0), tc.line)
			whole := writeRaw(t, dir, "2.jsonl", twoPackages(t), testJSON(t, "TestBar", "pass", 1))
			store, said, err := convertWith(t, options(), nil, path, whole)
			if lost := err != nil; lost != tc.lost {
				t.Errorf("the conversion returns %v, want an error is %t", err, tc.lost)
			}
			if err != nil {
				said += err.Error()
			}
			if strings.Count(said, path+": "+tc.cause) != 1 || !strings.Contains(said, "no record of the file is complete") {
				t.Errorf("the conversion said %q, want it to name %s and %q once", said, path, tc.cause)
			}
			wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, answered(combine)...)
			wantRecord(t, store, unitIn(pkgPath, "TestBar"), true, answered(readAll)...)
		})
	}
}

// What the converter says goes to the log and the summary of a public run, and a damaged raw file can
// hold anything, so a fault names the line and what is wrong with it.
func TestNoFaultQuotesWhatTheRawFileHolds(t *testing.T) {
	t.Parallel()
	const planted = "5319008"
	for name, line := range map[string]string{
		"text that does not parse":    planted + "x\n",
		"a number of the wrong type":  `{"kind":"pkg","base":` + planted + `.5}` + "\n",
		"an unknown kind":             `{"kind":"` + planted + `"}` + "\n",
		"an unknown result":           testJSON(t, "TestFoo", planted, 0),
		"a name with an empty part":   partsJSON(t, pkgPath, []string{planted, ""}, "pass", 0),
		"fewer hashes than names":     rawJSON(t, map[string]any{"kind": "pkg", "base": 9, "path": planted, "decls": []string{planted}}),
		"marks that do not decode":    rawJSON(t, map[string]any{"kind": "unattributed", "ids": planted + "!"}),
		"a line that is cut mid-text": `{"kind":"` + planted,
	} {
		t.Run(name, func(t *testing.T) {
			path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestBar", "pass", 0), line)
			_, said, err := convertWith(t, options(), nil, path)
			if err != nil {
				said += err.Error()
			}
			said = strings.ReplaceAll(said, path, "")
			if !strings.Contains(said, "line 4") || strings.Contains(said, planted) {
				t.Fatalf("the conversion said %q, want it to name line 4 and quote nothing of it", said)
			}
		})
	}
}

func TestALineThatNamesNoTestOfTheRunHasNoRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line string
		unit reuse.Unit
	}{
		"no name":             {partsJSON(t, pkgPath, nil, "pass", 0), unitIn(pkgPath)},
		"an empty part":       {partsJSON(t, pkgPath, []string{"TestFoo", ""}, "pass", 0), unitIn(pkgPath, "TestFoo", "")},
		"an unknown result":   {testJSON(t, "TestFoo", "odd", 0), unitIn(pkgPath, "TestFoo")},
		"no text that parses": {"{]\n", unitIn("")},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), tc.line)
			store, _, err := convertWith(t, options(), nil, path)
			if err == nil || !strings.Contains(err.Error(), "line 3") || strings.Contains(err.Error(), "\n") {
				t.Errorf("the conversion returns %v, want one error, which names line 3", err)
			}
			if held := recordsOf(t, store, tc.unit); len(held) != 0 {
				t.Errorf("the store holds %+v of a line that has no record", held)
			}
		})
	}
}

// A package whose every declaration carries no mark takes no index, so its line gives the index the
// next package starts at.
func TestAPackageThatHoldsOnlyAHoleHidesNoOtherPackage(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", holesJSON(t, 2, "example.com/holes", 1), twoPackages(t), testJSON(t, "TestFoo", "pass", 0, 2))
	store, _, err := convertWith(t, options(), nil, path)
	if err != nil {
		t.Fatal(err)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, answered(combine, start)...)
}

// A run writes a package's line as the first mark of the package needs it, not in the order of the
// indices.
func TestPackageLinesStandInAnyOrder(t *testing.T) {
	t.Parallel()
	third := decl{"example.com/third.F", "h-third", "a-third"}
	path := writeRaw(t, t.TempDir(), "1.jsonl", pkgJSON(t, 4, "example.com/third", third), pkgJSON(t, 2, runPath, start, setup),
		testJSON(t, "TestFoo", "pass", 3, 4), pkgJSON(t, 0, pkgPath, combine, readAll), testJSON(t, "TestBar", "pass", 0, 1, 2))
	opts := options()
	opts.Answers = answersOfCommit(combine, readAll, start, setup, third)
	store, notes, err := convertWith(t, opts, nil, path)
	if err != nil || notes != "" {
		t.Fatalf("a whole raw file gives the error %v and the notes %q, want neither", err, notes)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), true, answered(setup, third)...)
	wantRecord(t, store, unitIn(pkgPath, "TestBar"), true, answered(combine, readAll, start)...)
}

func TestAPackageLineThatLacksAHashAnswersNothing(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t),
		rawJSON(t, map[string]any{"kind": "pkg", "base": 4, "path": "p", "decls": []string{"p.F"}}), testJSON(t, "TestFoo", "pass", 0, 4))
	store, notes, err := convertWith(t, options(), nil, path)
	if err != nil {
		t.Fatal(err)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, answered(combine)...)
	if want := "marks 1 declarations that no package line of the file names, the first 4"; !strings.Contains(notes, want) {
		t.Fatalf("the notes are %q, want them to hold %q", notes, want)
	}
}

func TestATestWithTwoLinesHasNoCompleteRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	one := writeRaw(t, dir, "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "fail", 0), testJSON(t, "TestTwice", "pass", 0), testJSON(t, "TestTwice", "pass", 1))
	two := writeRaw(t, dir, "2.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 1), testJSONOf(t, pkgPath+"_test", "TestFoo", "pass", 2))
	store := converted(t, "TestFoo has 2 test lines, in "+one+" and "+two+", so no record of it is complete\n"+
		"TestTwice has 2 test lines, in "+one+", so no record of it is complete\n", one, two)
	for _, name := range []string{"TestFoo", "TestTwice"} {
		held := recordsOf(t, store, unitIn(pkgPath, name))
		if len(held) != 2 || held[0].Complete || held[1].Complete {
			t.Errorf("the store holds %+v of %s, want two records and neither complete", held, name)
		}
	}
	wantRecord(t, store, unitIn(pkgPath+"_test", "TestFoo"), true, answered(start)...)
}

func TestAMarkIsResolvedInItsOwnFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRaw(t, dir, "1.jsonl", pkgJSON(t, 0, pkgPath, combine, readAll), testJSON(t, "TestFoo", "pass", 0), unattributedJSON(t, 1))
	writeRaw(t, dir, "2.jsonl", pkgJSON(t, 0, runPath, start), testJSON(t, "TestBar", "pass", 0))
	store := converted(t, "", dir)
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), true, answered(combine, readAll)...)
	wantRecord(t, store, unitIn(pkgPath, "TestBar"), true, answered(start)...)
}

func TestADirectoryStandsForTheRawFilesDirectlyInIt(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "raw[1]")
	if err := os.MkdirAll(filepath.Join(dir, "deeper.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := convertWith(t, options(), nil, dir); err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("a directory with no raw file gives %v, want an error that names it", err)
	}
	writeRaw(t, dir, "notes.txt", "no raw line\n")
	writeRaw(t, dir, "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0))
	wantRecord(t, converted(t, "", dir), unitIn(pkgPath, "TestFoo"), true, answered(combine)...)
}

func TestAPathThatCannotBeReadLosesNoOtherRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := writeRaw(t, dir, "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0))
	missing := filepath.Join(dir, "2.jsonl")
	store, _, err := convertWith(t, options(), nil, missing, path)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("a raw file that is not there gives %v, want an error that names it", err)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), true, answered(combine)...)
}

func TestARawFileOfADirectoryThatCannotBeReadIsNamed(t *testing.T) {
	t.Parallel()
	for name, points := range map[string]string{"it cannot be opened": "gone", "it opens and cannot be read": "."} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeRaw(t, dir, "2.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0))
			unread := filepath.Join(dir, "1.jsonl")
			if err := os.Symlink(points, unread); err != nil {
				t.Fatal(err)
			}
			store, _, err := convertWith(t, options(), nil, dir)
			if err == nil || !strings.Contains(err.Error(), unread) {
				t.Fatalf("the conversion returns %v, want an error that names %s", err, unread)
			}
			wantRecord(t, store, unitIn(pkgPath, "TestFoo"), true, answered(combine)...)
		})
	}
}

// refusing is a store that takes no record of one unit.
type refusing struct {
	reuse.Store
	unit reuse.Unit
}

func (r refusing) Add(ctx context.Context, rec reuse.Record) error {
	if rec.Unit.String() == r.unit.String() {
		return errors.New("refused")
	}
	return r.Store.Add(ctx, rec)
}

func TestARecordTheStoreRefusesIsNamedAndNotCounted(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0), testJSON(t, "TestBar", "pass", 1))
	store := refusing{reuse.Memory(), unitIn(pkgPath, "TestFoo")}
	opts, notes := options(), &strings.Builder{}
	opts.Exit = 1
	if err := Run(t.Context(), store, opts, []string{path}, notes); err == nil || !strings.Contains(err.Error(), "the record of TestFoo: refused") {
		t.Fatalf("the conversion returns %v, want an error that names TestFoo", err)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestBar"), false, answered(readAll)...)
	if want := "of the 1 it wrote"; !strings.Contains(notes.String(), want) {
		t.Fatalf("the notes are %q, want them to hold %q", notes, want)
	}
}

func TestAShardIsNamedInTheRunAndNotInTheUnit(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0))
	opts := options()
	opts.Shard = 3
	store, _, err := convertWith(t, opts, nil, path)
	if err != nil {
		t.Fatal(err)
	}
	if rec := wantRecord(t, store, unitIn(pkgPath, "TestFoo"), true, answered(combine)...); rec.Run != "run-1/shard-3" {
		t.Fatalf("the record names the run %q, want run-1/shard-3", rec.Run)
	}
}

func TestARunThatDidNotEndCleanlyHasNoCompleteRecord(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0), testJSON(t, "TestBar", "pass", 2))
	for name, tc := range map[string]struct {
		exit      int
		complete  bool
		notes     string
		wantReuse bool
		reason    reuse.Reason
	}{
		"a run that ended cleanly": {complete: true, wantReuse: true, reason: reuse.ReasonReused},
		"a run that did not": {
			exit:   2,
			notes:  "the test binary exited with status 2, so no record of the run is complete, of the 2 it wrote\n",
			reason: reuse.ReasonIncomplete,
		},
	} {
		t.Run(name, func(t *testing.T) {
			opts := options()
			opts.Exit = tc.exit
			store, notes, err := convertWith(t, opts, nil, path)
			if err != nil {
				t.Fatalf("the conversion failed: %v", err)
			}
			if notes != tc.notes {
				t.Fatalf("the notes are %q, want %q", notes, tc.notes)
			}
			rec := wantRecord(t, store, unitIn(pkgPath, "TestFoo"), tc.complete, answered(combine)...)
			wantRecord(t, store, unitIn(pkgPath, "TestBar"), tc.complete, answered(start)...)
			decision := decide(rec, answersOf(rec))
			if decision.Reuse != tc.wantReuse || decision.Reason != tc.reason {
				t.Fatalf("on the record's own answers the decision is reuse=%t for %q, want reuse=%t for %q", decision.Reuse, decision.Reason, tc.wantReuse, tc.reason)
			}
		})
	}
}

func decide(rec reuse.Record, answers reuse.Answers) reuse.Decision {
	now := time.Now()
	return reuse.Decide(reuse.Request{
		Unit:      rec.Unit,
		Records:   reuse.RecordSetOf(rec),
		Answers:   answers,
		Trust:     reuse.TrustedWriters{writer},
		Freshness: reuse.Freshness{Newest: now.Add(-time.Hour), Complete: true, Now: now},
	})
}

func answersOf(rec reuse.Record) reuse.AnswerMap {
	answers := reuse.AnswerMap{}
	for _, read := range rec.Reads {
		answers[read.Question] = read.Answer
	}
	return answers
}

// A run the producer step gave no answers file is answered by the binary alone, which hashes each
// declaration's own syntax and closes over nothing the declaration refers to, so no record of it
// may be reused.
func TestARunGivenNoAnswersFileIsNeverReused(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0, 1, 2))
	opts := options()
	opts.Answers = nil
	store, notes, err := convertWith(t, opts, nil, path)
	if err != nil {
		t.Fatalf("a whole raw file gives the error %v, want none", err)
	}
	want := "no record of this run is complete: the run was given no answers file, so each declaration" +
		" is answered by the hash of its own syntax, which closes over nothing it refers to\n"
	if notes != want {
		t.Fatalf("the notes are %q, want %q", notes, want)
	}
	rec := wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, combine.syntaxRead(), readAll.syntaxRead(), start.syntaxRead())
	if decision := decide(rec, answersOf(rec)); decision.Reuse || decision.Reason != reuse.ReasonIncomplete {
		t.Fatalf("on the record's own answers the decision is reuse=%t for %q, want a run for %q", decision.Reuse, decision.Reason, reuse.ReasonIncomplete)
	}
}

// What a Go test can use and no answer names holds every record incomplete, whatever the run
// marked. Missing is that list, and it is not empty today.
func TestWhatNoAnswerNamesHoldsEveryRecordIncomplete(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0))
	store, notes, err := convertWith(t, options(), []string{"file", "env"}, path)
	if err != nil {
		t.Fatalf("a whole raw file gives the error %v, want none", err)
	}
	want := "no record of this run is complete: a Go test can use file, env, and no answer of this converter names those\n"
	if notes != want {
		t.Fatalf("the notes are %q, want %q", notes, want)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, answered(combine)...)
}

func TestRunWritesNoCompleteRecord(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0))
	store, err := reuse.Dir(filepath.Join(t.TempDir(), "records"))
	if err != nil {
		t.Fatalf("reuse.Dir: %v", err)
	}
	notes := &strings.Builder{}
	if err := Run(t.Context(), store, options(), []string{path}, notes); err != nil {
		t.Fatalf("a whole raw file gives the error %v, want none", err)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, answered(combine)...)
	if want := "a Go test can use file, env, service, process, and no answer of this converter names those"; !strings.Contains(notes.String(), want) {
		t.Fatalf("the notes are %q, want them to hold %q", notes, want)
	}
}

// A declaration the answers file does not answer is in no read of the record, and the record is
// incomplete: an answer that is missing refuses reuse, and a loose one would allow it.
func TestAMarkTheAnswersDoNotAnswerLeavesItsRecordIncomplete(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0, 1))
	opts := options()
	opts.Answers = answersOfCommit(combine, start, setup)
	store, notes, err := convertWith(t, opts, nil, path)
	if err != nil {
		t.Fatalf("a whole raw file gives the error %v, want none", err)
	}
	want := path + ": TestFoo marks 1 declarations the answers of the commit do not answer, the first " + readAll.name + ", so its record is incomplete\n"
	if notes != want {
		t.Fatalf("the notes are %q, want %q", notes, want)
	}
	wantRecord(t, store, unitIn(pkgPath, "TestFoo"), false, answered(combine)...)
}

// With the answers of its commit a record closes over what each declaration it marked refers to,
// so the core reuses the test until one of the answers it holds moves. The two questions every
// test of the binary asks move it as a declaration does.
func TestARecordAnsweredByItsCommitIsReusedUntilOneAnswerMoves(t *testing.T) {
	t.Parallel()
	path := writeRaw(t, t.TempDir(), "1.jsonl", twoPackages(t), testJSON(t, "TestFoo", "pass", 0, 2))
	rec := wantRecord(t, converted(t, "", path), unitIn(pkgPath, "TestFoo"), true, answered(combine, start)...)
	held := answersOf(rec)
	if decision := decide(rec, held); !decision.Reuse || decision.Reason != reuse.ReasonReused {
		t.Fatalf("with every answer equal the unit runs for %q, want it reused", decision.Reason)
	}
	for name, question := range map[string]reuse.Question{
		"a declaration the test ran": {Kind: answers.DeclKind, Name: start.name},
		"what ran before any test":   {Kind: answers.StartupKind, Name: target},
		"how the binary was built":   {Kind: answers.BuildKind, Name: target},
	} {
		t.Run(name, func(t *testing.T) {
			moved := maps.Clone(held)
			moved[question] = reuse.Answer{Hash: "a-moved"}
			decision := decide(rec, moved)
			if decision.Reuse || decision.Reason != reuse.ReasonAnswerDiffers {
				t.Fatalf("with one answer moved the decision is reuse=%t for %q, want a run for %q", decision.Reuse, decision.Reason, reuse.ReasonAnswerDiffers)
			}
			if got := decision.Verdicts[0].Question; got == nil || *got != question {
				t.Fatalf("the decision names the question %+v, want %+v", got, question)
			}
		})
	}
}
