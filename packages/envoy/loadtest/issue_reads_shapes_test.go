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

// TestTheShapesCarryTheCensusFacts converts census-sample.jsonl, whose lines carry the census's
// facts (the facts contract, dispatch://INFRA-7290/artifact/facts-contract-md, §2 and §3) on two
// issue lines, a project's page, two sessions' pages
// and four artifact lines beside lines that carry none, and holds the shapes to them. Each issue
// line's facts reach its shape, each actor of the census's signature (actorSignature of it) and the
// claim's actor named by the shape's claim holder; a line without facts gives a shape without.
// Each artifact takes its census row's facts, else those its issue line gives of it, each actor of
// the census's signature, less the versions its reads name with their own facts: each authors
// group's and mime group's versions and each count are the shape's and those reads' together, and
// each read carries its own facts. A made artifact takes the facts the issue line gives of an
// artifact no known one took, and a project page's member its role. The census with every fact
// taken out builds the same shapes, the facts aside, and the same adjustments: the facts move
// nothing else, and the sample's facts need no adjustment.
func TestTheShapesCarryTheCensusFacts(t *testing.T) {
	t.Parallel()
	shapes, census, ph, adjustments := buildSample(t, censusSample)
	byKey, byName := map[string]seedShape{}, map[string]seedArtifact{}
	for _, shape := range shapes {
		byKey[shape.Key] = shape
		for _, a := range shape.Artifacts {
			byName[a.Name] = a
		}
	}
	entries, withFacts := map[string]*censusArtifactFacts{}, 0
	for _, line := range census.issues {
		shape := byKey[ph.Issues[line.Key]]
		switch {
		case line.Facts == nil && shape.Facts != nil:
			t.Errorf("issue %s: a line without facts gives the shape facts %+v", line.Key, shape.Facts)
		case line.Facts == nil:
		case shape.Facts == nil:
			t.Errorf("issue %s: the shape carries none of the line's facts", line.Key)
		default:
			withFacts++
			for _, e := range line.Facts.Artifacts {
				entries[e.ID] = e.Facts
			}
			want := *line.Facts
			want.Artifacts = nil
			if got := issueFactsSignatures(*shape.Facts); !reflect.DeepEqual(got, want) {
				t.Errorf("issue %s: the shape's facts, each actor its signature, are\n%+v\nwant the line's, less its artifacts,\n%+v", line.Key, got, want)
			}
			if claim := shape.Facts.Claim; claim != nil && (shape.Claim == nil || claim.Actor["id"] != shape.Claim.Holder) {
				t.Errorf("issue %s: the claim's actor %v is not the shape's claim holder %+v", line.Key, claim.Actor, shape.Claim)
			}
		}
	}
	netted := 0
	for _, id := range census.order {
		known := census.artifacts[id]
		facts := known.row.Facts
		if facts == nil {
			facts = entries[id]
		}
		mismatches, reads := artifactFactsMismatches(known, facts, byName[ph.Artifacts[id].Name])
		for _, m := range mismatches {
			t.Errorf("artifact %s: %s", ph.Artifacts[id].Name, m)
		}
		netted += reads
	}
	if withFacts < 2 || netted == 0 {
		t.Fatalf("%s holds %d issue lines with facts and %d version reads with their own; the test reads too few", censusSample, withFacts, netted)
	}

	// Without the artifact line of PRJA-1's document, the issue's counts make it, and it takes the
	// facts the issue line gives of that document, which no known artifact took.
	const documentID = "00000000-0000-4000-8000-000000000002"
	made, madeCensus, madePh, madeAdjustments := buildSample(t, rewriteCensus(t, censusSample, func(line map[string]any) bool {
		a, _ := line["artifact"].(map[string]any)
		return line["part"] != "artifact" || a == nil || a["id"] != documentID
	}))
	var entry *censusArtifactFacts
	for _, e := range madeCensus.issues[0].Facts.Artifacts {
		if e.ID == documentID {
			entry = e.Facts
		}
	}
	for _, shape := range made {
		if shape.Key != madePh.Issues["PRJA-1"] {
			continue
		}
		if len(shape.Artifacts) != 1 || !shape.Artifacts[0].Primary || shape.Artifacts[0].Facts == nil || entry == nil ||
			!reflect.DeepEqual(artifactFactsSignatures(*shape.Artifacts[0].Facts), *entry) {
			t.Errorf("PRJA-1 with its document made holds %+v; want one made primary document of the facts its line gives of %s, %+v", shape.Artifacts, documentID, entry)
		}
	}
	if !maps.Equal(madeAdjustments, adjustments) {
		t.Errorf("the census without the document's line is adjusted %v; want %v, the made document taking the facts left", madeAdjustments, adjustments)
	}

	// A project page's member that is an issue's document gives the shape its role.
	member := filepath.Join(t.TempDir(), "member.jsonl")
	if err := os.WriteFile(member, []byte(`{"part":"project","project":"PRJD","found":true,"members":[{"id":"00000000-0000-4000-8000-000000000099",`+
		`"kind":"doc","role":"plan","slug":"doc-99","filename":"doc-99.md","versions":1,"newest":1,"owner_kind":"issue","owner_key":"PRJD-1",`+
		`"version_bytes_total":10,"facts":{"created_by":null,"authors":[{"n":1,"sig":[]}],"summaries":0,"markdown_mimes":0,"named":0,"mimes":[],`+
		`"approval":{"reviews":0,"latest":null,"request":null}}}]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if paged, _, _, _ := buildSample(t, member); len(paged) != 1 || len(paged[0].Artifacts) != 1 || paged[0].Artifacts[0].Role != "plan" || paged[0].Artifacts[0].Facts == nil {
		t.Errorf("a project page's plan document gives the shapes %+v; want one artifact of role plan with its facts", paged)
	}

	bare, _, barePh, bareAdjustments := buildSample(t, rewriteCensus(t, censusSample, func(line map[string]any) bool {
		delete(line, "facts")
		if a, ok := line["artifact"].(map[string]any); ok {
			delete(a, "facts")
		}
		for _, m := range asObjects(line["members"]) {
			delete(m, "facts")
			if line["part"] == "project" {
				delete(m, "role")
			}
		}
		for _, r := range asObjects(line["version_reads"]) {
			for _, fact := range []string{"authors", "summary", "named", "stored_mime"} {
				delete(r, fact)
			}
		}
		return true
	}))
	for s := range shapes {
		shapes[s].Facts = nil
		for a := range shapes[s].Artifacts {
			shapes[s].Artifacts[a].Facts = nil
			for r := range shapes[s].Artifacts[a].Reads {
				read := &shapes[s].Artifacts[a].Reads[r]
				read.Authors, read.Summary, read.Named, read.StoredMime = nil, nil, nil, nil
			}
		}
	}
	if !reflect.DeepEqual(stripSources(bare), stripSources(shapes)) || !maps.Equal(barePh.Issues, ph.Issues) || !reflect.DeepEqual(barePh.Artifacts, ph.Artifacts) {
		t.Errorf("the census without its facts gives other shapes or another map than the census with them, its facts aside")
	}
	if !maps.Equal(bareAdjustments, adjustments) {
		t.Errorf("the census with its facts is adjusted %v, and without them %v: the facts need adjustments of their own", adjustments, bareAdjustments)
	}
}

// PRJG-41's spec has one version; control-scores has 145. The primary spec takes the first made
// slot, but must not take the first largest_versions count too. Files and images also take their
// own author-group counts. When those counts exceed the issue total, the builder preserves the
// total and records the adjustment.
func TestAMadeArtifactHoldsTheVersionsOfItsFacts(t *testing.T) {
	t.Parallel()
	entries := []struct {
		id, kind, role string
		primary        bool
		groups         []int
	}{
		{id: "00000000-0000-4000-8000-000000004101", kind: "doc", groups: []int{144, 1}},
		{id: "00000000-0000-4000-8000-000000004102", kind: "doc", primary: true, groups: []int{1}},
		{id: "00000000-0000-4000-8000-000000004103", kind: "doc", role: "plan", groups: []int{1}},
		{id: "00000000-0000-4000-8000-000000004104", kind: "file", groups: []int{4}},
		{id: "00000000-0000-4000-8000-000000004105", kind: "file", groups: []int{1}},
		{id: "00000000-0000-4000-8000-000000004106", kind: "image", groups: []int{6}},
		{id: "00000000-0000-4000-8000-000000004107", kind: "image", groups: []int{1}},
	}
	var artifacts []string
	for _, e := range entries {
		role := "null"
		if e.role != "" {
			role = fmt.Sprintf("%q", e.role)
		}
		var groups []string
		for _, n := range e.groups {
			groups = append(groups, fmt.Sprintf(`{"n":%d,"sig":[]}`, n))
		}
		artifacts = append(artifacts, fmt.Sprintf(`{"id":%q,"kind":%q,"primary":%t,"role":%s,"facts":{"created_by":null,"authors":[%s],`+
			`"summaries":0,"markdown_mimes":0,"named":0,"mimes":[],"approval":null}}`, e.id, e.kind, e.primary, role, strings.Join(groups, ",")))
	}
	for _, run := range []struct {
		documentVersions int
		wantVersions     []int
		adjustments      map[string]int
		ungrouped        bool
	}{
		{147, []int{145, 1, 1, 4, 1, 6, 1}, map[string]int{}, false},
		{147, []int{145, 1, 1, 4, 1, 6, 1}, map[string]int{}, true},
		{100, []int{99, 1, 0, 4, 1, 6, 1}, map[string]int{"versions the issue's facts group of its made artifacts above those its counts leave": 1}, false},
	} {
		path := filepath.Join(t.TempDir(), "census.jsonl")
		facts := strings.Join(artifacts, ",")
		if run.ungrouped {
			facts = strings.ReplaceAll(facts, `"authors":[{"n":1,"sig":[]}]`, `"authors":null`)
		}
		line := fmt.Sprintf(`{"part":"issue","key":"PRJG-41","found":true,`+
			`"documents":{"count":3,"versions":%d,"markdown_versions":%[1]d,"mean_markdown_version_bytes":100},`+
			`"files":{"count":2,"versions":5,"mean_version_bytes":10},"images":{"count":2,"versions":7,"mean_version_bytes":10},"largest_versions":[145,1,1],`+
			`"facts":{"status":"todo","advances":{"tuples":0,"live":0},"ancestors":[],"children":[],"asks":[],"artifacts":[%s]}}`,
			run.documentVersions, facts)
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		shapes, _, ph, adjustments := buildSample(t, path)
		if len(shapes) != 1 {
			t.Fatalf("PRJG-41's line gives %d shapes, want 1", len(shapes))
		}
		byName := map[string]seedArtifact{}
		for _, a := range shapes[0].Artifacts {
			byName[a.Name] = a
		}
		for index, e := range entries {
			want := run.wantVersions[index]
			if a := byName[ph.Artifacts[e.id].Name]; a.Versions != want || a.Primary != e.primary || a.Role != e.role {
				t.Errorf("of %d documents' versions, the made %s of %s holds %d versions, primary %t, role %q; want %d versions, primary %t, role %q",
					run.documentVersions, e.kind, e.id, a.Versions, a.Primary, a.Role, want, e.primary, e.role)
			}
		}
		totals := map[string]int{}
		for _, a := range shapes[0].Artifacts {
			totals[a.Kind] += a.Versions
		}
		if want := map[string]int{"doc": run.documentVersions, "file": 5, "image": 7}; !maps.Equal(totals, want) {
			t.Errorf("made artifacts hold versions %v, want the issue totals %v", totals, want)
		}
		if !maps.Equal(adjustments, run.adjustments) {
			t.Errorf("of %d documents' versions, the line is adjusted %v; want %v", run.documentVersions, adjustments, run.adjustments)
		}
	}
}

// PRJC-2's levels each have one live advance, but production answers two. The skeleton's union
// count must reach the shape file. A v1 read wins disagreements in either entry order. Other
// variants and shapes without facts supply no union count.
func TestTheSkeletonsAnswerTheIssuesAdvances(t *testing.T) {
	t.Parallel()
	shape := func(key string) seedShape {
		return seedShape{Key: key, Facts: &seedIssueFacts{issueFacts: issueFacts{Advances: advancesFacts{Tuples: 1, Live: 1},
			Ancestors: []ancestorFacts{{SameProject: true, Advances: advancesFacts{Tuples: 1, Live: 1}}}}}}
	}
	read := func(variant, query, issue string, advances int) skeletonEntry {
		elements := make([]string, advances)
		for index := range elements {
			elements[index] = fmt.Sprintf(`{"id":"priority-%d","inherited":%t}`, index+1, index > 0)
		}
		return skeletonEntry{Variant: variant, Query: query, TargetKind: targetIssue, Target: readTarget{Issue: issue},
			Skeleton: testSkeletonOf(t, `{"key":"`+issue+`","advances":[`+strings.Join(elements, ",")+`]}`, 0)}
	}
	for _, variant := range []string{"v1-issue-read", "v2-issue-read", "v2-boot-read", "v2-children-read"} {
		one := []seedShape{shape("PRJC-2")}
		answerAdvances(one, []skeletonEntry{read(variant, "", "PRJC-2", 2)})
		if got := one[0].Facts.Advances.Answered; got != 2 {
			t.Errorf("%s supplies answered=%d, want 2", variant, got)
		}
	}
	shapes := []seedShape{shape("PRJA-2"), shape("PRJA-3"), shape("PRJA-4"), shape("PRJA-5"), {Key: "PRJA-6"}}
	answerAdvances(shapes, []skeletonEntry{
		read("v2-boot-read", "exclude=artifacts", "PRJA-2", 1),
		read("v1-issue-read", "as_of=2026-12-01T00:00:00Z", "PRJA-2", 1),
		read("v1-issue-read", "", "PRJA-2", 2),
		read("v2-children-read", "exclude=artifacts&include=children", "PRJA-2", 2),
		read("v1-issue-read", "", "PRJA-3", 3),
		read("v2-boot-read", "", "PRJA-3", 1),
		read("v2-issue-read", "", "PRJA-4", 0),
		read("v1-issue-summary", "", "PRJA-5", 2),
		read("v1-issue-read", "", "PRJA-6", 2),
	})
	for index, want := range []int{2, 3, 0, 0} {
		if got := shapes[index].Facts.Advances.Answered; got != want {
			t.Errorf("%s's facts.advances.answered is %d, want %d", shapes[index].Key, got, want)
		}
	}
	if shapes[4].Facts != nil {
		t.Errorf("PRJA-6, a shape with no facts, is given facts %+v", shapes[4].Facts)
	}
	for index, want := range map[int]bool{0: true, 3: false} {
		encoded, err := json.Marshal(shapes[index])
		if err != nil {
			t.Fatal(err)
		}
		if held := strings.Contains(string(encoded), `"advances":{"tuples":1,"live":1,"answered":2}`); held != want ||
			!want && strings.Contains(string(encoded), `"answered":`) {
			t.Errorf("%s's shape file holds %s; want it to hold answered 2: %t", shapes[index].Key, encoded, want)
		}
	}
	dir := t.TempDir()
	census, mapping, out, skeletons := filepath.Join(dir, "census.jsonl"), filepath.Join(dir, "map.json"), filepath.Join(dir, "shapes.json"), filepath.Join(dir, "skeletons.json")
	if err := os.WriteFile(census, []byte(`{"part":"issue","key":"PRJC-2","found":true,"facts":{"advances":{"tuples":1,"live":1},"ancestors":[{"same_project":true,"advances":{"tuples":1,"live":1}}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONOut(skeletons, skeletonsFile{Entries: []skeletonEntry{read("v1-issue-read", "", "PRJA-1", 2)}}, false); err != nil {
		t.Fatal(err)
	}
	for _, withSkeletons := range []bool{false, true} {
		args := []string{"-census", census, "-map-out", mapping, "-shapes-out", out}
		want := 0
		if withSkeletons {
			args, want = append(args, "-skeletons", skeletons), 2
		}
		if err := runIssueReadsShapes(args); err != nil {
			t.Fatal(err)
		}
		var got []seedShape
		if err := readJSONFile(out, &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Facts == nil || got[0].Facts.Advances.Answered != want {
			t.Errorf("-skeletons supplied: %t, output: %+v; want answered=%d", withSkeletons, got, want)
		}
	}
}

// buildSample is the shapes, the census, the map and the adjustments of the census files.
func buildSample(t *testing.T, files ...string) ([]seedShape, *shapesCensus, *placeholders, map[string]int) {
	t.Helper()
	census, placeholderCensus, err := readShapesCensus(files)
	if err != nil {
		t.Fatal(err)
	}
	ph := newPlaceholders(placeholderCensus)
	shapes, adjustments := buildShapes(census, ph)
	return shapes, census, ph, adjustments
}

// rewriteCensus writes the census's lines, each decoded, changed by change and kept where it
// answers true, into a file of its own.
func rewriteCensus(t *testing.T, path string, change func(map[string]any) bool) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for line := range strings.SplitSeq(strings.TrimSpace(string(text)), "\n") {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatal(err)
		}
		if !change(decoded) {
			continue
		}
		encoded, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, encoded...), '\n')
	}
	rewritten := filepath.Join(t.TempDir(), "census.jsonl")
	if err := os.WriteFile(rewritten, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return rewritten
}

// asObjects is the objects of a decoded JSON array.
func asObjects(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// artifactFactsMismatches is a line for each way the shape's artifact a does not carry facts, the
// census's facts of the known artifact: its actors of their signatures, its groups and counts the
// shape's and those of the reads with their own facts together, each such read its own facts, and
// no other read any; with the count of those reads.
func artifactFactsMismatches(known *knownArtifact, facts *censusArtifactFacts, a seedArtifact) ([]string, int) {
	switch {
	case facts == nil && a.Facts == nil:
		return nil, 0
	case facts == nil || a.Facts == nil:
		return []string{fmt.Sprintf("the shape's facts %+v, and the census's %+v", a.Facts, facts)}, 0
	}
	var lines []string
	shape := artifactFactsSignatures(*a.Facts)
	if !reflect.DeepEqual(shape.CreatedBy, facts.CreatedBy) || !reflect.DeepEqual(shape.Approval, facts.Approval) {
		lines = append(lines, fmt.Sprintf("its creator and approval, each actor its signature, are %v and %+v; want %v and %+v",
			shape.CreatedBy, shape.Approval, facts.CreatedBy, facts.Approval))
	}
	key := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	counts := func(f censusArtifactFacts) map[string]int {
		n := map[string]int{"summaries": f.Summaries, "named": f.Named, "markdown mimes": f.MarkdownMimes}
		for _, g := range f.Authors {
			n["authors "+key(g.Sig)] += g.N
		}
		for _, g := range f.Mimes {
			n["mime "+key(g.Mime)] += g.N
		}
		return n
	}
	got, want := counts(shape), counts(*facts)
	netted := 0
	for _, r := range a.Reads {
		own, held := known.readFacts[r.Number]
		if !held {
			if r.Authors != nil || r.Summary != nil || r.Named != nil || r.StoredMime != nil {
				lines = append(lines, fmt.Sprintf("version %d, which the census read without its own facts, carries some", r.Number))
			}
			continue
		}
		netted++
		if r.Authors == nil || r.Summary == nil || r.Named == nil || !reflect.DeepEqual(authorsSignatureOf(*r.Authors), own.authors) ||
			*r.Summary != own.summary || *r.Named != own.named || key(r.StoredMime) != key(own.storedMime) {
			lines = append(lines, fmt.Sprintf("version %d does not carry its own facts %+v", r.Number, own))
		}
		got["authors "+key(own.authors)]++
		got["summaries"] += boolCount(own.summary)
		got["named"] += boolCount(own.named)
		got["markdown mimes"] += boolCount(r.Representation == "markdown" && own.storedMime != nil)
		if r.Representation == "bytes" {
			got["mime "+key(own.storedMime)]++
		}
	}
	if !maps.Equal(got, want) {
		lines = append(lines, fmt.Sprintf("its versions by fact, the shape's and its reads' together, are %v; want the census's %v", got, want))
	}
	return lines, netted
}

// issueFactsSignatures is a shape's issue facts with each actor its signature: the facts of the
// census line it was made of, less their artifacts.
func issueFactsSignatures(f seedIssueFacts) censusIssueFacts {
	c := censusIssueFacts{issueFacts: f.issueFacts, CreatedBy: actorSignature(f.CreatedBy),
		Children: make([]censusChildGroup, 0, len(f.Children)), Asks: make([]censusAskGroup, 0, len(f.Asks))}
	if f.Claim != nil {
		c.Claim = &censusClaim{Actor: actorSignature(f.Claim.Actor), Holder: f.Claim.Holder}
	}
	for _, g := range f.Children {
		c.Children = append(c.Children, censusChildGroup{childGroupFacts: g.childGroupFacts, Claim: actorSignature(g.Claim)})
	}
	for _, g := range f.Asks {
		c.Asks = append(c.Asks, censusAskGroup{askGroupFacts: g.askGroupFacts, Author: actorSignature(g.Author), LastReply: actorSignature(g.LastReply)})
	}
	return c
}

// artifactFactsSignatures is a shape's artifact facts with each actor its signature.
func artifactFactsSignatures(f seedArtifactFacts) censusArtifactFacts {
	c := censusArtifactFacts{CreatedBy: actorSignature(f.CreatedBy), versionFacts: f.versionFacts,
		Authors: make([]censusAuthorsGroup, 0, len(f.Authors))}
	for _, g := range f.Authors {
		c.Authors = append(c.Authors, censusAuthorsGroup{N: g.N, Sig: authorsSignatureOf(g.Authors)})
	}
	if a := f.Approval; a != nil {
		c.Approval = &censusApproval{Reviews: a.Reviews}
		if a.Latest != nil {
			c.Approval.Latest = &censusReview{reviewFacts: a.Latest.reviewFacts, Actor: actorSignature(a.Latest.Actor)}
		}
		if a.Request != nil {
			c.Approval.Request = &censusApprovalRequest{approvalRequestFacts: a.Request.approvalRequestFacts, Author: actorSignature(a.Request.Author)}
		}
	}
	return c
}

// splitCensus writes the census's lines into two files, the first holding its first two thirds and
// the second its last two thirds, so every line of the middle third is in both.
func splitCensus(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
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

// TestEachSessionFileVersionIsServed holds the shapes to a session page's members: the census
// reads every version of a session's file, and the run reads each through the session's version
// route, so each version whose bytes are in a row or an object within the store's 25 MiB is a
// served read, which the seed writes the bytes of (a row with no object answers 500). Its negative
// controls are a version whose bytes are nowhere and one past the store's size, which are not
// served, and need no adjustment.
func TestEachSessionFileVersionIsServed(t *testing.T) {
	t.Parallel()
	census := filepath.Join(t.TempDir(), "census.jsonl")
	line := `{"part":"session","session":"session-1","members":[{"id":"00000000-0000-4000-8000-000000000031","kind":"file","slug":"file-31",
		"filename":"file-31.json","created_at":"2026-11-26T10:00:00+00:00","versions":[
		{"number":1,"representation":"bytes","mime":"application/json","bytes":40,"source":"object"},
		{"number":2,"representation":"bytes","mime":"application/json","bytes":50,"source":"row"},
		{"number":3,"representation":"bytes","mime":"application/json","bytes":60,"source":"none"},
		{"number":4,"representation":"bytes","mime":"application/json","bytes":26214401,"source":"object"}]}]}`
	if err := os.WriteFile(census, []byte(strings.Join(strings.Fields(line), "")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	read, placeholderCensus, err := readShapesCensus([]string{census})
	if err != nil {
		t.Fatal(err)
	}
	shapes, adjustments := buildShapes(read, newPlaceholders(placeholderCensus))
	if len(shapes) != 1 || len(shapes[0].Artifacts) != 1 {
		t.Fatalf("the session's page makes the shapes %+v, want one of its one file", shapes)
	}
	served := map[int]bool{}
	for _, r := range shapes[0].Artifacts[0].Reads {
		served[r.Number] = r.Served
	}
	if want := map[int]bool{1: true, 2: true, 3: false, 4: false}; !maps.Equal(served, want) {
		t.Errorf("the session file's versions are served %v, want %v", served, want)
	}
	t.Logf("negative control, a version whose bytes are nowhere (3) and one past the store (4): served %v and %v", served[3], served[4])
	if len(adjustments) > 0 {
		t.Errorf("the session's page needs the adjustments %v, want none", adjustments)
	}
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
	if _, err := markTextTargets(marked, writes, newPlaceholders(nil)); err != nil {
		t.Fatal(err)
	}
	if !marked[0].Artifacts[0].TextTarget || marked[0].OpenAsks != 1 || marked[0].Artifacts[1].Reads[0].GzipBytes != 30 {
		t.Errorf("marked = %+v; want doc-1 a text target, one open ask fewer and file-2's gzip size 30", marked[0])
	}
	empty := cloneShapes(t, shapes)
	emptyWrites := writesFile{Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 5}}}}
	if _, err := markTextTargets(empty, emptyWrites, newPlaceholders(nil)); err != nil || empty[0].Artifacts[0].TextTarget {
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
		if _, err := markTextTargets(cloneShapes(t, shapes), changed, newPlaceholders(nil)); err == nil {
			t.Errorf("writes.json naming %s is taken", refused.why)
		}
	}
}

// TestTheCapturedVersionsAreServedReadsOfTheirArtifacts holds markTextTargets to the versions
// writes.json records that no read of the census names, the versions the workload's version
// routes target that the census never read (captureUnreadVersions): each is a served read of its
// artifact at its captured size and representation, a Markdown one in its row as text/markdown and
// a file version of its media type and gzip size where the artifact's other versions are (the
// file store where none is), within the artifact's history as knownArtifact places a census read:
// a version past the newest raises the newest and the count, and bytes past the artifact's raise
// its bytes, each adjusted; a version below a text target's or a coverage target's spec's newest
// is taken. A version the census read keeps its read, and a JSON one takes its gzip size. Its
// negative controls are refused, each named: a version at and past a text target's newest, one
// at a coverage target's spec's newest, one of an artifact no shape holds, and a file version no
// read names that gives no media type.
func TestTheCapturedVersionsAreServedReadsOfTheirArtifacts(t *testing.T) {
	t.Parallel()
	census10 := seedRead{Number: 10, Representation: "markdown", Mime: "text/markdown", Bytes: 900, Source: "row", Served: true}
	census2 := seedRead{Number: 2, Representation: "bytes", Mime: "application/json", Bytes: 60, Source: "row", Served: true}
	shapes := []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 10, Bytes: 10000, Reads: []seedRead{census10}},
		{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Primary: true, Versions: 3, Bytes: 3000},
		{Name: "file-3", Filename: "file-3.json", Kind: "file", Versions: 2, Bytes: 100, Mime: "application/json", Source: "row", Reads: []seedRead{census2}},
		{Name: "doc-4", Filename: "doc-4.md", Kind: "doc", Versions: 5, Bytes: 500},
	}}}
	blocks := []writesBlock{{Type: "heading", Bytes: 20}, {Type: "paragraph", Bytes: 2980}}
	writes := writesFile{
		Documents: []writesDocument{{Artifact: "doc-4", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 5, Bytes: 100}}},
		Coverage:  []writesCoverage{{Issue: "PRJA-1", Requirements: []writesRequirement{{Checks: 1, TextBytes: 20}}}},
		Versions: []writesVersion{
			{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Number: 4, Bytes: 3000, Blocks: blocks},
			{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Number: 10, Bytes: 900, Blocks: blocks},
			{Artifact: "doc-4", OwnerKind: "issue", Owner: "PRJA-1", Number: 2, Bytes: 120, Blocks: blocks},
		},
		Files: []writesFileVersion{
			{Artifact: "file-3", OwnerKind: "issue", Owner: "PRJA-1", Number: 2, Bytes: 60, Mime: "application/json", GzipBytes: 30},
			{Artifact: "file-3", OwnerKind: "issue", Owner: "PRJA-1", Number: 4, Bytes: 80, Mime: "application/json", GzipBytes: 40},
			{Artifact: "doc-2", OwnerKind: "issue", Owner: "PRJA-1", Number: 1, Bytes: 7000, Mime: "application/pdf"},
		},
	}
	marked := cloneShapes(t, shapes)
	adjustments, err := markTextTargets(marked, writes, newPlaceholders(nil))
	if err != nil {
		t.Fatal(err)
	}
	census2.GzipBytes = 30
	want := []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 10, Bytes: 10000, Reads: []seedRead{
			{Number: 4, Representation: "markdown", Mime: "text/markdown", Bytes: 3000, Source: "row", Served: true}, census10}},
		{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Primary: true, Versions: 3, Bytes: 7000, Mime: "application/pdf", Source: "object",
			TextTarget: true, Reads: []seedRead{{Number: 1, Representation: "bytes", Mime: "application/pdf", Bytes: 7000, Source: "object", Served: true}}},
		{Name: "file-3", Filename: "file-3.json", Kind: "file", Versions: 4, Bytes: 140, Mime: "application/json", Source: "row", Reads: []seedRead{
			census2, {Number: 4, Representation: "bytes", Mime: "application/json", Bytes: 80, Source: "row", Served: true, GzipBytes: 40}}},
		{Name: "doc-4", Filename: "doc-4.md", Kind: "doc", Versions: 5, Bytes: 500, TextTarget: true, Reads: []seedRead{
			{Number: 2, Representation: "markdown", Mime: "text/markdown", Bytes: 120, Source: "row", Served: true}}},
	}
	if !reflect.DeepEqual(marked[0].Artifacts, want) {
		t.Errorf("the shape's artifacts are\n%+v\nwant\n%+v", marked[0].Artifacts, want)
	}
	if wantAdjusted := map[string]int{"a read above the newest version": 1, "bytes below the versions read": 2}; !maps.Equal(adjustments, wantAdjusted) {
		t.Errorf("adjusted %v, want %v", adjustments, wantAdjusted)
	}
	for _, refused := range []struct {
		why    string
		change func(*writesFile)
	}{
		{"a version at a text target's newest", func(w *writesFile) {
			w.Versions = append(w.Versions, writesVersion{Artifact: "doc-4", OwnerKind: "issue", Owner: "PRJA-1", Number: 5, Bytes: 100})
		}},
		{"a version past a text target's newest", func(w *writesFile) {
			w.Files = append(w.Files, writesFileVersion{Artifact: "doc-4", OwnerKind: "issue", Owner: "PRJA-1", Number: 6, Bytes: 100, Mime: "application/pdf"})
		}},
		{"a version at a coverage target's spec's newest", func(w *writesFile) {
			w.Versions = append(w.Versions, writesVersion{Artifact: "doc-2", OwnerKind: "issue", Owner: "PRJA-1", Number: 3, Bytes: 100})
		}},
		{"a version of an artifact no shape holds", func(w *writesFile) {
			w.Versions = append(w.Versions, writesVersion{Artifact: "doc-9", OwnerKind: "issue", Owner: "PRJA-1", Number: 1, Bytes: 100})
		}},
		{"a file version no read names, of no media type", func(w *writesFile) {
			w.Files = append(w.Files, writesFileVersion{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Number: 3, Bytes: 100})
		}},
	} {
		raw, _ := json.Marshal(writes)
		var changed writesFile
		_ = json.Unmarshal(raw, &changed)
		refused.change(&changed)
		_, err := markTextTargets(cloneShapes(t, shapes), changed, newPlaceholders(nil))
		if err == nil {
			t.Errorf("writes.json naming %s is taken", refused.why)
			continue
		}
		t.Logf("negative control, %s: %v", refused.why, err)
	}
}

