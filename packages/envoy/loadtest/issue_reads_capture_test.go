package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestTheCaptureRecordsTheAskBlocksStatesAndTheRequirementsTextSizes holds the writes capture to
// what writes.json gains (dispatch://INFRA-7290/artifact/facts-contract-md §6), against a stub of
// production: a text target's asks, one for each entry of its text read's asks member in document
// order, each its state (none for a block no ask indexes), the length of its selection and whether
// it has an answer's words and an answerer; and each coverage requirement's text_bytes, the byte
// length of its text (bytes, not runes), 0 for an empty one. None of production's words, logins,
// keys or ids enters the file. Its negative control is a text read production refuses, which
// fails the capture naming the document's placeholder and never its id.
func TestTheCaptureRecordsTheAskBlocksStatesAndTheRequirementsTextSizes(t *testing.T) {
	t.Parallel()
	const (
		document = "0f0e0d0c-0b0a-4909-8807-060504030201"
		refused  = "a7f00000-1111-4222-8333-444455556666"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/artifacts/" + document + "/versions/4", "/api/v1/artifacts/" + refused + "/versions/2":
			fmt.Fprint(w, `{"markdown":"Some words of production.\n"}`)
		case "/api/v1/artifacts/" + document + "/text":
			fmt.Fprint(w, `{"markdown":"Some words of production.\n","unsettled":false,"version":4,"asks":[
				{"block_id":"ship","state":"answered","answered_by":"someone","answered_at":"2026-11-02T10:00:00Z","selected":["Ship","Hold"],"answer":"Ship it on Monday."},
				{"block_id":"wait","state":"answered","answered_by":"someone","answered_at":"2026-11-02T10:00:00Z","selected":[]},
				{"block_id":"drop","state":"resolved"},
				{"block_id":"later","state":"open"},
				{"block_id":"unopened"}]}`)
		case "/api/v1/artifacts/" + refused + "/text":
			http.Error(w, `{"code":"INTERNAL"}`, http.StatusInternalServerError)
		case "/api/v1/issues/ZZTOP-418/coverage":
			fmt.Fprint(w, `{"has_plan":true,"requirements":[
				{"block_id":"login","text":"The login holds a session.","checks":2,"plan_tasks":1},
				{"block_id":"empty","text":"","checks":0,"plan_tasks":0},
				{"block_id":"accents","text":"Café ünïcode","checks":1,"plan_tasks":0}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &captureRun{base: srv.URL, token: "token", client: srv.Client(), pace: time.NewTicker(time.Millisecond),
		ph: &placeholders{Issues: map[string]string{"ZZTOP-418": "PRJA-1"}}, skipped: map[string]int{}}
	defer c.pace.Stop()
	ctx := context.Background()

	captured, err := c.captureDocument(ctx, document, "doc-1", "issue", "PRJA-1", 4)
	if err != nil {
		t.Fatal(err)
	}
	wantAsks := []writesAsk{
		{State: "answered", Selected: 2, Answer: true, AnsweredBy: true},
		{State: "answered", Selected: 0, Answer: false, AnsweredBy: true},
		{State: "resolved"},
		{State: "open"},
		{},
	}
	if !reflect.DeepEqual(captured.Asks, wantAsks) {
		t.Errorf("the capture records the asks %+v, want %+v", captured.Asks, wantAsks)
	}
	writes := writesFile{Documents: []writesDocument{captured}}
	if err := c.captureCoverage(ctx, []string{"ZZTOP-418"}, &writes); err != nil {
		t.Fatal(err)
	}
	// "Café ünïcode" is 12 runes in 15 bytes.
	wantRequirements := []writesRequirement{{Checks: 2, PlanTasks: 1, TextBytes: 26}, {}, {Checks: 1, TextBytes: 15}}
	if len(writes.Coverage) != 1 || !reflect.DeepEqual(writes.Coverage[0].Requirements, wantRequirements) {
		t.Fatalf("the capture records the coverage %+v, want the requirements %+v", writes.Coverage, wantRequirements)
	}
	raw, err := json.Marshal(writes)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range []string{
		`"asks":[{"state":"answered","selected":2,"answer":true,"answered_by":true},`,
		`{"state":"","selected":0,"answer":false,"answered_by":false}]`,
		`{"checks":2,"plan_tasks":1,"text_bytes":26}`,
	} {
		if !strings.Contains(string(raw), held) {
			t.Errorf("writes.json holds no %s:\n%s", held, raw)
		}
	}
	for _, production := range []string{"someone", "Ship", "Monday", "login", "session", "Café", "ZZTOP", document, "ship", "unopened"} {
		if strings.Contains(string(raw), production) {
			t.Errorf("writes.json holds production's %q:\n%s", production, raw)
		}
	}

	_, err = c.captureDocument(ctx, refused, "doc-9", "issue", "PRJA-1", 2)
	if err == nil || !strings.Contains(err.Error(), "doc-9") || strings.Contains(err.Error(), refused) {
		t.Fatalf("the capture of a text read production refuses = %v, want a failure naming doc-9 and not its id", err)
	}
	t.Logf("negative control, a text read production refuses: %v", err)
}

// TestTheCaptureKeepsTheStepsTypesAnswersAndRatings holds the capture of a steps target to what
// the writes give a step beside its row, against a stub of production: a type the answer skeleton
// keeps (skeletonEnum answers it unchanged, implementation) is kept; each answer's model is its
// placeholder, the one the step's own model takes where they are one, its calls kept, answers []
// kept as [] and null as none; a rating kept and its reason by its byte length. None of
// production's models, keys, types or words enters the file. Its negative control is a type the
// skeleton does not keep (one of capitals, one an id), which is a placeholder of its own.
func TestTheCaptureKeepsTheStepsTypesAnswersAndRatings(t *testing.T) {
	t.Parallel()
	const uuidType = "0f0e0d0c-0b0a-4909-8807-060504030201"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/issues/ZZTOP-418/steps" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"tasks":[{"task":"ship-login","needs":[],"planned":[{"name":"implementation"},{"name":"review:alice-login"}],"steps":[
			{"step":1,"kind":"step","role":"implementation","type":"implementation","agent":"agent-secret","model":"claude-secret",
			 "answers":[{"model":"claude-secret","calls":7},{"model":"gpt-secret","calls":2}],"generation":3,"result":"passed","rating":null,"rating_reason":null},
			{"step":2,"kind":"step","role":"review:alice-login","type":"Review Of Alice","generation":3,"answers":[]},
			{"step":3,"kind":"retro","role":"retro","type":"","generation":3,"answers":null,"rating":4,"rating_reason":"The plan fit the work."},
			{"step":4,"kind":"step","role":"testing","type":"`+uuidType+`","generation":3}]}]}`)
	}))
	defer srv.Close()
	c := &captureRun{base: srv.URL, token: "token", client: srv.Client(), pace: time.NewTicker(time.Millisecond),
		ph: &placeholders{Issues: map[string]string{"ZZTOP-418": "PRJA-1"}, Sessions: map[string]string{}}, skipped: map[string]int{}}
	defer c.pace.Stop()
	var writes writesFile
	if err := c.captureSteps(context.Background(), []string{"ZZTOP-418"}, &writes); err != nil {
		t.Fatal(err)
	}
	if len(writes.Steps) != 1 || len(writes.Steps[0].Tasks) != 1 || len(writes.Steps[0].Tasks[0].Steps) != 4 {
		t.Fatalf("the capture records the steps %+v, want one task of four steps", writes.Steps)
	}
	steps := writes.Steps[0].Tasks[0].Steps
	placeholder := regexp.MustCompile(`^model-\d+$`)
	implementation := steps[0]
	if implementation.Type != "implementation" || implementation.Answers == nil || len(*implementation.Answers) != 2 {
		t.Fatalf("step 1 is recorded %+v, want its type implementation and its two answers", implementation)
	}
	first, second := (*implementation.Answers)[0], (*implementation.Answers)[1]
	if first.Model != implementation.Model || !placeholder.MatchString(first.Model) || first.Calls != 7 ||
		second.Model == first.Model || !placeholder.MatchString(second.Model) || second.Calls != 2 {
		t.Errorf("step 1's answers are %+v (its model %s), want its model's placeholder of 7 calls, then another of 2", *implementation.Answers, implementation.Model)
	}
	if implementation.Rating != nil || implementation.RatingReason != nil {
		t.Errorf("step 1, rated by nobody, is recorded the rating %v and the reason %v", implementation.Rating, implementation.RatingReason)
	}
	if steps[1].Answers == nil || len(*steps[1].Answers) != 0 || steps[2].Answers != nil {
		t.Errorf("step 2's answers are %v and step 3's %v, want [] and none", steps[1].Answers, steps[2].Answers)
	}
	if retro := steps[2]; retro.Rating == nil || *retro.Rating != 4 || retro.RatingReason == nil || retro.RatingReason.Bytes != 22 || retro.Type != "" {
		t.Errorf("step 3, the retro, is recorded %+v, want the rating 4, a reason of 22 bytes and no type", retro)
	}
	other := regexp.MustCompile(`^type-\d+$`)
	if !other.MatchString(steps[1].Type) || !other.MatchString(steps[3].Type) || steps[1].Type == steps[3].Type {
		t.Errorf("the types the skeleton does not keep are recorded %q and %q, want a placeholder each", steps[1].Type, steps[3].Type)
	}
	t.Logf("negative control, the types the skeleton does not keep: %q and %q", steps[1].Type, steps[3].Type)
	raw, err := json.Marshal(writes)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range []string{`"type":"implementation"`, `"answers":[]`, `"rating":4,"rating_reason":{"bytes":22}`} {
		if !strings.Contains(string(raw), held) {
			t.Errorf("writes.json holds no %s:\n%s", held, raw)
		}
	}
	for _, production := range []string{"secret", "alice", "Review", uuidType, "plan fit", "ship-login"} {
		if strings.Contains(string(raw), production) {
			t.Errorf("writes.json holds production's %q:\n%s", production, raw)
		}
	}
}

