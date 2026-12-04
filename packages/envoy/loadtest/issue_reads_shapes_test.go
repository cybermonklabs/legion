package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const censusSample = "testdata/issue-reads/census-sample.jsonl"

// convertSample is the shapes, the census and the map of the census files.
func convertSample(t *testing.T, files ...string) ([]seedShape, *shapesCensus, *placeholders) {
	t.Helper()
	census, placeholderCensus, err := readShapesCensus(files)
	if err != nil {
		t.Fatal(err)
	}
	ph := newPlaceholders(placeholderCensus)
	shapes, _ := buildShapes(census, ph)
	return shapes, census, ph
}

// censusMismatches is a line for each count of the census the shapes do not hold: each issue line
// a shape of its placeholder, holding the line's asks in each state, own comments, children,
// blocked issues, claim and route, and its artifacts and their versions; and each artifact the
// census names one by one in exactly one shape, under its placeholder, with each version an
// artifact line reads served at its size.
func censusMismatches(census *shapesCensus, shapes []seedShape, ph *placeholders) []string {
	var lines []string
	byKey := map[string]seedShape{}
	held := map[string]int{}
	reads := map[string]seedArtifact{}
	for _, shape := range shapes {
		if shape.Key != "" {
			byKey[shape.Key] = shape
		}
		for _, a := range shape.Artifacts {
			held[a.Name]++
			reads[a.Name] = a
		}
	}
	for _, line := range census.issues {
		key := ph.Issues[line.Key]
		shape, ok := byKey[key]
		if !ok {
			lines = append(lines, fmt.Sprintf("issue %s (%s): no shape", line.Key, key))
			continue
		}
		versions := 0
		for _, a := range shape.Artifacts {
			versions += a.Versions
		}
		for _, count := range []struct {
			name      string
			got, want int
		}{
			{"open asks", shape.OpenAsks, line.Asks.Open},
			{"answered asks", shape.AnsweredAsks, line.Asks.Answered},
			{"resolved asks", shape.ResolvedAsks, line.Asks.Resolved},
			{"own comments", shape.OwnComments, line.Comments},
			{"children", shape.Children, line.Children},
			{"blocked issues", shape.BlockedIssues, line.Blocks},
			{"artifacts", len(shape.Artifacts), line.Documents.Count + line.Files.Count + line.Images.Count},
			{"versions", versions, line.Documents.Versions + line.Files.Versions + line.Images.Versions},
			{"claimed", boolCount(shape.Claim != nil), boolCount(line.Claim == "session" || line.Claim == "person")},
			{"routed", boolCount(shape.Route != ""), boolCount(line.Routed)},
		} {
			if count.got != count.want {
				lines = append(lines, fmt.Sprintf("issue %s: %s %d, and the census %d", key, count.name, count.got, count.want))
			}
		}
	}
	for _, id := range census.order {
		name := ph.Artifacts[id].Name
		if held[name] != 1 {
			lines = append(lines, fmt.Sprintf("artifact %s: in %d shapes", name, held[name]))
			continue
		}
		a := reads[name]
		for number, r := range census.artifacts[id].reads {
			at := slices.IndexFunc(a.Reads, func(read seedRead) bool { return read.Number == number })
			if at < 0 || a.Reads[at].Bytes != r.Bytes || a.Reads[at].Served != r.Served {
				lines = append(lines, fmt.Sprintf("artifact %s: version %d is not read at %d bytes, served %v", name, number, r.Bytes, r.Served))
			}
		}
	}
	return lines
}