// ownFactsOf is a read's own facts as writes.json gives them, its authors their signature; ok is
// false for a read with none.
func ownFactsOf(r seedRead) (writesVersionFacts, bool) {
	if !r.ownFacts() || r.Summary == nil || r.Named == nil {
		return writesVersionFacts{}, false
	}
	f := writesVersionFacts{Summary: *r.Summary, Named: *r.Named, StoredMime: r.StoredMime}
	if r.Authors != nil {
		f.Authors = authorsSignatureOf(*r.Authors)
	}
	return f, true
}

// groupsOf is an artifact's authors groups as counts by their signature, each signature its JSON.
func groupsOf(t *testing.T, f *seedArtifactFacts) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, g := range f.Authors {
		raw, err := json.Marshal(authorsSignatureOf(g.Authors))
		if err != nil {
			t.Fatal(err)
		}
		out[string(raw)] += g.N
	}
	return out
}

// TestTheCapturedVersionsTakeTheirOwnFacts holds markTextTargets to the own facts writes.json
// records of a version the census never read (captureUnreadVersions; the facts contract,
// dispatch://INFRA-7290/artifact/facts-contract-md §5, Versions): the served read the shapes make
// of it carries them, its authors materialised of their signature, and they are taken out of its
// artifact's facts as a census read's are, its authors out of the group of their signature, its
// summary and name out of the counts, and a file's mime out of the group of its mime; so the writes'
// dealing (plannedAuthors, plannedSummary) gives the version its own facts and the others the
// groups left. Its negative controls: a version whose authors' signature no group holds keeps its
// facts, the groups unchanged, and one of an artifact whose census gives no facts takes none, each
// an adjustment.
func TestTheCapturedVersionsTakeTheirOwnFacts(t *testing.T) {
	t.Parallel()
	session := signature{"kind": "session", "id": "string"}
	user := signature{"kind": "user", "id": "string"}
	agent := signature{"kind": "session", "id": "string", "origin": map[string]any{"host": "string"}}
	ph := newPlaceholders(nil)
	next := func() int { return ph.next("actor") }
	group := func(n int, s ...signature) seedAuthorsGroup {
		return seedAuthorsGroup{N: n, Authors: materialiseAuthors(authorsSignature(s), next)}
	}
	jsonMime := "application/json"
	shapes := []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 5, Bytes: 500,
			Facts: &seedArtifactFacts{Authors: []seedAuthorsGroup{group(3, session), group(2, user)}, versionFacts: versionFacts{Summaries: 4, Named: 4}}},
		{Name: "file-2", Filename: "file-2.json", Kind: "file", Versions: 2, Bytes: 100, Mime: jsonMime, Source: "object",
			Facts: &seedArtifactFacts{Authors: []seedAuthorsGroup{group(2, agent)}, versionFacts: versionFacts{Mimes: []mimeGroup{{N: 2, Mime: &jsonMime}}}}},
		{Name: "doc-3", Filename: "doc-3.md", Kind: "doc", Versions: 2, Bytes: 200},
	}}}
	userNamed := writesVersionFacts{Authors: authorsSignature{user}, Named: true}
	agentSummarised := writesVersionFacts{Authors: authorsSignature{agent}, Summary: true, Named: true}
	fileFacts := writesVersionFacts{Authors: authorsSignature{agent}, StoredMime: &jsonMime}
	writes := writesFile{
		Versions: []writesVersion{
			{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Number: 2, Bytes: 100, Facts: &userNamed},
			{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Number: 3, Bytes: 100, Facts: &agentSummarised},
			{Artifact: "doc-3", OwnerKind: "issue", Owner: "PRJA-1", Number: 1, Bytes: 100, Facts: &writesVersionFacts{Authors: authorsSignature{session}, Summary: true}},
		},
		Files: []writesFileVersion{{Artifact: "file-2", OwnerKind: "issue", Owner: "PRJA-1", Number: 1, Bytes: 50, Mime: jsonMime, Facts: &fileFacts}},
	}
	marked := cloneShapes(t, shapes)
	adjustments, err := markTextTargets(marked, writes, ph)
	if err != nil {
		t.Fatal(err)
	}
	doc, file, bare := marked[0].Artifacts[0], marked[0].Artifacts[1], marked[0].Artifacts[2]
	for _, want := range []struct {
		a     seedArtifact
		at    int
		facts writesVersionFacts
	}{{doc, 0, userNamed}, {doc, 1, agentSummarised}, {file, 0, fileFacts}} {
		r := want.a.Reads[want.at]
		if got, ok := ownFactsOf(r); !ok || !r.Served || !reflect.DeepEqual(got, want.facts) {
			t.Errorf("%s's read of version %d carries the own facts %+v (%t), served %t; want %+v, served", want.a.Name, r.Number, got, ok, r.Served, want.facts)
		}
	}
	userJSON, sessionJSON, agentJSON := `[{"id":"string","kind":"user"}]`, `[{"id":"string","kind":"session"}]`, `[{"id":"string","kind":"session","origin":{"host":"string"}}]`
	if got, want := groupsOf(t, doc.Facts), map[string]int{sessionJSON: 3, userJSON: 1}; !maps.Equal(got, want) || doc.Facts.Summaries != 3 || doc.Facts.Named != 2 {
		t.Errorf("doc-1's facts are the groups %v, %d summaries and %d named; want %v, 3 and 2", got, doc.Facts.Summaries, doc.Facts.Named, want)
	}
	if got, want := groupsOf(t, file.Facts), map[string]int{agentJSON: 1}; !maps.Equal(got, want) || len(file.Facts.Mimes) != 1 || file.Facts.Mimes[0].N != 1 {
		t.Errorf("file-2's facts are the groups %v and the mimes %+v; want %v and one of json", got, file.Facts.Mimes, want)
	}
	if authors, planned := plannedAuthors(doc, 2); !planned || !reflect.DeepEqual(authorsSignatureOf(authors), authorsSignature{user}) {
		t.Errorf("the writes plan version 2 of doc-1 the authors %v; want its own, a user", authors)
	}
	if authors, planned := plannedAuthors(doc, 4); !planned || !reflect.DeepEqual(authorsSignatureOf(authors), authorsSignature{session}) {
		t.Errorf("the writes plan version 4 of doc-1 the authors %v; want the first group's, a session", authors)
	}
	if summary, named, planned := plannedSummary(doc, 2); !planned || summary != nil || !named {
		t.Errorf("the writes plan version 2 of doc-1 the summary %v and the name %t; want none and the name, its own", summary, named)
	}
	if _, ok := ownFactsOf(bare.Reads[0]); ok {
		t.Errorf("doc-3, whose census gives no facts, reads %+v; want no own facts", bare.Reads[0])
	}
	want := map[string]int{"a read's authors in no authors group of its artifact's facts": 1,
		"a version's own facts the capture read, of an artifact whose census gives no facts (left out)": 1}
	if !maps.Equal(adjustments, want) {
		t.Errorf("adjusted %v, want %v", adjustments, want)
	}
	t.Logf("negative controls, a signature no group holds and an artifact without facts: %v", adjustments)
}

