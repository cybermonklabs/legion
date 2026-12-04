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

// TestTheCaptureReadsEachWorkloadVersionTheCensusNeverRead holds the capture of the versions the
// workload's version routes target that the census holds no read of (captureUnreadVersions), and
// the shapes it gives (markTextTargets), against a stub of production: each such version is read
// once, by its artifact's id, though two routes target it; a Markdown one is recorded in versions
// with its size and structure, and one production serves as a file (its Content-Disposition, a
// document's JSON version as much as an image's) in files with its size, its media type and, a
// JSON one's, its gzip size; and the shapes of the census make each a served read of its artifact
// at that size. Its negative controls: a version the census read, a recorded miss's target, a
// route that reads no version, and the newest version and past it of a text target and of a
// coverage target's spec are not read (the stub refuses them); a target that resolves to no
// artifact and a version production answers 404 are left out and counted; and a version
// production answers 500 fails the capture, naming its placeholder and never its id. None of
// production's words or ids enters writes.json.
func TestTheCaptureReadsEachWorkloadVersionTheCensusNeverRead(t *testing.T) {
	t.Parallel()
	const (
		projectDoc = "1a1a1a1a-0000-4000-8000-00000000001a"
		jsonDoc    = "1b1b1b1b-0000-4000-8000-00000000001b"
		image      = "1c1c1c1c-0000-4000-8000-00000000001c"
		gone       = "1d1d1d1d-0000-4000-8000-00000000001d"
		textTarget = "1e1e1e1e-0000-4000-8000-00000000001e"
		spec       = "1f1f1f1f-0000-4000-8000-00000000001f"
		refused    = "2a2a2a2a-0000-4000-8000-00000000002a"
	)
	markdown := "# Production's heading\n\nA paragraph of production's words.\n\n- one\n- two\n"
	jsonBody := `{"production":["a","b","c"],"words":"production's own"}`
	pngBody := "\x89PNG\r\n\x1a\nproduction's pixels"
	version := func(id string, number int) string { return fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", id, number) }
	var mu sync.Mutex
	reads := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads[r.URL.RequestURI()]++
		mu.Unlock()
		switch r.URL.RequestURI() {
		case version(projectDoc, 4), version(textTarget, 2):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"markdown": markdown, "number": 4, "size": len(markdown)})
		case version(jsonDoc, 2):
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Disposition", `attachment; filename="production.json"`)
			fmt.Fprint(w, jsonBody)
		case version(image, 1):
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Disposition", `attachment; filename="production.png"`)
			fmt.Fprint(w, pngBody)
		case version(gone, 9):
			http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
		default:
			http.Error(w, `{"code":"INTERNAL"}`, http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	census := newShapesCensus()
	group := censusGroup{source: "test"}
	for _, a := range []struct {
		id, kind, ownerKind, owner string
		primary                    bool
		versions                   int
		reads                      map[int]seedRead
	}{
		{projectDoc, "doc", "project", "ZZTOP", false, 10,
			map[int]seedRead{10: {Number: 10, Representation: "markdown", Mime: "text/markdown", Bytes: 900, Source: "row", Served: true}}},
		{jsonDoc, "doc", "project", "ZZTOP", false, 3, nil},
		{image, "image", "issue", "ZZTOP-418", false, 1, nil},
		{gone, "doc", "project", "ZZTOP", false, 9, nil},
		// A text target a v2 list's include=text form named (captureListedDocuments): the census
		// reads no version of it, its newest neither.
		{textTarget, "doc", "issue", "ZZTOP-418", false, 5, nil},
		{spec, "doc", "issue", "ZZTOP-419", true, 3, nil},
		{refused, "doc", "project", "ZZTOP", false, 2, nil},
	} {
		known := census.know(censusArtifactRow{ID: a.id, Kind: a.kind, OwnerKind: a.ownerKind, Owner: a.owner, Primary: a.primary,
			Versions: a.versions, Newest: a.versions, Bytes: int64(a.versions) * 1000}, "test")
		maps.Copy(known.reads, a.reads)
		group.ids = append(group.ids, a.id)
	}
	census.lines = append(census.lines, group)
	ph := &placeholders{Issues: map[string]string{"ZZTOP-418": "PRJA-1", "ZZTOP-419": "PRJA-2"}, Projects: map[string]string{"ZZTOP": "PRJA"},
		Sessions: map[string]string{}, Artifacts: map[string]artifactPlaceholder{
			projectDoc: {Name: "doc-1", Filename: "doc-1.md"}, jsonDoc: {Name: "doc-2", Filename: "doc-2.md"},
			image: {Name: "file-3", Filename: "file-3.png"}, gone: {Name: "doc-4", Filename: "doc-4.md"},
			textTarget: {Name: "doc-5", Filename: "doc-5.md"}, spec: {Name: "doc-6", Filename: "doc-6.md"},
			refused: {Name: "doc-7", Filename: "doc-7.md"}}}
	variant := func(name, route, kind string, status int, targets ...readTarget) workloadVariant {
		v := workloadVariant{Name: name, Route: route, Path: route, TargetKind: kind, ExpectedStatus: status}
		for _, target := range targets {
			v.Weights = append(v.Weights, targetWeight{Target: target, Weight: 1})
		}
		return v
	}
	const projectVersion = "/api/v1/projects/{key}/artifacts/{slug}/versions/{number}"
	projectRef := func(ref, spelling string, number int) readTarget {
		return readTarget{OwnerKind: "project", Owner: "PRJA", Ref: ref, Spelling: spelling, Number: number}
	}
	variants := []workloadVariant{
		variant("v1-project-artifact-version", projectVersion, targetOwnerRef, http.StatusOK,
			projectRef("doc-1", "slug", 4), projectRef("doc-1", "slug", 10), projectRef("doc-99", "slug", 2), projectRef("doc-4.md", "filename", 9)),
		variant("v1-project-artifact-version-miss", projectVersion, targetOwnerRef, http.StatusNotFound, projectRef("doc-1", "slug", 7)),
		variant("v1-project-artifact", "/api/v1/projects/{key}/artifacts/{slug}", targetOwnerRef, http.StatusOK, projectRef("doc-1", "slug", 0)),
		variant("v2-artifact-version", "/api/v2/artifacts/{id}/versions/{number}", targetArtifact, http.StatusOK,
			readTarget{Artifact: "doc-1", Number: 4}, readTarget{Artifact: "doc-2", Number: 2}, readTarget{Artifact: "doc-5", Number: 2},
			readTarget{Artifact: "doc-5", Number: 5}, readTarget{Artifact: "doc-5", Number: 6}, readTarget{Artifact: "doc-6", Number: 3}),
		variant("v1-artifact-version", "/api/v1/artifacts/{id}/versions/{number}", targetArtifact, http.StatusOK, readTarget{Artifact: "file-3", Number: 1}),
	}
	writes := writesFile{
		Documents: []writesDocument{{Artifact: "doc-5", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 5, Bytes: 100}}},
		Coverage:  []writesCoverage{{Issue: "PRJA-2", Requirements: []writesRequirement{{Checks: 1, TextBytes: 20}}}},
	}
	c := &captureRun{base: srv.URL, token: "token", client: srv.Client(), pace: time.NewTicker(time.Millisecond), ph: ph, skipped: map[string]int{}}
	defer c.pace.Stop()
	ctx := context.Background()

	captured, err := c.captureUnreadVersions(ctx, newCaptureNames(ph, census), variants, &writes)
	if err != nil {
		t.Fatal(err)
	}
	wantReads := map[string]int{version(projectDoc, 4): 1, version(jsonDoc, 2): 1, version(textTarget, 2): 1, version(image, 1): 1, version(gone, 9): 1}
	if captured != 4 || c.reads != 5 || !maps.Equal(reads, wantReads) {
		t.Fatalf("the capture recorded %d versions in %d reads of production, %v; want 4 in the reads %v", captured, c.reads, reads, wantReads)
	}
	blocks, err := documentStructure(markdown)
	if err != nil {
		t.Fatal(err)
	}
	wantVersions := []writesVersion{
		{Artifact: "doc-1", OwnerKind: "project", Owner: "PRJA", Number: 4, Bytes: len(markdown), Blocks: blocks},
		{Artifact: "doc-5", OwnerKind: "issue", Owner: "PRJA-1", Number: 2, Bytes: len(markdown), Blocks: blocks},
	}
	wantFiles := []writesFileVersion{
		{Artifact: "doc-2", OwnerKind: "project", Owner: "PRJA", Number: 2, Bytes: int64(len(jsonBody)), Mime: "application/json", GzipBytes: gzipLength([]byte(jsonBody))},
		{Artifact: "file-3", OwnerKind: "issue", Owner: "PRJA-1", Number: 1, Bytes: int64(len(pngBody)), Mime: "image/png"},
	}
	if !reflect.DeepEqual(writes.Versions, wantVersions) || !reflect.DeepEqual(writes.Files, wantFiles) {
		t.Errorf("writes.json records the versions %+v and the files %+v; want %+v and %+v", writes.Versions, writes.Files, wantVersions, wantFiles)
	}
	for why, want := range map[string]int{
		"a version a version route of the workload targets that resolves to no artifact of the census":                                                      1,
		"a version a version route of the workload targets that production answers 404 (gone)":                                                              1,
		"a version a version route of the workload targets at or past the newest version the writes upload (a text target's or a coverage target's spec's)": 3,
	} {
		if c.skipped[why] != want {
			t.Errorf("the capture left out %d of %q, want %d", c.skipped[why], why, want)
		}
	}
	t.Logf("negative control, the versions left out unread or counted: %v", c.skipped)
	raw, err := json.Marshal(writes)
	if err != nil {
		t.Fatal(err)
	}
	for _, production := range []string{"roduction", "ZZTOP", "pixels", projectDoc, jsonDoc, image, textTarget} {
		if strings.Contains(string(raw), production) {
			t.Errorf("writes.json holds production's %q:\n%s", production, raw)
		}
	}

	// The shapes of the census take each recorded version as a served read of its artifact.
	shapes, _ := buildShapes(census, ph)
	adjustments, err := markTextTargets(shapes, writes)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]seedRead{}
	for ref, a := range shapeArtifacts(shapes) {
		got[ref.name] = a.Reads
	}
	census10 := census.artifacts[projectDoc].reads[10]
	wantShapeReads := map[string][]seedRead{
		"doc-1": {{Number: 4, Representation: "markdown", Mime: "text/markdown", Bytes: int64(len(markdown)), Source: "row", Served: true}, census10},
		"doc-2": {{Number: 2, Representation: "bytes", Mime: "application/json", Bytes: int64(len(jsonBody)), Source: "object", Served: true,
			GzipBytes: gzipLength([]byte(jsonBody))}},
		"file-3": {{Number: 1, Representation: "bytes", Mime: "image/png", Bytes: int64(len(pngBody)), Source: "object", Served: true}},
		"doc-4":  nil,
		"doc-5":  {{Number: 2, Representation: "markdown", Mime: "text/markdown", Bytes: int64(len(markdown)), Source: "row", Served: true}},
		"doc-6":  nil,
		"doc-7":  nil,
	}
	if !reflect.DeepEqual(got, wantShapeReads) {
		t.Errorf("the shapes read %+v; want %+v", got, wantShapeReads)
	}
	// file-3's one version is read now, so its bytes are that version's.
	if want := map[string]int{"bytes not the sum of every version read": 1}; !maps.Equal(adjustments, want) {
		t.Errorf("the shapes of the capture are adjusted %v, want %v", adjustments, want)
	}

	refusing := &captureRun{base: srv.URL, token: "token", client: srv.Client(), pace: time.NewTicker(time.Millisecond), ph: ph, skipped: map[string]int{}}
	defer refusing.pace.Stop()
	_, err = refusing.captureUnreadVersions(ctx, newCaptureNames(ph, census), []workloadVariant{
		variant("v2-artifact-version", "/api/v2/artifacts/{id}/versions/{number}", targetArtifact, http.StatusOK, readTarget{Artifact: "doc-7", Number: 1}),
	}, &writesFile{})
	if err == nil || !strings.Contains(err.Error(), "doc-7") || strings.Contains(err.Error(), refused) {
		t.Fatalf("the capture of a version production answers 500 = %v, want a failure naming doc-7 and not its id", err)
	}
	t.Logf("negative control, a version production answers 500: %v", err)
}

