package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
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
// map, so one target read twice is read once. Every name the shapes give is a placeholder of the
// map or one of the shapes' own (SRC, route-<n>, session-<n>). Its negative controls are the same
// shapes with one artifact taken out and with one count changed, each named.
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
// from its issue's shape; a served JSON file version takes its gzip size; and a document it
// writes at a newest other than the shape's is refused, as is one no shape holds.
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
}