// TestTheListedVersionsTakeTheirOwnFacts holds markTextTargets to the own facts production's v2
// version list answered of each version it listed (listed_versions, captureListedVersions): a
// version no read names takes a read the seed does not serve, of the representation and the size
// the seed would give it (unreadVersion: a document's Markdown in its row, an equal share of the
// bytes the reads leave, the remainder to the lowest numbers), carrying them; and they are taken out
// of its artifact's facts as a census read's are, so the dealing gives the versions no read names
// the groups left. Its negative controls: a version whose read has own facts keeps them; a version
// past the artifact's newest, a text target's newest that no read names (the writes upload it, at a
// size of their own), and an artifact whose census gives no facts take no read, each of those
// three an adjustment.
func TestTheListedVersionsTakeTheirOwnFacts(t *testing.T) {
	t.Parallel()
	session := signature{"kind": "session", "id": "string"}
	user := signature{"kind": "user", "id": "string"}
	ph := newPlaceholders(nil)
	next := func() int { return ph.next("actor") }
	group := func(n int, s ...signature) seedAuthorsGroup {
		return seedAuthorsGroup{N: n, Authors: materialiseAuthors(authorsSignature(s), next)}
	}
	yes := true
	ownAuthors := materialiseAuthors(authorsSignature{session}, next)
	census4 := seedRead{Number: 4, Representation: "markdown", Mime: "text/markdown", Bytes: 100, Source: "row", Served: true,
		Authors: &ownAuthors, Summary: &yes, Named: &yes}
	shapes := []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{
		{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Versions: 4, Bytes: 401, Reads: []seedRead{census4},
			Facts: &seedArtifactFacts{Authors: []seedAuthorsGroup{group(2, session), group(1, session, user)}, versionFacts: versionFacts{Summaries: 2, Named: 2}}},
		{Name: "file-2", Filename: "file-2.bin", Kind: "file", Versions: 1, Bytes: 10},
		{Name: "doc-3", Filename: "doc-3.md", Kind: "doc", Versions: 2, Bytes: 200,
			Facts: &seedArtifactFacts{Authors: []seedAuthorsGroup{group(2, session)}, versionFacts: versionFacts{Summaries: 2, Named: 2}}},
	}}}
	pair := writesVersionFacts{Authors: authorsSignature{session, user}}
	summarised := writesVersionFacts{Authors: authorsSignature{session}, Summary: true, Named: true}
	listed := func(artifact string, number int, f writesVersionFacts) writesListedVersion {
		return writesListedVersion{Artifact: artifact, OwnerKind: "issue", Owner: "PRJA-1", Number: number, Facts: f}
	}
	writes := writesFile{
		Documents: []writesDocument{{Artifact: "doc-3", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 2, Bytes: 50}}},
		Listed: []writesListedVersion{
			listed("doc-1", 2, pair), listed("doc-1", 3, summarised), listed("doc-1", 4, writesVersionFacts{Authors: authorsSignature{user}}),
			listed("doc-1", 5, summarised), listed("file-2", 1, summarised), listed("doc-3", 1, summarised), listed("doc-3", 2, summarised),
		}}
	marked := cloneShapes(t, shapes)
	adjustments, err := markTextTargets(marked, writes, ph)
	if err != nil {
		t.Fatal(err)
	}
	doc := marked[0].Artifacts[0]
	if len(doc.Reads) != 3 {
		t.Fatalf("doc-1 reads %+v; want versions 2, 3 and 4", doc.Reads)
	}
	census4Facts, _ := ownFactsOf(census4)
	var read int64
	for at, want := range []struct {
		number int
		bytes  int64
		served bool
		facts  writesVersionFacts
	}{{2, 100, false, pair}, {3, 100, false, summarised}, {4, 100, true, census4Facts}} {
		r := doc.Reads[at]
		read += r.Bytes
		got, ok := ownFactsOf(r)
		if r.Number != want.number || r.Bytes != want.bytes || r.Served != want.served || r.Representation != "markdown" || r.Source != "row" ||
			!ok || !reflect.DeepEqual(got, want.facts) {
			t.Errorf("doc-1's read %d is %+v with the own facts %+v; want version %d of %d bytes, served %t, in its row, with %+v",
				at, r, got, want.number, want.bytes, want.served, want.facts)
		}
	}
	if doc.Bytes-read != 101 {
		t.Errorf("doc-1 leaves its unread version %d bytes; want 101, the share and the remainder the seed gave it", doc.Bytes-read)
	}
	sessionJSON := `[{"id":"string","kind":"session"}]`
	if got, want := groupsOf(t, doc.Facts), map[string]int{sessionJSON: 1}; !maps.Equal(got, want) || doc.Facts.Summaries != 1 || doc.Facts.Named != 1 {
		t.Errorf("doc-1's facts are the groups %v, %d summaries and %d named; want %v, 1 and 1", got, doc.Facts.Summaries, doc.Facts.Named, want)
	}
	if authors, planned := plannedAuthors(doc, 1); !planned || !reflect.DeepEqual(authorsSignatureOf(authors), authorsSignature{session}) {
		t.Errorf("the writes plan version 1 of doc-1 the authors %v; want the group left, a session", authors)
	}
	if summary, _, planned := plannedSummary(doc, 1); !planned || summary == nil {
		t.Errorf("the writes plan version 1 of doc-1 no summary; want the one the facts leave")
	}
	if file := marked[0].Artifacts[1]; len(file.Reads) != 0 {
		t.Errorf("file-2, whose census gives no facts, reads %+v; want none", file.Reads)
	}
	if text := marked[0].Artifacts[2]; !text.TextTarget || len(text.Reads) != 1 || text.Reads[0].Number != 1 || text.Reads[0].Bytes != 100 {
		t.Errorf("doc-3, a text target, reads %+v; want version 1 alone, of 100 bytes, its newest the writes upload", text.Reads)
	}
	want := map[string]int{"a listed version outside its artifact's history (production wrote it after the census)": 1,
		"a version's own facts the capture read, of an artifact whose census gives no facts (left out)": 1,
		"a listed version the writes upload that no read names (left to the groups)":                    1}
	if !maps.Equal(adjustments, want) {
		t.Errorf("adjusted %v, want %v", adjustments, want)
	}
	t.Logf("negative controls, a version past the newest, an artifact without facts and a text target's newest: %v", adjustments)
}

