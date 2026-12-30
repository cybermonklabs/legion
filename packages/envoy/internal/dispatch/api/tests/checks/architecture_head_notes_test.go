//go:build testhooks

package checks_test

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestTheHeadsNotesImportWithTheirKinds imports every architecture note of the checkout as the
// server imports a source: the notes are one repository of the GitHub fake, which project CORE
// adds as its source and syncs through the routes. The sync must take the notes, record the fake's
// commit and project exactly the notes' ids. Then each note's depends_on edges, read from its front
// matter by this test (yaml.v3 into a map, not notes.Parse), must be the edges the readers answer,
// each with its kind, compared as whole sets: every component's dependencies in GET
// /api/v1/projects/{key}/architecture, and the edges of GET /api/v1/references and GET
// /api/v2/references from each note's node with kind=depends_on. The answers keep what a client of
// main reads: the tree's depends_on is each component's target ids, sorted, and each graph edge
// keeps its kind depends_on, its direction and the other end's node.id, with dependency_kind
// beside them.
func TestTheHeadsNotesImportWithTheirKinds(t *testing.T) {
	t.Parallel()
	files, edges := headArchitectureNotes(t)
	handler, _, fake := newDependencyKindServer(t, files)
	ids := slices.Sorted(maps.Keys(edges))

	sources := apitest.ListSources(t, handler, "CORE")
	if len(sources) != 1 || sources[0].LastCommit == nil || *sources[0].LastCommit != fake.Repos["legion/arch"].Commit {
		t.Fatalf("the source is %v, want legion/arch at the fake's commit %s", apitest.SourceStrings(sources), fake.Repos["legion/arch"].Commit)
	}
	tree := getJSONObject(t, handler, "/api/v1/projects/CORE/architecture")
	var projected, treeEdges, wantEdges []string
	for _, component := range treeComponents(t, tree) {
		id, _ := component["id"].(string)
		projected = append(projected, id)
		dependencies, _ := component["dependencies"].([]any)
		for _, item := range dependencies {
			dependency, _ := item.(map[string]any)
			treeEdges = append(treeEdges, fmt.Sprintf("%s -> %v %v", id, dependency["id"], dependency["kind"]))
		}
		targets := slices.AppendSeq([]string{}, maps.Keys(edges[id]))
		slices.Sort(targets)
		if got, want := apitest.AsJSON(t, component["depends_on"]), apitest.AsJSON(t, targets); got != want {
			t.Errorf("component %s answers depends_on %s, want its targets sorted, %s", id, got, want)
		}
	}
	if slices.Sort(projected); !slices.Equal(projected, ids) {
		t.Fatalf("the tree answers the components %q, want the notes' ids %q", projected, ids)
	}
	for _, from := range ids {
		for _, to := range slices.Sorted(maps.Keys(edges[from])) {
			wantEdges = append(wantEdges, fmt.Sprintf("%s -> %s %s", from, to, edges[from][to]))
		}
	}
	if slices.Sort(treeEdges); !slices.Equal(treeEdges, wantEdges) {
		t.Errorf("the tree's dependencies are not the notes' edges:\n got %q\nwant %q", treeEdges, wantEdges)
	}

	for _, read := range referencesReads {
		query := url.Values{"kind": {"depends_on"}}
		if read.list == "items" {
			query.Set("limit", "200")
		}
		for _, from := range ids {
			target := referencesTarget(read.path, "from", from, query)
			want := make([]string, 0, len(edges[from]))
			for _, to := range slices.Sorted(maps.Keys(edges[from])) {
				want = append(want, "depends_on out CORE/"+to+" "+edges[from][to])
			}
			answer := getJSONObject(t, handler, target)
			got := referenceEdgeLines(t, answer, read.list)
			if total, paged := answer["total"].(float64); paged && int(total) > len(got) {
				t.Errorf("GET %s answers %d of its %v edges: read the pages after the first", target, len(got), answer["total"])
			}
			if !slices.Equal(got, want) {
				t.Errorf("GET %s answers the edges %q, want the note's %q", target, got, want)
			}
		}
	}
}

func headArchitectureNotes(t *testing.T) (map[string]string, map[string]map[string]string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(testcheckout.RepositoryRoot(t), ".dispatch", "architecture", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("list the checkout's notes (under Bazel, the target's //:dispatch_architecture data): %d found, %v", len(paths), err)
	}
	files := map[string]string{}
	edges := map[string]map[string]string{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		name := filepath.Base(path)
		files[name] = string(raw)
		id := strings.TrimSuffix(name, ".md")
		if edges[id], err = noteEdges(string(raw)); err != nil {
			t.Errorf("%s %v", name, err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	return files, edges
}

func noteEdges(raw string) (map[string]string, error) {
	withoutMark, _ := text.WithoutLeadingMark(raw)
	opener, rest, found := strings.Cut(withoutMark, "\n")
	if !found || strings.TrimSuffix(opener, "\r") != "---" {
		return nil, errors.New("opens with no front matter between --- lines")
	}
	var front string
	for remaining := rest; ; {
		line, next, more := strings.Cut(remaining, "\n")
		if strings.TrimSuffix(line, "\r") == "---" {
			front = rest[:len(rest)-len(remaining)]
			break
		}
		if !more {
			return nil, errors.New("has unclosed front matter")
		}
		remaining = next
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return nil, fmt.Errorf("has front matter that does not decode: %w", err)
	}
	edges := map[string]string{}
	if fields["depends_on"] == nil {
		return edges, nil
	}
	targets, mapping := fields["depends_on"].(map[string]any)
	if !mapping {
		return nil, fmt.Errorf("writes depends_on as %T, not as a mapping of each target to its kind", fields["depends_on"])
	}
	for target, kind := range targets {
		edges[target] = fmt.Sprint(kind)
	}
	return edges, nil
}

// TestTheNotesReaderPassesOverOneByteOrderMark holds the reader of the notes' edges to the opener
// notes.Parse reads: a note that starts with one byte order mark writes the edges the same note
// writes without it, and the line behind two marks opens no front matter.
func TestTheNotesReaderPassesOverOneByteOrderMark(t *testing.T) {
	t.Parallel()
	const note = "---\ntitle: Alpha\ndepends_on: {beta: build, gamma: runtime}\n---\n\nAlpha's body.\n"
	want := map[string]string{"beta": "build", "gamma": "runtime"}
	for name, raw := range map[string]string{
		"no mark":       note,
		"one mark":      text.ByteOrderMark + note,
		"marked CRLF":   text.ByteOrderMark + strings.ReplaceAll(note, "\n", "\r\n"),
		"marked at EOF": text.ByteOrderMark + strings.TrimSuffix(note, "\n\nAlpha's body.\n"),
	} {
		if got, err := noteEdges(raw); err != nil || !maps.Equal(got, want) {
			t.Errorf("%s: the edges are %v (%v), want %v", name, got, err, want)
		}
	}
	if got, err := noteEdges(strings.Repeat(text.ByteOrderMark, 2) + note); err == nil {
		t.Errorf("two marks: the edges are %v, want no front matter, as notes.Parse reads the line behind two marks", got)
	}
}
