package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storeVersion stores markdown as version number of document artifactID, as a write of another
// build or of a seed stores it, with no id minted for a typed block that names none.
func storeVersion(t *testing.T, database *store.Store, artifactID string, number int, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, artifactID, number, markdown); err != nil {
		t.Fatalf("store version %d: %v", number, err)
	}
}

// versionMembers is a version read's body as its top-level members, each as the bytes it holds.
func versionMembers(t *testing.T, handler http.Handler, target string, trees bool) map[string]json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(treesRequest(t, handler, target, trees).Body.Bytes(), &members); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	return members
}

// A version read that sends Dispatch-Trees: 1 lists the typed blocks of the tree it carries, in
// document order, in the switch build's shape: each typed block whose text names no id with the
// empty id, a later block repeating an earlier non-empty id left out, and each canonical block
// reference with its attribute, its text, the issue it names, primary only for the issue's primary
// document and the slug of any other, the block id and the pinned version or 0. No member is null,
// refs is left out where empty, and so are issue, project and slug where they name nothing. An
// empty text lists none, a text part of which the strict read refuses lists nothing at all, and a
// read that sends no Dispatch-Trees gets the answer it gets at main.
func TestAVersionReadWithTreesListsItsTypedBlocks(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "checks.md", "First version.\n")
	primary := fmt.Sprintf("dispatch://%s/spec#b-r1", issue.Key)
	pinned := fmt.Sprintf("dispatch://%s/artifact/plan-md#b-x@v2", issue.Key)
	storeVersion(t, database, document.ID, 2, fmt.Sprintf(":::check{#c1 serves=\"%s %s\" surface=\"api\" run=\"go test ./x\"}\nThe read returns 200.\n:::\n\n"+
		":::requirement{}\nNo id here.\n:::\n\n:::requirement{}\nNor here.\n:::\n\n"+
		":::requirement{#r1}\nNamed once.\n:::\n\n:::requirement{#r1}\nNamed again.\n:::\n", primary, pinned))
	storeVersion(t, database, document.ID, 3, "")
	storeVersion(t, database, document.ID, 4, ":::nosuchblock\nDrawn as its characters.\n:::\n\n:::requirement{#r2}\nKept.\n:::\n")
	base := "/api/v1/artifacts/" + document.ID + "/versions/"

	read := versionMembers(t, handler, base+"2", true)
	var listed []model.VersionTypedBlock
	if err := json.Unmarshal(read["typed_blocks"], &listed); err != nil {
		t.Fatalf("version 2's typed_blocks %s: %v", read["typed_blocks"], err)
	}
	want := []model.VersionTypedBlock{
		{ID: "c1", Type: "check", Refs: []model.VersionBlockRef{
			{Attribute: "serves", Text: primary, Issue: issue.Key, Primary: true, Block: "r1"},
			{Attribute: "serves", Text: pinned, Issue: issue.Key, Slug: "plan-md", Block: "x", Pin: 2},
		}},
		{ID: "", Type: "requirement"},
		{ID: "", Type: "requirement"},
		{ID: "r1", Type: "requirement"},
	}
	if !reflect.DeepEqual(listed, want) {
		t.Fatalf("version 2 lists the typed blocks %+v, want %+v", listed, want)
	}
	raw := string(read["typed_blocks"])
	for _, member := range []string{`null`, `"project"`, `"refs":[]`} {
		if strings.Contains(raw, member) {
			t.Errorf("version 2's typed_blocks %s holds %s", raw, member)
		}
	}
	if strings.Count(raw, `"slug"`) != 1 || strings.Count(raw, `"pin":0`) != 1 || strings.Count(raw, `"primary":false`) != 1 {
		t.Errorf("version 2's typed_blocks %s does not give slug only beside primary false, and pin and primary on both references", raw)
	}
	if _, tree := read["markdown_tree"]; !tree {
		t.Errorf("version 2 read with trees carries no markdown_tree: %v", read)
	}

	if got := string(versionMembers(t, handler, base+"3", true)["typed_blocks"]); got != "[]" {
		t.Errorf("the empty version 3 lists typed_blocks %q, want []", got)
	}
	refused := versionMembers(t, handler, base+"4", true)
	if _, listed := refused["typed_blocks"]; listed {
		t.Errorf("version 4, part of which the strict read refuses, lists typed_blocks %s; want none", refused["typed_blocks"])
	}
	if _, tree := refused["markdown_tree"]; !tree {
		t.Errorf("version 4 read with trees carries no markdown_tree: %v", refused)
	}
	for _, number := range []string{"2", "3", "4"} {
		plain := versionMembers(t, handler, base+number, false)
		if _, listed := plain["typed_blocks"]; listed {
			t.Errorf("version %s read with no Dispatch-Trees lists typed_blocks", number)
		}
	}
}

// A version read with ?blocks=true at /api/v1, or include=blocks at /api/v2, gives each typed
// block the byte range of its content in the answer's own markdown: from the start of the line
// after its opening line to the end of the last line before its closing fence's line, empty for a
// block with no content line, inside a quote and a list as at the top level. The live text's
// blocks carry no such range.
func TestAVersionsTypedBlocksCarryTheirContentRanges(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "contents.md", ":::requirement{#live}\nLive.\n:::\n")
	storeVersion(t, database, document.ID, 2, ":::requirement{#top}\nOne line.\n\nTwo lines.\n:::\n\n:::requirement{#empty}\n:::\n\n"+
		"> :::requirement{#quoted}\n> Quoted.\n> :::\n\n- :::requirement{#listed}\n  Listed.\n  :::\n")
	want := map[string]string{"top": "One line.\n\nTwo lines.", "empty": "", "quoted": "> Quoted.", "listed": "  Listed."}
	for _, target := range []string{
		"/api/v1/artifacts/" + document.ID + "/versions/2?blocks=true",
		"/api/v2/artifacts/" + document.ID + "/versions/2?include=blocks",
	} {
		answer := readVersionBlocks(t, handler, target)
		seen := map[string]bool{}
		for _, block := range *answer.Blocks {
			if block.ContentFrom == nil || block.ContentTo == nil {
				t.Errorf("%s: the %s %s carries no content range", target, block.Type, block.ID)
				continue
			}
			from, to := *block.ContentFrom, *block.ContentTo
			if from < block.From || to < from || to > block.To {
				t.Errorf("%s: the %s %s at [%d,%d) has its content at [%d,%d)", target, block.Type, block.ID, block.From, block.To, from, to)
				continue
			}
			if got := answer.Markdown[from:to]; got != want[block.ID] {
				t.Errorf("%s: the content of %s reads %q, want %q\nmarkdown: %q", target, block.ID, got, want[block.ID], answer.Markdown)
			}
			seen[block.ID] = true
		}
		if len(seen) != len(want) {
			t.Errorf("%s lists content for %v, want each of %v", target, seen, want)
		}
	}
	live := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text?blocks=true", nil, "alice")
	if live.Code != http.StatusOK || !strings.Contains(live.Body.String(), `"live"`) || strings.Contains(live.Body.String(), "content_from") {
		t.Errorf("the live text's blocks: status=%d body=%s, want its requirement with no content range", live.Code, live.Body.String())
	}
}