// TestTheUploadedAskBlocksTakeTheBlockAsksOfTheirState holds markTextTargets, for an issue shape
// with facts, to the asks the writes' upload of a document makes again (the facts contract, §4):
// one ask of each ask block of the uploaded document, in the state writes.json captured of the ask
// block at its place, leaves the shape's block ask groups and its count of that state, and the
// other groups stay. An older writes.json, which captured no asks, counts each ask block open; an
// ask block no block group of its state holds, and captured asks that are not one for each ask
// block, are adjustments.
func TestTheUploadedAskBlocksTakeTheBlockAsksOfTheirState(t *testing.T) {
	t.Parallel()
	group := func(n int, state string, block bool) seedAskGroup {
		return seedAskGroup{askGroupFacts: askGroupFacts{N: n, State: state, Kind: "question", Block: block}}
	}
	shape := seedShape{Key: "PRJA-1", OpenAsks: 3, AnsweredAsks: 2, ResolvedAsks: 1,
		Facts: &seedIssueFacts{Asks: []seedAskGroup{group(2, "open", true), group(1, "open", false), group(1, "answered", true),
			group(1, "answered", false), group(1, "resolved", true)}},
		Artifacts: []seedArtifact{{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 5, Bytes: 500}}}
	asks := func(states ...string) []writesAsk {
		out := []writesAsk{}
		for _, state := range states {
			out = append(out, writesAsk{State: state})
		}
		return out
	}
	for _, row := range []struct {
		name                     string
		asks                     []writesAsk
		groups                   []string
		open, answered, resolved int
		adjusted                 int
		adjustment               string
	}{
		{"each ask block's captured state", asks("open", "answered", "resolved"),
			[]string{"1 open block", "1 open", "1 answered"}, 2, 1, 0, 0, ""},
		{"an older writes.json, every ask block open", nil,
			[]string{"1 open", "1 answered block", "1 answered", "1 resolved block"}, 1, 2, 1, 1, "beyond the issue's block asks"},
		{"fewer captured asks than ask blocks", asks("answered"),
			[]string{"1 open", "1 answered", "1 resolved block"}, 1, 1, 1, 1, "not one for each of its ask blocks"},
	} {
		shapes := cloneShapes(t, []seedShape{shape})
		writes := writesFile{Documents: []writesDocument{{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Asks: row.asks,
			Newest: writesText{Number: 5, Bytes: 40, Blocks: []writesBlock{{Type: "ask", Bytes: 10}, {Type: "paragraph", Bytes: 10}, {Type: "ask", Bytes: 10}, {Type: "ask", Bytes: 10}}}}}}
		adjustments, err := markTextTargets(shapes, writes, newPlaceholders(nil))
		if err != nil {
			t.Fatal(err)
		}
		var groups []string
		for _, g := range shapes[0].Facts.Asks {
			groups = append(groups, strings.TrimSpace(fmt.Sprintf("%d %s %s", g.N, g.State, map[bool]string{true: "block"}[g.Block])))
		}
		got := shapes[0]
		adjusted := 0
		for kind, n := range adjustments {
			if !strings.Contains(kind, row.adjustment) {
				t.Errorf("%s: adjusted %q", row.name, kind)
			}
			adjusted += n
		}
		if !slices.Equal(groups, row.groups) || got.OpenAsks != row.open || got.AnsweredAsks != row.answered || got.ResolvedAsks != row.resolved || adjusted != row.adjusted {
			t.Errorf("%s: the shape keeps the ask groups %q and %d open, %d answered, %d resolved asks, %d adjusted; want %q and %d, %d, %d, %d",
				row.name, groups, got.OpenAsks, got.AnsweredAsks, got.ResolvedAsks, adjusted, row.groups, row.open, row.answered, row.resolved, row.adjusted)
		}
	}
}