// TestTheCaptureMakesEachListedDocumentATextTarget holds the capture to the v2 lists read with
// include=text (listTextReads, captureListedDocuments), against a stub of production: of
// skeletons.json's entries, the v2 issue list read in the form include=text&limit=20 is read again
// in that form, once though two entries name it, and each document it lists that writes.json holds
// no text target of yet is captured as one (its newest, of the census's number, and its live
// text), under its placeholders; a file it lists, and a document already a text target, are not
// captured again. Its negative controls: the forms that read no text (no include, include=blocks)
// and the v1 list are not read (the stub refuses them), and a listed document the census does not
// know, and one whose newest the census read as bytes, are left out and counted.
func TestTheCaptureMakesEachListedDocumentATextTarget(t *testing.T) {
	t.Parallel()
	const (
		listed  = "0a0a0a0a-0000-4000-8000-00000000000a"
		already = "0b0b0b0b-0000-4000-8000-00000000000b"
		stored  = "0c0c0c0c-0000-4000-8000-00000000000c"
		unknown = "0d0d0d0d-0000-4000-8000-00000000000d"
		file    = "0e0e0e0e-0000-4000-8000-00000000000e"
	)
	var mu sync.Mutex
	lists := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/issues/ZZTOP-418/artifacts":
			if r.URL.RawQuery != "include=text&limit=20" {
				http.Error(w, `{"code":"INTERNAL"}`, http.StatusInternalServerError)
				return
			}
			mu.Lock()
			lists++
			mu.Unlock()
			fmt.Fprintf(w, `{"items":[{"id":%q,"kind":"doc","markdown":"Words."},{"id":%q,"kind":"file"},{"id":%q,"kind":"doc"},{"id":%q,"kind":"doc"},{"id":%q,"kind":"doc"}],"total":5}`,
				listed, file, already, unknown, stored)
		case "/api/v1/artifacts/" + listed + "/versions/3":
			fmt.Fprint(w, `{"markdown":"Some words of production.\n"}`)
		case "/api/v1/artifacts/" + listed + "/text":
			fmt.Fprint(w, `{"markdown":"Other words.\n","unsettled":true,"version":null,"asks":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	census := newShapesCensus()
	for _, a := range []struct {
		id, kind string
		reads    map[int]seedRead
	}{
		{listed, "doc", map[int]seedRead{}},
		{already, "doc", map[int]seedRead{}},
		{stored, "doc", map[int]seedRead{3: {Number: 3, Representation: "bytes"}}},
		{file, "file", map[int]seedRead{}},
	} {
		census.know(censusArtifactRow{ID: a.id, Kind: a.kind, OwnerKind: "issue", Owner: "ZZTOP-418", Versions: 2, Newest: 2}, "test")
		maps.Copy(census.artifacts[a.id].reads, a.reads)
	}
	census.artifacts[listed].row.Versions, census.artifacts[listed].row.Newest = 3, 3
	ph := &placeholders{Issues: map[string]string{"ZZTOP-418": "PRJA-1"}, Projects: map[string]string{}, Sessions: map[string]string{},
		Artifacts: map[string]artifactPlaceholder{listed: {Name: "doc-1"}, already: {Name: "doc-2"}, stored: {Name: "doc-3"}, file: {Name: "file-4"}}}
	c := &captureRun{base: srv.URL, token: "token", client: srv.Client(), pace: time.NewTicker(time.Millisecond), ph: ph, skipped: map[string]int{}}
	defer c.pace.Stop()
	entry := func(variant, query string) skeletonEntry {
		return skeletonEntry{Variant: variant, Route: "/api/v2/issues/{key}/artifacts", Path: "/api/v2/issues/{key}/artifacts", Query: query,
			ProductionQuery: query, TargetKind: targetOwnerList, Target: readTarget{OwnerKind: "issue", Owner: "PRJA-1"}}
	}
	v1 := entry("v1-issue-artifacts", "include=text")
	v1.Route, v1.Path = "/api/v1/issues/{key}/artifacts", "/api/v1/issues/{key}/artifacts"
	reads := listTextReads(skeletonsFile{Entries: []skeletonEntry{
		entry("v2-issue-artifacts", ""), entry("v2-issue-artifacts", "include=text&limit=20"), entry("v2-issue-artifacts", "include=blocks&limit=20"),
		entry("v2-issue-artifacts", "include=text&limit=20"), v1,
	}})
	if len(reads) != 1 || reads[0].Query != "include=text&limit=20" {
		t.Fatalf("the lists read with include=text are %+v, want the v2 issue list in include=text&limit=20 alone", reads)
	}
	writes := writesFile{Documents: []writesDocument{{Artifact: "doc-2", OwnerKind: "issue", Owner: "PRJA-1"}}}
	captured, err := c.captureListedDocuments(context.Background(), census, newCaptureNames(ph, census), reads, &writes)
	if err != nil {
		t.Fatal(err)
	}
	if captured != 1 || len(writes.Documents) != 2 || lists != 1 {
		t.Fatalf("the capture of the lists read %d lists and captured %d documents: %+v; want one list and doc-1 beside doc-2", lists, captured, writes.Documents)
	}
	if got := writes.Documents[1]; got.Artifact != "doc-1" || got.OwnerKind != "issue" || got.Owner != "PRJA-1" || got.Newest.Number != 3 ||
		got.Newest.Bytes != len("Some words of production.\n") || got.Live.Matches != "none" || got.Live.Bytes != len("Other words.\n") {
		t.Errorf("the listed document is captured %+v, want doc-1 of PRJA-1, its newest version 3 and its live text none", got)
	}
	for why, want := range map[string]int{
		"a document a v2 list's include=text form names that the census does not know":       1,
		"a document a v2 list's include=text form names whose newest version is no Markdown": 1,
	} {
		if c.skipped[why] != want {
			t.Errorf("the capture left out %d of %q, want %d", c.skipped[why], why, want)
		}
	}
	t.Logf("negative control, the listed documents left out: %v", c.skipped)
	raw, err := json.Marshal(writes)
	if err != nil {
		t.Fatal(err)
	}
	for _, production := range []string{"ZZTOP", listed, unknown, "words"} {
		if strings.Contains(string(raw), production) {
			t.Errorf("writes.json holds production's %q:\n%s", production, raw)
		}
	}
}