// TestTheCaptureMarksATextTargetPastTheCensusMoved holds captureDocument to the moved mark of
// dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394: a text target whose
// production text read answers a version past the census's newest still seeds the census's newest
// version (Matches "newest", Number 4), sets Moved true in writes.json and counts it; its
// negative control, a text target still at the census's newest, leaves Moved false and omitted
// from writes.json.
func TestTheCaptureMarksATextTargetPastTheCensusMoved(t *testing.T) {
	t.Parallel()
	const (
		moved = "11111111-2222-4333-8444-555555555551"
		same  = "11111111-2222-4333-8444-555555555552"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/artifacts/" + moved + "/versions/4", "/api/v1/artifacts/" + same + "/versions/4":
			fmt.Fprint(w, `{"markdown":"Census version four.\n"}`)
		case "/api/v1/artifacts/" + moved + "/text":
			fmt.Fprint(w, `{"markdown":"Production version five, written after the census.\n","unsettled":false,"version":5}`)
		case "/api/v1/artifacts/" + same + "/text":
			fmt.Fprint(w, `{"markdown":"Census version four.\n","unsettled":false,"version":4}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &captureRun{base: srv.URL, token: "token", client: srv.Client(), pace: time.NewTicker(time.Millisecond),
		ph: &placeholders{}, skipped: map[string]int{}}
	defer c.pace.Stop()
	ctx := context.Background()

	gotMoved, err := c.captureDocument(ctx, moved, "doc-1", "issue", "PRJA-1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if !gotMoved.Moved || gotMoved.Newest.Number != 4 || gotMoved.Live.Matches != "newest" {
		t.Fatalf("moved text target captured %+v, want Moved=true, Newest.Number=4, Live.Matches=newest", gotMoved)
	}
	if c.skipped["a text target production wrote a version past the census's newest of (taken as its newest, marked moved)"] != 1 {
		t.Errorf("skipped = %v, want 1 text target past the census's newest", c.skipped)
	}
	rawMoved, err := json.Marshal(gotMoved)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMoved), `"moved":true`) {
		t.Errorf("marshaled moved document lacks moved:true: %s", rawMoved)
	}

	gotSame, err := c.captureDocument(ctx, same, "doc-2", "issue", "PRJA-1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if gotSame.Moved {
		t.Fatalf("negative control: unmoved text target captured Moved=true: %+v", gotSame)
	}
	rawSame, err := json.Marshal(gotSame)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawSame), `"moved"`) {
		t.Errorf("negative control: unmoved document marshaled moved field: %s", rawSame)
	}
	t.Logf("negative control (unmoved text target at census newest 4): Moved=%t json=%s", gotSame.Moved, rawSame)
}