func boolCount(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TestTheShapesHoldTheCensusCounts converts census-sample.jsonl, a census of placeholders in the
// census's own form, and holds the shapes to it (censusMismatches): every issue line's counts and
// artifacts, every artifact one by one with its reads, none twice. The census read as two files,
// each holding lines the other holds (a target named in both), gives the same shapes and the same
// map, so one target read twice is read once; and two census files that read other versions of one
// target, an artifact id and an owner and a slug, give a census that answers every version either
// read. A read by id of an artifact only a reference's line resolved answers that artifact with the
// versions the reference's line read, and an id no line resolved is not held. Every name the shapes
// give is a placeholder of the map or one of the shapes' own (SRC, route-<n>, session-<n>). Its
// negative controls are the same shapes with one artifact taken out and with one count changed,
// each named.
func TestTheShapesHoldTheCensusCounts(t *testing.T) {
	t.Parallel()
	shapes, census, ph := convertSample(t, censusSample)
	if mismatches := censusMismatches(census, shapes, ph); len(mismatches) > 0 {
		t.Fatalf("the shapes of %s differ from it:\n%s", censusSample, strings.Join(mismatches, "\n"))
	}
	if len(census.issues) == 0 || len(census.order) == 0 {
		t.Fatalf("%s holds %d issue lines and %d artifacts; the test reads none", censusSample, len(census.issues), len(census.order))
	}
	split := splitCensus(t, censusSample)
	twice, _, phTwice := convertSample(t, split...)
	if !reflect.DeepEqual(stripSources(twice), stripSources(shapes)) || !reflect.DeepEqual(phTwice.Issues, ph.Issues) ||
		!reflect.DeepEqual(phTwice.Artifacts, ph.Artifacts) {
		t.Errorf("the census read as two files that share lines gives other shapes or another map than the census read once")
	}
	// A later census reads versions written after the first: version 4, which the first read as
	// missing, and not version 2, which the first read.
	const laterID = "00000000-0000-4000-8000-000000000024"
	laterLine := func(target, by string, reads ...string) string {
		return `{"part":"artifact","target":` + target + `,"resolved_by":"` + by + `","miss":null,"artifact":{"id":"` + laterID +
			`","kind":"doc","slug":"doc-24","newest":4,"filename":"doc-24.md","versions":4,"owner_kind":"project","owner_key":"PRJC"},` +
			`"version_reads":[` + strings.Join(reads, ",") + `]}`
	}
	versionRead := func(number int, exists bool) string {
		return fmt.Sprintf(`{"number":%d,"exists":%t,"representation":"markdown","mime":"text/markdown","bytes":700,"source":"row"}`, number, exists)
	}
	laterDirectory := t.TempDir()
	var laterFiles []string
	for index, reads := range [][]string{{versionRead(2, true), versionRead(4, false)}, {versionRead(4, true)}} {
		path := filepath.Join(laterDirectory, fmt.Sprintf("census-%d.jsonl", index+1))
		text := laterLine(`{"id":"`+laterID+`"}`, "id", reads...) + "\n" +
			laterLine(`{"owner_kind":"project","owner":"PRJC","ref":"doc-24"}`, "slug", reads...) + "\n"
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		laterFiles = append(laterFiles, path)
	}
	_, laterCensus, err := readShapesCensus(laterFiles)
	if err != nil {
		t.Fatal(err)
	}
	for target, answer := range map[string]censusAnswer{
		"the artifact id":        laterCensus.ids[laterID],
		"the owner and the slug": laterCensus.refs[ownerRef{"project", "PRJC", "doc-24"}],
	} {
		if want := map[int]bool{2: true, 4: true}; !maps.Equal(answer.versions, want) {
			t.Errorf("two census files that read other versions of %s answer its versions %v, want %v: every version either read", target, answer.versions, want)
		}
	}
	// Only a reference's line resolves the artifact: a newest-window read by its id finds it.
	refOnly := filepath.Join(laterDirectory, "census-ref-only.jsonl")
	if err := os.WriteFile(refOnly, []byte(laterLine(`{"owner_kind":"project","owner":"PRJC","ref":"doc-24"}`, "slug", versionRead(3, true))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, refOnlyCensus, err := readShapesCensus([]string{refOnly})
	if err != nil {
		t.Fatal(err)
	}
	if answer, held := refOnlyCensus.idAnswer(laterID); !held || answer.id != laterID || !maps.Equal(answer.versions, map[int]bool{3: true}) {
		t.Errorf("a read by id of an artifact a reference's line resolved answers held %v, %+v; want the artifact %s with version 3", held, answer, laterID)
	}
	if _, held := refOnlyCensus.idAnswer("00000000-0000-4000-8000-000000000999"); held {
		t.Errorf("a read by id of an artifact no line resolved is held; want it refused")
	}
	names := map[string]bool{"SRC": true}
	for _, values := range []map[string]string{ph.Issues, ph.Projects, ph.Sessions} {
		for _, placeholder := range values {
			names[placeholder] = true
		}
	}
	for _, a := range ph.Artifacts {
		names[a.Name] = true
	}
	for _, shape := range shapes {
		for _, name := range []string{shape.Key, shape.SourcesProject} {
			if name != "" && !names[name] {
				t.Errorf("the shapes name %s, no placeholder of the map", name)
			}
		}
		for _, a := range shape.Artifacts {
			if a.Owner != "" && !names[a.Owner] {
				t.Errorf("artifact %s's owner %s is no placeholder of the map", a.Name, a.Owner)
			}
			if !strings.HasPrefix(a.Name, "doc-") && !strings.HasPrefix(a.Name, "file-") {
				t.Errorf("artifact %s's name is no placeholder", a.Name)
			}
		}
	}

	withoutOne := cloneShapes(t, shapes)
	for s := range withoutOne {
		if len(withoutOne[s].Artifacts) > 0 {
			withoutOne[s].Artifacts = withoutOne[s].Artifacts[1:]
			break
		}
	}
	if mismatches := censusMismatches(census, withoutOne, ph); len(mismatches) == 0 {
		t.Errorf("shapes with an artifact taken out hold the census, so the check cannot tell a lost artifact")
	}
	changed := cloneShapes(t, shapes)
	for s := range changed {
		if changed[s].Key != "" {
			changed[s].AnsweredAsks++
			break
		}
	}
	if mismatches := censusMismatches(census, changed, ph); len(mismatches) != 1 || !strings.Contains(mismatches[0], "answered asks") {
		t.Errorf("shapes with one issue's answered asks changed are named %q; want the one line of its answered asks", mismatches)
	}
}

// splitCensus writes the census's lines into two files, the first holding its first two thirds and
// the second its last two thirds, so every line of the middle third is in both.
func splitCensus(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	third := len(lines) / 3
	directory := t.TempDir()
	files := []string{filepath.Join(directory, "one.jsonl"), filepath.Join(directory, "two.jsonl")}
	for index, part := range [][]string{lines[:2*third], lines[third:]} {
		if err := os.WriteFile(files[index], []byte(strings.Join(part, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// stripSources is shapes without the line each names as its source, which names its file.
func stripSources(shapes []seedShape) []seedShape {
	out := slices.Clone(shapes)
	for index := range out {
		out[index].Source = ""
	}
	return out
}

func cloneShapes(t *testing.T, shapes []seedShape) []seedShape {
	t.Helper()
	raw, err := json.Marshal(shapes)
	if err != nil {
		t.Fatal(err)
	}
	var out []seedShape
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestTheTextTargetsMarkTheDocumentsTheWritesUpload holds markTextTargets to writes.json: a
// document it writes the newest of is a text target, and its ask blocks take that many open asks
// from its issue's shape; a served JSON file version takes its gzip size; an empty document
// (production's content-free create) is no text target, so the SQL seed writes its one version;
// and a document it writes at a newest other than the shape's is refused, as is one no shape holds.
func TestTheTextTargetsMarkTheDocumentsTheWritesUpload(t *testing.T) {
	t.Parallel()
	shapes := []seedShape{{Key: "PRJA-1", OpenAsks: 2, Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 5, Bytes: 500},
		{Name: "file-2", Filename: "file-2.json", Kind: "file", Versions: 1, Bytes: 40,
			Reads: []seedRead{{Number: 1, Representation: "bytes", Mime: "application/json", Bytes: 40, Source: "object", Served: true}}},
	}}}
	writes := writesFile{
		Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 5, Bytes: 100,
			Blocks: []writesBlock{{Type: "paragraph", Bytes: 50}, {Type: "ask", Bytes: 50}}}}},
		Files: []writesFileVersion{{Artifact: "file-2", OwnerKind: "issue", Owner: "PRJA-1", Number: 1, Bytes: 40, GzipBytes: 30}},
	}
	marked := cloneShapes(t, shapes)
	if _, err := markTextTargets(marked, writes); err != nil {
		t.Fatal(err)
	}
	if !marked[0].Artifacts[0].TextTarget || marked[0].OpenAsks != 1 || marked[0].Artifacts[1].Reads[0].GzipBytes != 30 {
		t.Errorf("marked = %+v; want doc-1 a text target, one open ask fewer and file-2's gzip size 30", marked[0])
	}
	empty := cloneShapes(t, shapes)
	emptyWrites := writesFile{Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 5}}}}
	if _, err := markTextTargets(empty, emptyWrites); err != nil || empty[0].Artifacts[0].TextTarget {
		t.Errorf("an empty document marked %v, %v; want no text target and no error", empty[0].Artifacts[0].TextTarget, err)
	}
	for _, refused := range []struct {
		why    string
		change func(*writesFile)
	}{
		{"a newest other than the shape's", func(w *writesFile) { w.Documents[0].Newest.Number = 4 }},
		{"a document no shape holds", func(w *writesFile) { w.Documents[0].Artifact = "doc-9" }},
	} {
		raw, _ := json.Marshal(writes)
		var changed writesFile
		_ = json.Unmarshal(raw, &changed)
		refused.change(&changed)
		if _, err := markTextTargets(cloneShapes(t, shapes), changed); err == nil {
			t.Errorf("writes.json naming %s is taken", refused.why)
		}
	}
}

// TestTheWritesTextHoldsTheRecordedStructure holds structuredMarkdown to the structure and the
// size it is given: for a structure of each block type the capture records, the text it makes
// renders, as an upload of a document stores it, to the size exactly, and reads back
// (documentStructure) as blocks of those types in that order with those rows. Its control is a
// size too small for the blocks, which it refuses rather than answering a text of another size.
func TestTheWritesTextHoldsTheRecordedStructure(t *testing.T) {
	t.Parallel()
	blocks := []writesBlock{
		{Type: "heading", Bytes: 40},
		{Type: "paragraph", Bytes: 900},
		{Type: "bullet_list", Bytes: 300, Rows: 5},
		{Type: "table", Bytes: 400, Rows: 4},
		{Type: "code_block", Bytes: 200},
		{Type: "blockquote", Bytes: 120},
		{Type: "requirement", Bytes: 150},
		{Type: "paragraph", Bytes: 600},
	}
	for _, size := range []int{2710, 3200, 9000} {
		text, err := structuredMarkdown("PRJA-1/doc-1", size, blocks, typedIDs("t"))
		if err != nil {
			t.Fatalf("structuredMarkdown of %d bytes: %v", size, err)
		}
		if len(text) != size {
			t.Errorf("structuredMarkdown of %d bytes renders %d", size, len(text))
		}
		read, err := documentStructure(text)
		if err != nil {
			t.Fatal(err)
		}
		if len(read) != len(blocks) {
			t.Fatalf("the text of %d bytes reads back as %d blocks, want %d: %+v", size, len(read), len(blocks), read)
		}
		for index, block := range read {
			if block.Type != blocks[index].Type || block.Rows != blocks[index].Rows {
				t.Errorf("block %d of the text of %d bytes reads back as %s of %d rows, want %s of %d", index, size,
					block.Type, block.Rows, blocks[index].Type, blocks[index].Rows)
			}
		}
	}
	if text, err := structuredMarkdown("PRJA-1/doc-1", 100, blocks, typedIDs("t")); err == nil {
		t.Errorf("structuredMarkdown of 100 bytes for blocks of 2,710 answers %d bytes and no error", len(text))
	}
	// A document of many check blocks: the stored rendering writes each check's when="before_merge",
	// 21 bytes no block's own size holds, so the sizing takes them from each block, not from the
	// largest alone (production's document of 142 checks overshot its largest block).
	checks := []writesBlock{{Type: "heading", Bytes: 16}}
	size := 16
	for index := range 142 {
		checks = append(checks, writesBlock{Type: "check", Bytes: 900 + index%7*100})
		size += 900 + index%7*100
	}
	if text, err := structuredMarkdown("PRJA-1/doc-2", size, checks, typedIDs("t")); err != nil || len(text) != size {
		t.Errorf("structuredMarkdown of 142 checks in %d bytes = %d bytes, %v; want that size exactly", size, len(text), err)
	}
	// An empty document (production's version 1 of a document made from its name alone) is the
	// empty text.
	if text, err := structuredMarkdown("PRJA-1/doc-3", 0, nil, typedIDs("t")); err != nil || text != "" {
		t.Errorf("structuredMarkdown of an empty document = %q, %v; want the empty text", text, err)
	}
}

// TestAnUploadWithNoVersionToHoldReadsNothingBack holds the writes' upload to reading a version
// back only where it has one to hold: the plan document writeCoverage uploads as plan.md, which
// the server stores at the slug plan-md, an address its name does not give, is uploaded with no
// version to hold and reads nothing back. Its control is an upload with a version to hold, which
// reads it back: the pool's address answers nothing, so that read fails.
func TestAnUploadWithNoVersionToHoldReadsNothingBack(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues/PRJA-1/artifacts" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	// The pool dials nothing until it is used, so only a read back reaches the address.
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w := &issueReadsWriter{api: newAPI(srv.URL, "token", 1), pool: pool}
	if err := w.upload(context.Background(), artifactRef{"issue", "PRJA-1", "plan.md"}, "The plan.\n", 0); err != nil {
		t.Errorf("the upload of plan.md with no version to hold = %v, want it done without a read back", err)
	}
	if err := w.upload(context.Background(), artifactRef{"issue", "PRJA-1", "doc-1"}, "The spec.\n", 4); err == nil {
		t.Errorf("the upload of doc-1 with version 4 to hold read no version back")
	}
}

// TestTheReadbackCountsEveryArtifactTheWritesAdded holds the read-back's count of an issue's
// artifacts to the shapes' and to every artifact the writes added to the issue (a coverage
// target's two serving documents and its plan): an issue that answers that many is no difference,
// and its control, one that answers one fewer, is named by its artifacts.
func TestTheReadbackCountsEveryArtifactTheWritesAdded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		answered    int
		differences int
	}{{4, 0}, {3, 1}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/issues/PRJA-1":
				fmt.Fprintf(w, `{"key":"PRJA-1","comment_count":0,"artifacts":[%s],"children":[],"blocks":[]}`,
					strings.TrimSuffix(strings.Repeat("{},", row.answered), ","))
			case "/api/v1/issues/PRJA-1/asks":
				fmt.Fprint(w, `[]`)
			default:
				http.NotFound(w, r)
			}
		}))
		r := &readbackRun{api: newAPI(srv.URL, "token", 1),
			shapes: []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 1}}}},
			targets: issueReadsTargets{Artifacts: map[string]seededArtifact{
				"doc-1":                  {OwnerKind: "issue", Owner: "PRJA-1"},
				"coverage-checks-prja-1": {OwnerKind: "issue", Owner: "PRJA-1"},
				"coverage-plan-prja-1":   {OwnerKind: "issue", Owner: "PRJA-1"},
				"plan-md":                {OwnerKind: "issue", Owner: "PRJA-1"},
			}},
		}
		err := r.checkIssues(context.Background())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(r.differences) != row.differences || (row.differences > 0 && !strings.Contains(r.differences[0], ".artifacts")) {
			t.Errorf("PRJA-1 answering %d artifacts, its shape's one and the writes' three, reads back as %q; want %d differences of its artifacts",
				row.answered, r.differences, row.differences)
		}
	}
}
