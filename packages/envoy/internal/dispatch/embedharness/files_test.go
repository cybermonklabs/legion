package embedharness

//ci:reads scripts/search-measure/quality_run.py TestHarnessReadsAndWritesScoreSetsFiles runs python3 on it (scoreSetReads, ../../../../../scripts/search-measure): score_set.py's own reader of a saved run, which must read the run the harness wrote
//ci:reads scripts/search-measure/dispatch_read.py TestHarnessReadsAndWritesScoreSetsFiles' python3 imports it with quality_run.py, which reads its version and its client from it

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The fixtures of testdata, captured from score_set.py's own code before this package read or
// wrote a file of its (testdata/CAPTURED.md): the set dump, a keyword-only saved run and a
// full-search saved run. Their ids are the fixtures' own.
const (
	fixtureDocument       = "00000000-0000-0000-0000-000000000002"
	fixtureComment        = "00000000-0000-0000-0000-000000000003"
	fixtureProjectComment = "00000000-0000-0000-0000-000000000004"
)

// jsonShape is the members a JSON Lines file holds and the kind of value each takes: for each
// path of a member, the kinds seen at it over every line (object, array, string, number, bool or
// null). A member of an array's objects is at the array's path with [] after it. What is under
// one of opaque is not walked: it is the caller's own object, whose members are no part of the
// file's shape.
func jsonShape(t *testing.T, path string, opaque ...string) map[string]map[string]bool {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	shape := map[string]map[string]bool{}
	note := func(at, kind string) {
		if shape[at] == nil {
			shape[at] = map[string]bool{}
		}
		shape[at][kind] = true
	}
	var walk func(at string, value any)
	walk = func(at string, value any) {
		switch value := value.(type) {
		case map[string]any:
			note(at, "object")
			if slices.Contains(opaque, at) {
				return
			}
			for name, member := range value {
				walk(at+"."+name, member)
			}
		case []any:
			note(at, "array")
			for _, element := range value {
				walk(at+"[]", element)
			}
		case string:
			note(at, "string")
		case json.Number:
			note(at, "number")
		case bool:
			note(at, "bool")
		case nil:
			note(at, "null")
		}
	}
	lines := bufio.NewScanner(unzipped)
	lines.Buffer(nil, savedRunLineLimit)
	for lines.Scan() {
		decoder := json.NewDecoder(strings.NewReader(lines.Text()))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		walk("", value)
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return shape
}

// scoreSetReads runs score_set.py's own reader of a saved run (quality_run.read_saved_run) on the
// run at path, where the machine has python3, and answers what it read: the run's mode and its
// count of lines. ran is false on a machine without python3, where the reader is not run.
func scoreSetReads(t *testing.T, path string) (read string, ran bool) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		return "", false
	}
	const program = `import sys
sys.path.insert(0, sys.argv[1])
import quality_run
run = quality_run.read_saved_run(sys.argv[2])
print(run.mode, len(run.lines))`
	out, err := exec.Command(python, "-B", "-c", program, filepath.Join("..", "..", "..", "..", "..", "scripts", "search-measure"), path).CombinedOutput()
	if err != nil {
		t.Fatalf("score_set.py's reader refuses the saved run the harness wrote: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out)), true
}

// TestHarnessReadsAndWritesScoreSetsFiles holds the harness to the files of
// scripts/search-measure/score_set.py (dispatch://INFRA-5538, RC3: the set reader and the measures
// are INFRA-5535's). It reads the set dump and the keyword-only saved run that were captured from
// score_set.py's own code, and it writes a saved run with the writers a run of the harness uses
// (Fuse, FusedResults, AnswerRun, WriteSavedRun), whose shape matches the captured full-search
// run's field for field: the same members at every level, and each value of the kind the captured
// run holds there, or null where the harness has no value (the time a server took, which no
// server was asked for). Where the machine has python3, score_set.py's own reader then reads the
// written file.
func TestHarnessReadsAndWritesScoreSetsFiles(t *testing.T) {
	t.Parallel()
	set, err := ReadSet(filepath.Join("testdata", "set-dump.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	pool := map[string]int{"issue:ACME-1": 3, "doc:" + fixtureDocument: 1}
	if want := (Set{Version: 1, Queries: []Query{
		{ID: "A008", Text: "parcel delivery", Part: "a", Class: "short", HeldOut: true, Pool: pool},
		{ID: "A003", Text: "find a parcel", Part: "a", Class: "short", Project: "ACME", Pool: pool},
		{ID: "P001", Text: "Where is my parcel", Part: "b", Class: "question", Pool: map[string]int{"issue:ACME-1": 2}},
	}}); !reflect.DeepEqual(set, want) {
		t.Fatalf("the set dump reads as %+v, want %+v", set, want)
	}
	queries := set.Tuning()
	if len(queries) != 2 || queries[0].ID != "A003" || queries[1].ID != "P001" {
		t.Fatalf("the tuning half is %+v, want A003 and P001", queries)
	}
	if item, err := PoolItem("doc:" + fixtureDocument); err != nil || item != (Item{Kind: KindDocument, ID: fixtureDocument}) || item.PoolKey() != "doc:"+fixtureDocument {
		t.Errorf("the pooled document reads as %+v, %v; want the document, whose pool key is the key read", item, err)
	}

	keywords, err := ReadSavedRun(filepath.Join("testdata", "keywords-only.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if header := keywords.Header; header.Label != "main" || header.SetVersion != 1 || header.Mode != ModeKeywordsOnly || header.Limit != 50 ||
		header.Commit != "0123456789abcdef0123456789abcdef01234567" || header.Settings["DISPATCH_EMBEDDER"] != "azure" {
		t.Errorf("the keyword-only run's header reads as %+v", header)
	}
	if len(keywords.Lines) != 3 {
		t.Fatalf("the keyword-only run holds %d lines, want 3", len(keywords.Lines))
	}
	named, _ := keywords.Line("A008")
	if len(named.Results) != 3 || named.Results[0].Item() != (Item{Kind: KindIssue, ID: "ACME-1"}) || named.Results[0].Score == nil || *named.Results[0].Score != 1.0081967 ||
		named.Results[2].Item() != (Item{Kind: KindDocument, ID: fixtureDocument}) || named.Results[2].Rank != 3 || named.Results[2].Owner == nil || *named.Results[2].Owner != "ACME" || named.Results[2].BlockID != nil {
		t.Errorf("the keyword-only answer of A008 reads as %+v", named.Results)
	}
	retried, _ := keywords.Line("A003")
	if len(retried.Requests) != 2 || retried.Requests[0].Status == nil || *retried.Requests[0].Status != 503 || retried.Requests[0].Error == nil ||
		retried.Standing() == nil || retried.Standing().TookMS == nil || *retried.Standing().TookMS != 7 || len(retried.Results) != 1 {
		t.Errorf("the keyword-only answer of A003 reads as %+v", retried)
	}
	if empty, held := keywords.Line("P001"); !held || empty.Standing() == nil || len(empty.Results) != 0 {
		t.Errorf("the keyword-only answer of P001 reads as %+v, %t; want an answered query with no result", empty, held)
	}

	// The writers on an answer of the tuning half: A003's keyword-only answer, a comment, which is
	// its body list too, fused at 0.25 with a meaning list that holds an ask under no owner and an
	// issue below the floor, and with the windows of the comment, of a document and of a comment on
	// a project's document; P001 has no keyword hit and no meaning row.
	const ask = "00000000-0000-0000-0000-000000000005"
	meaning := map[string][]Row{"A003": {
		{Item: Item{Kind: KindAsk, ID: ask}, Similarity: 0.5},
		{Item: Item{Kind: KindIssue, ID: "ACME-7"}, Similarity: 0.24, Owner: "ACME-7"},
	}}
	own := OwnWindows{
		Nearest: map[Item]Row{
			{Kind: KindDocument, ID: fixtureDocument}:      {Item: Item{Kind: KindDocument, ID: fixtureDocument}, Similarity: 0.41, Owner: "ACME", BlockID: "b-parcel"},
			{Kind: KindComment, ID: fixtureComment}:        {Item: Item{Kind: KindComment, ID: fixtureComment}, Similarity: 0.62, Owner: "ACME-1", BlockID: "b1"},
			{Kind: KindComment, ID: fixtureProjectComment}: {Item: Item{Kind: KindComment, ID: fixtureProjectComment}, Similarity: 0.3},
		},
		Windows: map[Item]int{
			{Kind: KindDocument, ID: fixtureDocument}: 3, {Kind: KindComment, ID: fixtureComment}: 1, {Kind: KindComment, ID: fixtureProjectComment}: 1,
		},
	}
	started := time.Date(2026, time.December, 1, 2, 27, 58, 965229000, time.UTC)
	run := AnswerRun(RunSpec{
		Label: FloorLabel(LengthLabel("candidate", 30000), 25), SetVersion: set.Version, Limit: 50,
		Commit: keywords.Header.Commit, Settings: map[string]any{"candidate": "candidate", "floor": "0.25"},
		StartedAt: started, EndedAt: started.Add(3 * time.Second),
	}, queries, func(query int) []RunResult {
		line, _ := keywords.Line(queries[query].ID)
		return FusedResults(Fuse(KeywordAnswer{Hits: line.Results, Body: items(line.Results)}, meaning[queries[query].ID], own, 0.25), 50)
	})
	if run.Header.Label != "candidate.text-2-issue-30000.floor-0.25" || run.Header.StartedAt != "2026-12-01T02:27:58.965229Z" {
		t.Errorf("the run's header is %+v", run.Header)
	}
	text := func(value string) *string { return &value }
	score := func(value float64) *float64 { return &value }
	// A hit's score is its keyword score plus 1/(60 + its place) in the meaning list, where that
	// list holds it: the comment, a keyword hit, takes the first place by its nearest window, and
	// the ask the second. The document and the project's comment are not in the body list, so the
	// walk reaches neither and they have no meaning row, and the issue below the floor has none.
	wantResults := []RunResult{
		{ID: fixtureComment, Kind: KindComment, Owner: text("ACME-1"), Rank: 1, Score: score(0.0014903 + 1.0/61), BlockID: text("b1")},
		{ID: ask, Kind: KindAsk, Rank: 2, Score: score(1.0 / 62)},
	}
	if !sameResults(run.Lines[0].Results, wantResults) || len(run.Lines[1].Results) != 0 {
		t.Errorf("the fused answers are %s and %s, want %s and none", describe(run.Lines[0].Results), describe(run.Lines[1].Results), describe(wantResults))
	}

	path := filepath.Join(t.TempDir(), run.Header.Label+".jsonl.gz")
	if err := WriteSavedRun(path, run); err != nil {
		t.Fatal(err)
	}
	back, err := ReadSavedRun(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Lines, run.Lines) || back.Header.Label != run.Header.Label || back.Header.SetVersion != run.Header.SetVersion ||
		back.Header.Mode != ModeFull || back.Header.ProgramVersion != ProgramVersion || back.Header.EndedAt != "2026-12-01T02:28:01.965229Z" {
		t.Errorf("the written run reads back as %+v, want what was written, %+v", back, run)
	}

	const settings = ".saved_run.settings"
	captured := jsonShape(t, filepath.Join("testdata", "saved-run.jsonl.gz"), settings)
	wrote := jsonShape(t, path, settings)
	if members, want := slices.Sorted(maps.Keys(wrote)), slices.Sorted(maps.Keys(captured)); !slices.Equal(members, want) {
		t.Errorf("the written run holds the members\n%s\nand the run score_set.py's runner wrote holds\n%s", strings.Join(members, "\n"), strings.Join(want, "\n"))
	}
	for member, kinds := range wrote {
		for kind := range kinds {
			if kind != "null" && !captured[member][kind] {
				t.Errorf("the written run holds a %s at %s, where the run score_set.py's runner wrote holds %v", kind, member, slices.Sorted(maps.Keys(captured[member])))
			}
		}
	}

	if read, ran := scoreSetReads(t, path); !ran {
		t.Log("this machine has no python3, so score_set.py's own reader was not run on the written run")
	} else if want := fmt.Sprintf("%s %d", ModeFull, len(queries)); read != want {
		t.Errorf("score_set.py's reader read the written run as %q, want %q", read, want)
	}

	// What score_set.py's reader refuses, this package's reader and writer refuse too.
	unanswered := run
	unanswered.Lines = []RunLine{{ID: "A003", Requests: []RunRequest{{At: runTime(started)}}, Results: wantResults}}
	if err := WriteSavedRun(filepath.Join(t.TempDir(), "unanswered.jsonl.gz"), unanswered); err == nil || !strings.Contains(err.Error(), "results without a 200 answer") {
		t.Errorf("a run with results on a query no request answered was written: %v", err)
	}
	for name, lines := range map[string]string{
		"a header with no mode":    `{"saved_run": {"label": "x", "set_version": 1}}`,
		"a header with no version": `{"saved_run": {"label": "x", "mode": "full"}}`,
		"a query id that repeats":  `{"saved_run": {"mode": "full", "set_version": 1}}` + "\n" + `{"id": "Q", "requests": [{"status": 200}], "results": []}` + "\n" + `{"id": "Q", "requests": [{"status": 200}], "results": []}`,
		"a request with no status": `{"saved_run": {"mode": "full", "set_version": 1}}` + "\n" + `{"id": "Q", "requests": [{"at": "now"}], "results": []}`,
		"a query with no results":  `{"saved_run": {"mode": "full", "set_version": 1}}` + "\n" + `{"id": "Q", "requests": [{"status": 200}]}`,
		"a query whose results are null": `{"saved_run": {"mode": "full", "set_version": 1}}` + "\n" +
			`{"id": "Q", "requests": [{"status": 200}], "results": null}`,
		"results out of rank order": `{"saved_run": {"mode": "full", "set_version": 1}}` + "\n" + `{"id": "Q", "requests": [{"status": 200}], "results": [{"id": "A-1", "kind": "issue", "rank": 2}]}`,
	} {
		refused := filepath.Join(t.TempDir(), "refused.jsonl.gz")
		writeGzip(t, refused, lines+"\n")
		if _, err := ReadSavedRun(refused); err == nil {
			t.Errorf("%s: the reader read the run", name)
		}
	}
	// The set reader refuses what score_set.py's own set reader refuses, and reads no line past
	// the one value a line holds.
	query := `{"id": "Q1", "text": "a query", "part": "a", "class": "short", "held_out": false, "filters": {}, "pool": {}}`
	for name, lines := range map[string]string{
		"a line with a stray bracket past its value": `{"set": {"version": 1, "queries": 1}}` + "\n" + query + `]`,
		"a first line with a stray bracket":          `{"set": {"version": 1, "queries": 1}}}` + "\n" + query,
		"a query that leaves out a member":           `{"set": {"version": 1, "queries": 1}}` + "\n" + `{"id": "Q1", "text": "a query", "part": "a", "class": "short", "held_out": false, "filters": {}}`,
		"a count of queries that is not the set's":   `{"set": {"version": 1, "queries": 2}}` + "\n" + query,
	} {
		refused := filepath.Join(t.TempDir(), "refused.jsonl")
		if err := os.WriteFile(refused, []byte(lines+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSet(refused); err == nil {
			t.Errorf("%s: the reader read the set", name)
		}
	}
}

// sameResults reports whether got is want: the same items, ranks, owners and blocks, and each
// score the same to within what one floating-point operation rounds.
func sameResults(got, want []RunResult) bool {
	same := func(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return slices.EqualFunc(got, want, func(a, b RunResult) bool {
		return a.Item() == b.Item() && a.Rank == b.Rank && same(a.Owner, b.Owner) && same(a.BlockID, b.BlockID) &&
			(a.Score == nil) == (b.Score == nil) && (a.Score == nil || math.Abs(*a.Score-*b.Score) < 1e-12)
	})
}

// describe is results as a failure prints them: each item with its rank, score, owner and block.
func describe(results []RunResult) string {
	parts := make([]string, len(results))
	for index, result := range results {
		value := func(pointer *string) string {
			if pointer == nil {
				return "none"
			}
			return *pointer
		}
		score := "none"
		if result.Score != nil {
			score = fmt.Sprint(*result.Score)
		}
		parts[index] = fmt.Sprintf("%d %s %s (score %s, owner %s, block %s)", result.Rank, result.Kind, result.ID, score, value(result.Owner), value(result.BlockID))
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

// writeGzip writes content gzipped at path.
func writeGzip(t *testing.T, path, content string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zipped := gzip.NewWriter(file)
	if _, err := zipped.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