// TestTheUploadedDocumentKeepsTheGroupEachAskBlockTook holds markTextTargets, for an issue shape
// with facts, to keeping on each uploaded document the census ask group each of its ask blocks
// took (block_asks), in block order, one ask of it, with its facts and its author and last reply
// actors, and null for a block that took none, for the writes: of doc-1's four ask blocks,
// captured open, resolved, answered and open, the first takes the open block group (an author
// with an origin, three options, multiple, high, edited, two replies), the second none (no
// resolved block group), the third one ask of the answered block group of two, and the fourth
// none (the open group's one ask is taken). The list goes into shapes.json as it is. Its negative
// control is doc-2, whose one ask block, captured resolved, takes no group: doc-2 keeps no list.
func TestTheUploadedDocumentKeepsTheGroupEachAskBlockTook(t *testing.T) {
	t.Parallel()
	author := materialiseActor(signature{"kind": "session", "id": "string", "origin": map[string]any{"host": "string", "cwd": "string"}}, 7)
	replier := materialiseActor(signature{"kind": "session", "id": "string"}, 8)
	turn := "agent"
	open := seedAskGroup{askGroupFacts: askGroupFacts{N: 1, State: "open", Kind: "question", Block: true, Options: 3, Multiple: true,
		Urgency: "high", Edited: true, Replies: 2, LastTurn: &turn}, Author: author, LastReply: replier}
	answered := seedAskGroup{askGroupFacts: askGroupFacts{N: 2, State: "answered", Kind: "question", Block: true, Options: 2, Urgency: "med"},
		Author: replier}
	resolved := seedAskGroup{askGroupFacts: askGroupFacts{N: 1, State: "resolved", Kind: "question"}, Author: replier}
	shapes := cloneShapes(t, []seedShape{{Key: "PRJA-1", OpenAsks: 1, AnsweredAsks: 2, ResolvedAsks: 1,
		Facts: &seedIssueFacts{Asks: []seedAskGroup{open, answered, resolved}},
		Artifacts: []seedArtifact{
			{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 5, Bytes: 500},
			{Name: "doc-2", Filename: "doc-2.md", Kind: "doc", Versions: 3, Bytes: 300},
		}}})
	ask, paragraph := writesBlock{Type: "ask", Bytes: 10}, writesBlock{Type: "paragraph", Bytes: 10}
	writes := writesFile{Documents: []writesDocument{
		{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Asks: []writesAsk{{State: "open"}, {State: "resolved"}, {State: "answered"}, {State: "open"}},
			Newest: writesText{Number: 5, Bytes: 50, Blocks: []writesBlock{ask, paragraph, ask, ask, ask}}},
		{Artifact: "doc-2", OwnerKind: "issue", Owner: "PRJA-1", Asks: []writesAsk{{State: "resolved"}},
			Newest: writesText{Number: 3, Bytes: 20, Blocks: []writesBlock{ask, paragraph}}},
	}}
	if _, err := markTextTargets(shapes, writes, newPlaceholders(nil)); err != nil {
		t.Fatal(err)
	}
	one := func(g seedAskGroup) *seedAskGroup {
		g.N = 1
		return &g
	}
	want := []*seedAskGroup{one(open), nil, one(answered), nil}
	got := cloneShapes(t, shapes)[0].Artifacts
	if !reflect.DeepEqual(got[0].BlockAsks, want) {
		gotJSON, _ := json.Marshal(got[0].BlockAsks)
		wantJSON, _ := json.Marshal(want)
		t.Errorf("doc-1 keeps the groups its ask blocks took as %s, want %s", gotJSON, wantJSON)
	}
	if got[1].BlockAsks != nil {
		t.Errorf("doc-2, whose ask block took no group, keeps the groups %+v, want none", got[1].BlockAsks)
	}
	t.Logf("negative control, doc-2, whose ask block took no group: block_asks %v", got[1].BlockAsks)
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
// version to hold, reads nothing back and is recorded as a document the writes added (targets.json's
// added) by the id and the slug its upload answered. Its controls: an upload with a version to
// hold reads it back, and the pool's address answers nothing, so that read fails; and an upload
// with no version to hold whose answer names no artifact is refused and recorded nowhere.
func TestAnUploadWithNoVersionToHoldReadsNothingBack(t *testing.T) {
	t.Parallel()
	const planID = "7a7a7a7a-0000-4000-8000-000000000001"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues/PRJA-1/artifacts" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusCreated)
		if body.Name == "plan.md" {
			_, _ = fmt.Fprintf(w, `{"artifact":{"id":%q,"slug":"plan-md","name":"plan.md"},"version":{"number":1}}`, planID)
			return
		}
		_, _ = fmt.Fprint(w, `{}`)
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
	err = w.upload(context.Background(), artifactRef{"issue", "PRJA-1", "notes.md"}, "The notes.\n", 0)
	if err == nil || !strings.Contains(err.Error(), "PRJA-1/notes.md") {
		t.Errorf("the upload of notes.md answered with no artifact = %v, want it refused", err)
	}
	t.Logf("control, an answer naming no artifact: %v", err)
	want := []addedArtifact{{OwnerKind: "issue", Owner: "PRJA-1", Name: "plan.md", Slug: "plan-md", ID: planID}}
	if !slices.Equal(w.added, want) {
		t.Errorf("the writes record %+v as added, want %+v", w.added, want)
	}
}

// TestTheReadbackCountsEveryArtifactTheWritesAdded holds the read-back's count of an issue's
// artifacts to the shapes' and to every artifact the writes added to the issue (a coverage
// target's two serving documents and its plan), as targets.json's added records them: an issue
// that answers that many is no difference, and its control, one that answers one fewer, is named
// by its artifacts.
func TestTheReadbackCountsEveryArtifactTheWritesAdded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		answered    int
		differences int
	}{{4, 0}, {3, 1}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/issues/PRJA-1":
				_, _ = fmt.Fprintf(w, `{"key":"PRJA-1","comment_count":0,"artifacts":[%s],"children":[],"blocks":[]}`,
					strings.TrimSuffix(strings.Repeat("{},", row.answered), ","))
			case "/api/v1/issues/PRJA-1/asks":
				_, _ = fmt.Fprint(w, `[]`)
			default:
				http.NotFound(w, r)
			}
		}))
		r := &readbackRun{api: newAPI(srv.URL, "token", 1),
			shapes: []seedShape{{Key: "PRJA-1", Artifacts: []seedArtifact{{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 1}}}},
			targets: issueReadsTargets{Artifacts: map[string]seededArtifact{"doc-1": {OwnerKind: "issue", Owner: "PRJA-1"}},
				Added: []addedArtifact{
					{OwnerKind: "issue", Owner: "PRJA-1", Name: "coverage-checks-prja-1", Slug: "coverage-checks-prja-1", ID: "7a7a7a7a-0000-4000-8000-000000000002"},
					{OwnerKind: "issue", Owner: "PRJA-1", Name: "coverage-plan-prja-1", Slug: "coverage-plan-prja-1", ID: "7a7a7a7a-0000-4000-8000-000000000003"},
					{OwnerKind: "issue", Owner: "PRJA-1", Name: "plan.md", Slug: "plan-md", ID: "7a7a7a7a-0000-4000-8000-000000000004"},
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

// TestAKnownDocumentTakesTheRoleItsRowHolds holds a known document to the role its census row
// holds, null included: production answers a document's role column, and a decisions-md that a
// rolling deploy left with no role answers role null although the role predicates take it by its
// slug (run 14's rehearsal, PRJA-212), while the seed's slug is a placeholder. Its negative control
// is the same row holding the role decisions, which the shape gives it.
func TestAKnownDocumentTakesTheRoleItsRowHolds(t *testing.T) {
	t.Parallel()
	const id = "00000000-0000-4000-8000-000000000021"
	for _, row := range []struct {
		name string
		role any
		want string
	}{
		{"a decisions-md with no role: no role", nil, ""},
		{"negative control, a decisions-md of role decisions: decisions", "decisions", "decisions"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := rewriteCensus(t, censusSample, func(line map[string]any) bool {
				if artifact, ok := line["artifact"].(map[string]any); ok && artifact["id"] == id {
					artifact["slug"], artifact["role"] = "decisions-md", row.role
				}
				return true
			})
			shapes, _, ph, _ := buildSample(t, path)
			name := ph.Artifacts[id].Name
			found := false
			for _, shape := range shapes {
				for _, a := range shape.Artifacts {
					if a.Name == name {
						found = true
						if a.Role != row.want {
							t.Fatalf("%s holds role %q, want %q", name, a.Role, row.want)
						}
					}
				}
			}
			if !found {
				t.Fatalf("no shape holds %s (%s)", name, id)
			}
		})
	}
}
