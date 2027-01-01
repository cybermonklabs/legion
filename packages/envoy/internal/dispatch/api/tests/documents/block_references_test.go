//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apicore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func readBlockTexts(t *testing.T, database *store.Store, artifactID string, version int) map[string]*string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, text from document_block_texts where artifact_id = $1 and version = $2
	`, artifactID, version)
	if err != nil {
		t.Fatalf("read document_block_texts: %v", err)
	}
	defer rows.Close()
	texts := map[string]*string{}
	for rows.Next() {
		var id string
		var body *string
		if err := rows.Scan(&id, &body); err != nil {
			t.Fatalf("scan document_block_texts: %v", err)
		}
		texts[id] = body
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate document_block_texts: %v", err)
	}
	return texts
}

type blockRefRow struct {
	BlockID, FromNode, ToKind, ToID, Kind string
	CreatedVersion                        int
	CreatedAt                             time.Time
	SourceSeq                             *int64
}

func readBlockRefs(t *testing.T, database *store.Store, artifactID string) []blockRefRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, from_node, to_kind, to_id, kind, created_version, created_at, source_seq
		from block_refs where artifact_id = $1 order by block_id, to_kind, to_id, kind
	`, artifactID)
	if err != nil {
		t.Fatalf("read block_refs: %v", err)
	}
	defer rows.Close()
	var result []blockRefRow
	for rows.Next() {
		var row blockRefRow
		if err := rows.Scan(&row.BlockID, &row.FromNode, &row.ToKind, &row.ToID, &row.Kind, &row.CreatedVersion, &row.CreatedAt, &row.SourceSeq); err != nil {
			t.Fatalf("scan block_refs: %v", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate block_refs: %v", err)
	}
	return result
}

func TestAVersionIndexesItsBlocksAndTheMentionsInThem(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	callout := ":::callout{#ship_it kind=\"note\" title=\"\"}\nShip it.\n:::"
	issue := apitest.CreateSpecIssue(t, handler, "CORE", callout+"\n\nOther paragraph.\n")
	spec := issue.PrimaryArtifactID

	ids := testserver.BlockIDsByText(t, handler, spec)
	inner, other := ids["Ship it."], ids["Other paragraph."]
	if len(ids) != 3 || ids[callout] != "ship_it" || inner == "" || other == "" {
		t.Fatalf("GET /blocks = %#v, want the callout ship_it, its paragraph and the other paragraph", ids)
	}
	blocks, _ := apitest.ReadIndexedBlocks(t, database, spec)
	want := map[string]apitest.IndexedBlock{
		"ship_it": {Type: "callout", Excerpt: callout, ChangedVersion: 1},
		inner:     {Type: "paragraph", Excerpt: "Ship it.", ChangedVersion: 1},
		other:     {Type: "paragraph", Excerpt: "Other paragraph.", ChangedVersion: 1},
	}
	if !reflect.DeepEqual(blocks, want) {
		t.Fatalf("document_blocks after version 1 = %#v, want %#v", blocks, want)
	}
	apitest.RequireIndexedAt(t, database, spec, 1)
	if texts := readBlockTexts(t, database, spec, 1); len(texts) != 3 || *texts["ship_it"] != callout || *texts[inner] != "Ship it." || *texts[other] != "Other paragraph." {
		t.Fatalf("block texts of version 1 = %#v, want each block's text", texts)
	}
	if pairs := readBlockRefs(t, database, spec); len(pairs) != 0 {
		t.Fatalf("block_refs of a spec citing nothing = %#v", pairs)
	}

	version := testserver.EditSpec(t, handler, issue.Key, []map[string]any{
		{"op": "replace", "find": "Other paragraph.", "with": "Other paragraph. See dispatch://" + target.Key + "."},
		{"op": "replace", "find": "Ship it.", "with": "Ship it after dispatch://" + target.Key + "."},
	})
	var eventID int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events
		where type = 'artifact.version' and payload->>'artifact_id' = $1 and (payload->'version'->>'number')::int = $2
	`, spec, version.Number).Scan(&eventID); err != nil {
		t.Fatalf("read the event of version %d: %v", version.Number, err)
	}
	pairs := readBlockRefs(t, database, spec)
	wantPairs := []blockRefRow{
		{BlockID: inner, FromNode: issue.Key + "/spec#" + inner, ToKind: "issue", ToID: target.Key, Kind: "mentions"},
		{BlockID: other, FromNode: issue.Key + "/spec#" + other, ToKind: "issue", ToID: target.Key, Kind: "mentions"},
	}
	if inner > other {
		wantPairs[0], wantPairs[1] = wantPairs[1], wantPairs[0]
	}
	for index := range wantPairs {
		wantPairs[index].CreatedVersion, wantPairs[index].CreatedAt, wantPairs[index].SourceSeq = version.Number, version.CreatedAt, &eventID
	}
	if len(pairs) != len(wantPairs) {
		t.Fatalf("block_refs after the citing edit = %#v, want %#v", pairs, wantPairs)
	}
	for index, pair := range pairs {
		wanted := wantPairs[index]
		if pair.SourceSeq == nil || *pair.SourceSeq != eventID || !pair.CreatedAt.Equal(wanted.CreatedAt) {
			t.Fatalf("block_refs[%d] = %#v (source_seq %v), want created at %s by event %d", index, pair, pair.SourceSeq, wanted.CreatedAt, eventID)
		}
		pair.SourceSeq, pair.CreatedAt = wanted.SourceSeq, wanted.CreatedAt
		if pair != wanted {
			t.Fatalf("block_refs[%d] = %#v, want %#v", index, pair, wanted)
		}
	}
	apitest.RequireIndexedAt(t, database, spec, version.Number)
}

func TestABlocksChangedVersionMovesOnlyWithItsText(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	callout := func(body string) string { return ":::callout{#ship_it kind=\"note\" title=\"\"}\n" + body + "\n:::" }
	issue := apitest.CreateSpecIssue(t, handler, "CORE", callout("Ship it.")+"\n\nQ holds steady.\n\nR holds steady.\n")
	spec := issue.PrimaryArtifactID
	ids := testserver.BlockIDsByText(t, handler, spec)
	p, q, r := ids["Ship it."], ids["Q holds steady."], ids["R holds steady."]
	if len(ids) != 4 || ids[callout("Ship it.")] != "ship_it" || p == "" || q == "" || r == "" {
		t.Fatalf("GET /blocks = %#v, want the callout, its paragraph P, and Q and R", ids)
	}
	versionAt := map[int]time.Time{1: apitest.LatestVersion(t, database, spec).CreatedAt}
	requireBlocks := func(stage string, want map[string]int) {
		t.Helper()
		blocks, changedAt := apitest.ReadIndexedBlocks(t, database, spec)
		got := make(map[string]int, len(blocks))
		for id, block := range blocks {
			got[id] = block.ChangedVersion
			if !changedAt[id].Equal(versionAt[block.ChangedVersion]) {
				t.Fatalf("%s: block %q changed_at = %s, want version %d's %s", stage, id, changedAt[id], block.ChangedVersion, versionAt[block.ChangedVersion])
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: changed versions = %#v, want %#v", stage, got, want)
		}
	}
	requireTexts := func(stage string, version int, want map[string]*string) {
		t.Helper()
		if got := readBlockTexts(t, database, spec, version); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: block texts of version %d = %#v, want %#v", stage, version, got, want)
		}
	}
	requireBlocks("version 1", map[string]int{"ship_it": 1, p: 1, q: 1, r: 1})

	edited := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it now."}})
	versionAt[edited.Number] = edited.CreatedAt
	requireBlocks("P edited", map[string]int{"ship_it": edited.Number, p: edited.Number, q: 1, r: 1})
	requireTexts("P edited", edited.Number, map[string]*string{"ship_it": new(callout("Ship it now.")), p: new("Ship it now.")})

	movedQ := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Q holds steady.", "with": "Q moves."}})
	versionAt[movedQ.Number] = movedQ.CreatedAt
	requireBlocks("Q edited", map[string]int{"ship_it": edited.Number, p: edited.Number, q: movedQ.Number, r: 1})
	requireTexts("Q edited", movedQ.Number, map[string]*string{q: new("Q moves.")})

	deleted := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})
	versionAt[deleted.Number] = deleted.CreatedAt
	requireBlocks("callout deleted", map[string]int{q: movedQ.Number, r: 1})
	requireTexts("callout deleted", deleted.Number, map[string]*string{"ship_it": nil, p: nil})

	restored := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": callout("Ship it now.")}})
	versionAt[restored.Number] = restored.CreatedAt
	restoredP := testserver.BlockIDsByText(t, handler, spec)["Ship it now."]
	requireBlocks("callout restored", map[string]int{"ship_it": restored.Number, restoredP: restored.Number, q: movedQ.Number, r: 1})
	requireTexts("callout restored", restored.Number, map[string]*string{"ship_it": new(callout("Ship it now.")), restoredP: new("Ship it now.")})
	apitest.RequireIndexedAt(t, database, spec, restored.Number)
}

func TestTheWriteThatOpensAProjectDocumentsAskNamesItWithTheProject(t *testing.T) {
	t.Parallel()
	documents, handler, database := testserver.BrowserDocumentService(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/CORE", "runbook.md", "A plan.\n")
	apitest.WriteBrowserDocument(t, documents, document.Artifact.ID, ":::ask{#q1}\nWhich runbook?\n:::\n\nThe rollout waits for #q1.\n")
	apitest.SettleNow(t, documents, database, document.Artifact.ID)
	var named []string
	if err := database.Pool.QueryRow(t.Context(), `
		select array(select changed->>'kind' || ' ' || coalesce(changed->>'project', 'without a project')
			from events, jsonb_array_elements(payload->'references_changed') changed
			where artifact_id = $1 and changed->>'kind' = 'ask')
	`, document.Artifact.ID).Scan(&named); err != nil {
		t.Fatalf("read which asks the events of the document name: %v", err)
	}
	if len(named) == 0 || slices.ContainsFunc(named, func(ask string) bool { return ask != "ask CORE" }) {
		t.Errorf("the events of the document name %q, want its ask with the project CORE", named)
	}
}

func TestAVersionWriteNamesATargetWhoseBlockCountChanged(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	cite := "dispatch://" + target.Key
	source := apitest.CreateSpecIssue(t, handler, "OPS", "First cites "+cite+".\n\nSecond paragraph.\n")
	events := "/api/v1/issues/" + source.Key + "/events"
	named := []model.ChangedReference{{Kind: "issue", ID: target.Key}}
	requireCitations := func(stage string, blocks, count int) {
		t.Helper()
		var got int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from graph_edges where from_kind = 'block' and to_kind = 'issue' and to_id = $1
		`, target.Key).Scan(&got); err != nil {
			t.Fatalf("count block citations: %v", err)
		}
		if got != blocks {
			t.Fatalf("%s: blocks citing %s = %d, want %d", stage, target.Key, got, blocks)
		}
		apitest.RequireIssueBacklinkCount(t, handler, target.Key, count)
	}
	requireCitations("one citing block", 1, 2)

	testserver.EditSpec(t, handler, source.Key, []map[string]any{{"op": "replace", "find": "Second paragraph.", "with": "Second cites " + cite + "."}})
	apitest.RequireArtifactEventNames(t, handler, events, source.PrimaryArtifactID, named)
	requireCitations("two citing blocks", 2, 3)

	testserver.EditSpec(t, handler, source.Key, []map[string]any{{"op": "replace", "find": "Second cites " + cite + ".", "with": "Second paragraph."}})
	apitest.RequireArtifactEventNames(t, handler, events, source.PrimaryArtifactID, named)
	requireCitations("one citing block again", 1, 2)
}

func TestEveryVersionWriteLeavesItsDocumentIndexed(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	requireWritten := func(path, artifactID, text string) {
		t.Helper()
		version := apitest.LatestVersion(t, database, artifactID)
		apitest.RequireIndexedAt(t, database, artifactID, version.Number)
		blocks, _ := apitest.ReadIndexedBlocks(t, database, artifactID)
		for _, block := range blocks {
			if block.Excerpt == text {
				return
			}
		}
		t.Fatalf("%s: version %d of %s indexed blocks %#v, none of them %q", path, version.Number, artifactID, blocks, text)
	}

	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Created paragraph.\n")
	spec := issue.PrimaryArtifactID
	requireWritten("issue creation", spec, "Created paragraph.")

	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Created paragraph.", "with": "Edited paragraph."}})
	requireWritten("edit route", spec, "Edited paragraph.")

	uploaded := apitest.MultipartRequest(t, handler, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", []byte("Uploaded paragraph.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload a document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	requireWritten("upload of a new document", notes, "Uploaded paragraph.")
	if replaced := apitest.MultipartRequest(t, handler, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.md", "precondition": apitest.UploadBaseField(t, handler, notes)}, "notes.md", "text/markdown", []byte("Replaced paragraph.\n"), "alice"); replaced.Code != http.StatusCreated {
		t.Fatalf("replace the document: status=%d body=%s", replaced.Code, replaced.Body.String())
	}
	requireWritten("upload replacing a document", notes, "Replaced paragraph.")

	suggestion := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor":     map[string]any{"artifact": "spec", "quote": "Edited paragraph."},
		"body":       "Reword it.",
		"suggestion": map[string]any{"replace_with": "Suggested paragraph."},
	}, "alice")
	if suggestion.Code != http.StatusCreated {
		t.Fatalf("suggest a rewording: status=%d body=%s", suggestion.Code, suggestion.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+apitest.DecodeBody[apitest.WrittenRecord](t, suggestion).ID+"/accept", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("accept the suggestion: status=%d body=%s", response.Code, response.Body.String())
	}
	requireWritten("accepted suggestion", spec, "Suggested paragraph.")
}

func requireReferenceNotFound(t *testing.T, handler http.Handler, query url.Values, message string) {
	t.Helper()
	response := apitest.GraphRequest(t, handler, query)
	if response.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/references?%s: status=%d body=%s, want 404", query.Encode(), response.Code, response.Body.String())
	}
	if body := apitest.DecodeBody[apitest.RefusalAnswer](t, response); body.Code != "NOT_FOUND" || body.Error != message {
		t.Fatalf("GET /api/v1/references?%s = %#v, want NOT_FOUND %q", query.Encode(), body, message)
	}
}

func TestReferencesToABlockListOnlyLinksNamingIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	specRef := "dispatch://" + issue.Key + "/spec"
	nodeID := issue.Key + "/spec#ship_it"
	citesBlock := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Decided in "+blockRef+".")
	citesSpec := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+specRef+".")

	toBlock := apitest.GraphEdges(t, handler, url.Values{"to": {blockRef}})
	issueKey := issue.Key
	changedAt := apitest.LatestVersion(t, database, issue.PrimaryArtifactID).CreatedAt
	alice := []model.Actor{{Kind: "user", ID: "alice", Proven: true}}
	wantNode := model.GraphNode{
		Kind: "block", ID: nodeID, BlockID: "ship_it", IssueKey: &issueKey, Project: "CORE", Ref: blockRef,
		Document: specRef, ChangedVersion: 1, Text: apitest.ShipIt("Ship it."),
		MadeBy: alice, MadeAt: &changedAt, ChangedBy: alice, ChangedAt: &changedAt,
		Parent: &model.NodeParent{Kind: "artifact", ID: issue.PrimaryArtifactID, Ref: specRef,
			NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}, ParentVersion: new(1),
		State: graphstore.StateLive, Visibility: graphstore.VisibilityProject,
	}
	normalizeAt(t, "block node made_at", &toBlock.Node.MadeAt, &changedAt)
	normalizeAt(t, "block node changed_at", &toBlock.Node.ChangedAt, &changedAt)
	if !reflect.DeepEqual(toBlock.Node, wantNode) {
		t.Fatalf("block node = %#v, want %#v", toBlock.Node, wantNode)
	}
	if len(toBlock.Edges) != 1 || toBlock.Edges[0].Kind != "mentions" || !apitest.BlockOf(toBlock.Edges[0].Node, "comment", citesBlock.ID) {
		t.Fatalf("links to the block = %#v, want comment %s's mention alone, from its block", toBlock.Edges, citesBlock.ID)
	}

	toSpec := apitest.GraphEdges(t, handler, url.Values{"to": {specRef}})
	atBlock := map[string]string{}
	for _, edge := range toSpec.Edges {
		if edge.Kind != "mentions" || edge.Node.Kind != "block" || edge.Node.Parent == nil || edge.Node.Parent.Kind != "comment" {
			t.Fatalf("links to the spec = %#v, want the two comments' mentions alone, each from its block, no part_of", toSpec.Edges)
		}
		atBlock[edge.Node.Parent.ID] = ""
		if edge.Block != nil {
			atBlock[edge.Node.Parent.ID] = edge.Block.BlockID
		}
	}
	if want := map[string]string{citesBlock.ID: "ship_it", citesSpec.ID: ""}; len(toSpec.Edges) != 2 || !reflect.DeepEqual(atBlock, want) {
		t.Fatalf("links to the spec by the block each names = %#v, want %#v", atBlock, want)
	}

	partOf := apitest.GraphEdges(t, handler, url.Values{"to": {specRef}, "kind": {"part_of"}})
	if len(partOf.Edges) != len(testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)) {
		t.Fatalf("part_of edges of the spec = %#v, want one per spec block", partOf.Edges)
	}

	fromComment := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + citesBlock.ID}})
	if len(fromComment.Edges) != 1 || fromComment.Edges[0].Kind != "mentions" || fromComment.Edges[0].Node.Kind != "block" || fromComment.Edges[0].Node.ID != nodeID {
		t.Fatalf("links of the comment citing the block = %#v, want one mention of the block and none of the spec", fromComment.Edges)
	}
	if excerpt := fromComment.Edges[0].Excerpt; excerpt == nil || *excerpt != (model.GraphExcerpt{BlockID: "ship_it", Text: apitest.ShipIt("Ship it.")}) {
		t.Fatalf("excerpt of the cited block = %#v, want the callout's text", excerpt)
	}
}

func TestReferencesFromADocumentNameTheBlockHoldingEachLink(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	paragraph := "The plan cites dispatch://" + target.Key + " here."
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Intro paragraph.\n\n"+paragraph+"\n")
	paragraphID := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)[paragraph]

	edges := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/spec"}, "kind": {"mentions"}}).Edges
	if len(edges) != 1 || edges[0].Node.Kind != "issue" || edges[0].Node.ID != target.Key {
		t.Fatalf("links of the spec = %#v, want its one mention of %s", edges, target.Key)
	}
	if block := edges[0].Block; paragraphID == "" || block == nil || block.Kind != "block" || block.BlockID != paragraphID || block.ID != issue.Key+"/spec#"+paragraphID {
		t.Fatalf("block holding the link = %#v, want the paragraph %q", block, paragraphID)
	}
}

func TestAMentionABlockHoldsIsListedFromTheBlock(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	paragraph := "The plan cites dispatch://" + target.Key + " here."
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Intro paragraph.\n\n"+paragraph+"\n")
	paragraphID := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)[paragraph]

	edges := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + target.Key}, "kind": {"mentions"}}).Edges
	if len(edges) != 1 || edges[0].Node.Kind != "block" || edges[0].Node.Document != "dispatch://"+issue.Key+"/spec" || edges[0].Node.BlockID != paragraphID {
		t.Fatalf("mentions of %s = %#v, want one from the spec's paragraph %q", target.Key, edges, paragraphID)
	}
	if excerpt := edges[0].Excerpt; excerpt == nil || *excerpt != (model.GraphExcerpt{BlockID: paragraphID, Text: paragraph}) {
		t.Fatalf("excerpt = %#v, want the paragraph %q", excerpt, paragraph)
	}
}

func TestBacklinkCountsCountEachCitingBlock(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	cite := "dispatch://" + target.Key
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "First cites "+cite+".\n\nSecond cites "+cite+".\n")

	apitest.RequireIssueBacklinkCount(t, handler, target.Key, 3)
	edges := apitest.GraphEdges(t, handler, url.Values{"to": {cite}}).Edges
	citing := map[string]bool{}
	for _, edge := range edges {
		if edge.Kind == "mentions" && edge.Node.Kind == "block" && edge.Node.Document == "dispatch://"+issue.Key+"/spec" {
			citing[edge.Node.ID] = true
		}
	}
	if len(edges) != 3 || len(citing) != 2 {
		t.Fatalf("links to %s = %#v, want two citing blocks and the attached spec", target.Key, edges)
	}
}

func TestArtifactReferencesKeepADocumentThatCitesOnlyABlock(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	notes := testserver.CreateProjectDocument(t, handler, "CORE", "Notes", "Decision: "+blockRef+"\n")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+blockRef+" in dispatch://"+issue.Key+"/spec.")

	spec := apitest.DecodeBody[model.ArtifactReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/references", nil, "alice"))
	sources := make([][2]string, len(spec.ReferencedBy))
	for index, reference := range spec.ReferencedBy {
		sources[index] = [2]string{reference.Kind, reference.ID}
	}
	if want := [][2]string{{"artifact", notes.ID}, {"comment", comment.ID}}; !reflect.DeepEqual(sources, want) {
		t.Fatalf("spec referenced_by = %v, want %v", sources, want)
	}

	outgoing := apitest.DecodeBody[model.ArtifactReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/references", nil, "alice")).Outgoing
	if len(outgoing) != 1 || outgoing[0].Kind != "block" || outgoing[0].ToID != issue.Key+"/spec#ship_it" || outgoing[0].Artifact == nil || outgoing[0].Artifact.ID != issue.PrimaryArtifactID {
		t.Fatalf("notes outgoing = %#v, want the block ship_it carrying the spec", outgoing)
	}
}

func TestEveryBlockIsPartOfItsDocument(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "# Plan\n\n"+apitest.ShipIt("Ship it.")+"\n\n- First item\n- Second item\n\nClosing paragraph.\n")
	specRef := "dispatch://" + issue.Key + "/spec"

	want := map[string]bool{}
	for _, id := range testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID) {
		want[issue.Key+"/spec#"+id] = true
	}
	got := map[string]bool{}
	for _, edge := range apitest.GraphEdges(t, handler, url.Values{"to": {specRef}, "kind": {"part_of"}}).Edges {
		if edge.Kind != "part_of" || edge.Node.Kind != "block" || edge.Node.Document != specRef {
			t.Fatalf("part_of edge = %#v, want a block of %s", edge, specRef)
		}
		got[edge.Node.ID] = true
	}
	if len(want) < 6 || !reflect.DeepEqual(got, want) {
		t.Fatalf("blocks part_of the spec = %v, want each block GET /blocks lists: %v", got, want)
	}
}

func TestALinkInAListItemStartsAtTheItemsParagraph(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	inItem := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	inCell := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	item := "Track dispatch://" + inItem.Key + " first"
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "- "+item+"\n- Then the rest\n\n| Name | Link |\n| --- | --- |\n| row | dispatch://"+inCell.Key+" |\n")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	tableID := ""
	for _, block := range blocks {
		if block.Type == "table" {
			tableID = block.ID
		}
	}
	itemID := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)[item]
	if itemID == "" || tableID == "" {
		t.Fatalf("GET /blocks = %#v, want the item's paragraph and the table", blocks)
	}

	for target, holder := range map[string]string{inItem.Key: itemID, inCell.Key: tableID} {
		edges := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + target}, "kind": {"mentions"}}).Edges
		if len(edges) != 1 || edges[0].Node.Kind != "block" || edges[0].Node.BlockID != holder {
			t.Fatalf("mentions of %s = %#v, want one from block %q", target, edges, holder)
		}
	}
}

func TestADeletedBlockLeavesEveryListAndReturnsWithItsID(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	core, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	specRef := "dispatch://" + core.Key + "/spec"
	nodeID := core.Key + "/spec#ship_it"
	ops := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	uploaded := apitest.MultipartRequest(t, handler, "/api/v2/issues/"+ops.Key+"/artifacts", map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", []byte("Decision: "+blockRef+"\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the citing document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	notesRef := "dispatch://" + ops.Key + "/artifact/" + notes.Slug

	requireListed := func(stage string, listed bool) {
		t.Helper()
		want := 0
		if listed {
			want = 1
		}
		atBlock := 0
		for _, edge := range apitest.GraphEdges(t, handler, url.Values{"to": {specRef}}).Edges {
			if edge.Block != nil && edge.Block.ID == nodeID && edge.Node.Kind == "block" && edge.Node.Document == notesRef {
				atBlock++
			}
		}
		if atBlock != want {
			t.Fatalf("%s: links to %s at ship_it = %d, want %d", stage, specRef, atBlock, want)
		}
		if listed {
			if edges := apitest.GraphEdges(t, handler, url.Values{"to": {blockRef}}).Edges; len(edges) != 1 || edges[0].Node.Document != notesRef {
				t.Fatalf("%s: links to the block = %#v, want the notes' block", stage, edges)
			}
		} else {
			requireReferenceNotFound(t, handler, url.Values{"to": {blockRef}}, `no block "ship_it" in `+specRef)
			requireReferenceNotFound(t, handler, url.Values{"from": {blockRef}}, `no block "ship_it" in `+specRef)
		}
		toBlock := 0
		for _, edge := range apitest.GraphEdges(t, handler, url.Values{"from": {notesRef}}).Edges {
			if edge.Node.ID == nodeID {
				toBlock++
			}
		}
		if toBlock != want {
			t.Fatalf("%s: links of the notes to the block = %d, want %d", stage, toBlock, want)
		}
		outgoing := apitest.DecodeBody[model.ArtifactReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/references", nil, "alice")).Outgoing
		if len(outgoing) != want || listed && (outgoing[0].ToID != nodeID || outgoing[0].Artifact == nil || outgoing[0].Artifact.ID != core.PrimaryArtifactID) {
			t.Fatalf("%s: notes outgoing = %#v, want %d entries for the block", stage, outgoing, want)
		}
		response := apitest.IssueReferencesRequest(t, handler, ops.Key, "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: closure of %s: status=%d body=%s", stage, ops.Key, response.Code, response.Body.String())
		}
		reached := 0
		for _, member := range apitest.DecodeBody[model.IssueReferences](t, response).Members {
			if member.Artifact.ID == core.PrimaryArtifactID {
				reached++
			}
		}
		if reached != want {
			t.Fatalf("%s: closure of %s reaches %s %d times, want %d", stage, ops.Key, specRef, reached, want)
		}
		links := apitest.ReadBlockLinks(t, handler, notesRef, specRef).Links
		if len(links) != want || listed && (links[0].From.Document != notesRef || links[0].To.ID != nodeID) {
			t.Fatalf("%s: block links from the notes to %s = %#v, want %d to the block", stage, specRef, links, want)
		}
	}
	requireListed("cited", true)

	testserver.EditSpec(t, handler, core.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})
	requireListed("block deleted", false)

	testserver.EditSpec(t, handler, core.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": apitest.ShipIt("Ship it.")}})
	requireListed("block restored", true)
}

func pinnedParagraph(middle string) string {
	return strings.Repeat("abcé ", 100) + middle + strings.Repeat(" tail", 16)
}

func TestAPinnedReferenceShowsItsVersionsText(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	original, changed := pinnedParagraph("ORIGINALMIDDLETEXT20"), pinnedParagraph("REPLACEDMIDDLETEXT20")
	if runes := len([]rune(original)); runes != 600 {
		t.Fatalf("paragraph is %d runes, want 600", runes)
	}
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Intro paragraph.\n\n"+original+"\n")
	paragraphID := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)[original]
	if paragraphID == "" {
		t.Fatalf("GET /blocks lists no block of text %q", original)
	}
	paragraphRef := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(paragraphID)
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Read "+paragraphRef+" as "+paragraphRef+"@v1.")
	version := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "ORIGINALMIDDLETEXT20", "with": "REPLACEDMIDDLETEXT20"}})

	unpinned := apitest.GraphEdges(t, handler, url.Values{"to": {paragraphRef}})
	if unpinned.Node.Text != changed || unpinned.Node.Pin != nil || unpinned.Node.ChangedVersion != version.Number {
		t.Fatalf("unpinned node = %#v, want version %d's whole text and no pin", unpinned.Node, version.Number)
	}
	pinned := apitest.GraphEdges(t, handler, url.Values{"to": {paragraphRef + "@v1"}})
	if want := (model.BlockPin{Version: 1, Ref: paragraphRef + "@v1", Text: original, State: "changed"}); pinned.Node.Pin == nil ||
		!reflect.DeepEqual(*pinned.Node.Pin, want) {
		t.Fatalf("pin = %#v, want %#v", pinned.Node.Pin, want)
	}
	if pinned.Node.ChangedVersion != version.Number || pinned.Node.Text != changed {
		t.Fatalf("pinned node = %#v, want changed in version %d with its current text", pinned.Node, version.Number)
	}
	for _, read := range []model.GraphReferences{unpinned, pinned} {
		if len(read.Edges) != 1 || !apitest.BlockOf(read.Edges[0].Node, "comment", comment.ID) {
			t.Fatalf("links to %s = %#v, want the comment's one mention, from its block", read.Node.Ref, read.Edges)
		}
	}

	cited := apitest.GraphEdges(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + comment.ID}}).Edges
	if len(cited) != 1 || cited[0].Node.Text != "" || cited[0].Excerpt == nil || *cited[0].Excerpt != (model.GraphExcerpt{BlockID: paragraphID, Text: refs.BlockExcerpt(changed, apitest.TestOrigins)}) {
		t.Fatalf("the comment's link = %#v, want the block with its 480-rune excerpt", cited)
	}
}

func TestSavedQuoteSourceResolvesUnindexedVersion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	handler, database := rig.Handler, rig.Database
	issue := rig.Issue(t, apitest.PrivateTestProject, "Cites prose from before the index", nil)
	const current = "This is the current document."
	const old = "Repeated passage."
	const historical = old + "\n\n" + old + "\n\n**The archived source.**"
	doc := testserver.CreateIssueDocument(t, handler, issue, "notes.md", current)
	apitest.SeedExec(t, database, "an old immutable version without a block index", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, 2, $2, authors from artifact_versions where artifact_id = $1 and number = 1
	`, doc.ID, historical)
	path := "/api/v1/artifacts/" + doc.ID + "/versions/2"
	readIDs := func() []string {
		tree := apitest.TreeAt(t, handler, path, "markdown_tree")
		var root apitest.FootnotedTreeNode
		if err := json.Unmarshal(tree, &root); err != nil {
			t.Fatal(err)
		}
		if root.Type != "doc" || len(root.Content) != 3 {
			t.Fatalf("version 2 tree = %s, want its three paragraphs", tree)
		}
		var ids []string
		for _, block := range root.Content {
			id, _ := block.Attrs["blockId"].(string)
			if block.Type != "paragraph" || id == "" || slices.Contains(ids, id) {
				t.Fatalf("version 2 tree = %s, want distinct source IDs even for repeated prose", tree)
			}
			ids = append(ids, id)
		}
		return ids
	}
	ids := readIDs()
	specRef := "dispatch://" + issue + "/artifact/notes-md"
	sources := make([]string, len(ids))
	for index, id := range ids {
		sources[index] = specRef + "#b-" + text.EncodeBlockID(id) + "@v2"
	}
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", "A later version after the archived cut.")
	if read := readIDs(); !slices.Equal(read, ids) {
		t.Fatalf("version 2 IDs after the edit = %v, want %v", read, ids)
	}
	for index, source := range sources {
		graph := apitest.GraphEdges(t, handler, url.Values{"to": {source}})
		pin := graph.Node.Pin
		want := []string{old, old, "**The archived source.**"}[index]
		if graph.Node.BlockID != ids[index] || pin == nil || pin.Ref != source || pin.Version != 2 || pin.Text != want {
			t.Fatalf("read source %s: node=%+v pin=%+v, want %q from version 2", source, graph.Node, pin, want)
		}
	}
	missing := strings.Replace(sources[2], "@v2", "@v1", 1)
	targetPath := apitest.ReferenceTargetsOf(sources[2], missing)
	targetRead := testserver.ListRead(t, handler, targetPath, apitest.ListReadOptions{Trees: true})
	apitest.WantStatus(t, "name the saved and missing sources", targetRead, http.StatusOK)
	targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, targetRead).Targets
	if len(targets) != 2 || targets[0].Gone || targets[0].Pin == nil ||
		!strings.Contains(string(targets[0].Pin.TextTree), "The archived source.") ||
		!targets[1].Gone || targets[1].Pin != nil {
		t.Fatalf("saved and missing sources = %+v, want a preview only for the source with the right version", targets)
	}

	public := apitest.DispatchRequest(t, handler, http.MethodGet, targetPath, nil, apitest.UnlistedPerson)
	apitest.WantStatus(t, "name sources while their project is public", public, http.StatusOK)
	publicTargets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, public).Targets
	if len(publicTargets) != 2 || publicTargets[0].Gone || publicTargets[0].Pin == nil {
		t.Fatalf("reader did not see the quote's source while the project was public: %+v", publicTargets)
	}
	rig.MakePrivate(t)
	private := apitest.DispatchRequest(t, handler, http.MethodGet, targetPath, nil, apitest.UnlistedPerson)
	apitest.WantStatus(t, "name sources outside their readers", private, http.StatusOK)
	privateTargets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, private).Targets
	if len(privateTargets) != 2 {
		t.Fatalf("private target read returned %d results, want two", len(privateTargets))
	}
	for _, target := range privateTargets {
		if !target.Gone || target.Pin != nil {
			t.Fatalf("source disclosed on a private read: %+v", target)
		}
	}
	held := rig.AsPerson(t, http.MethodGet, targetPath, nil)
	apitest.WantStatus(t, "name a private source as its reader", held, http.StatusOK)
	heldTargets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, held).Targets
	if len(heldTargets) != 2 || heldTargets[0].Gone || heldTargets[0].Pin == nil {
		t.Fatalf("the document's reader lost the preview before the delete mark: %+v", heldTargets)
	}
	apitest.MarkDeleted(t, database, doc.ID, 1)
	deleted := rig.AsPerson(t, http.MethodGet, targetPath, nil)
	apitest.WantStatus(t, "name a source whose document was removed", deleted, http.StatusOK)
	deletedTargets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, deleted).Targets
	if len(deletedTargets) != 2 {
		t.Fatalf("removed target read returned %d results, want two", len(deletedTargets))
	}
	for _, target := range deletedTargets {
		if target.Pin != nil {
			t.Fatalf("removed document still supplies quoted source text: %+v", target)
		}
	}
}

func TestSavedQuoteSourceResolvesFrontMatter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	handler := rig.Handler
	issue := rig.Issue(t, apitest.PrivateTestProject, "Cites saved front matter", nil)
	const front = "---\ntitle: Archived source\nsummary: Check the amber signal\n---"
	const current = "---\ntitle: Current source\nsummary: Check the violet signal\n---"
	doc := testserver.CreateIssueDocument(t, handler, issue, "notes.md", front+"\n\nThe archived body.\n")
	later := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", current+"\n\nThe current body.\n")
	if later.Artifact.ID != doc.ID || later.Version.Number != 2 {
		t.Fatalf("replacement wrote version %d of %s, want version 2 of %s", later.Version.Number, later.Artifact.ID, doc.ID)
	}

	path := "/api/v1/artifacts/" + doc.ID + "/versions/1"
	tree := apitest.TreeAt(t, handler, path, "markdown_tree")
	var root apitest.FootnotedTreeNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatal(err)
	}
	if root.Type != "doc" || len(root.Content) < 1 || root.Content[0].Type != "frontmatter" ||
		len(root.Content[0].Content) != 1 || root.Content[0].Content[0].Text != front {
		t.Fatalf("opened version 1 tree = %s, want its front matter %q", tree, front)
	}
	id, _ := root.Content[0].Attrs["blockId"].(string)
	if id == "" {
		t.Fatalf("opened version 1 front matter has no blockId: %s", tree)
	}
	block := refs.BlockRef("dispatch://"+issue+"/artifact/"+doc.Slug, id)
	source := block + "@v1"
	graph := apitest.GraphEdges(t, handler, url.Values{"to": {source}}).Node
	if graph.BlockID != id || graph.Pin == nil || graph.Pin.Ref != source || graph.Pin.Version != 1 || graph.Pin.Text != front {
		t.Fatalf("read source %s: node=%+v pin=%+v, want %q from version 1", source, graph, graph.Pin, front)
	}

	targetPath := apitest.ReferenceTargetsOf(source, block+"@v2")
	preview := testserver.ListRead(t, handler, targetPath, apitest.ListReadOptions{Trees: true})
	apitest.WantStatus(t, "preview saved front matter", preview, http.StatusOK)
	targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, preview).Targets
	if len(targets) != 2 || targets[0].Ref != source || targets[0].Gone || targets[0].Pin == nil ||
		targets[0].Pin.Text != front || !targets[1].Gone || targets[1].Pin != nil {
		t.Fatalf("front matter previews = %+v, want %q from %s only", targets, front, source)
	}
	if shown := apitest.ReadFootnotedTree(t, json.RawMessage(targets[0].Pin.TextTree)).Text; shown != front {
		t.Fatalf("preview tree text = %q, want the full front matter %q", shown, front)
	}
}

func TestTheReferencesReadCarriesTheFootnoteReferencesTheDocumentHolds(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	const paragraph = "A plain paragraph reads the note[^k1] too."
	code := "```\nThe call [^k1] in code.\n" + strings.Repeat("Then ship it.\n", 40) + "```"
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md",
		"Intro paragraph.\n\n"+paragraph+"\n\n"+code+"\n\n"+apitest.FootnoteDefinedOutside)
	blocks := testserver.BlockIDsByText(t, handler, notes.ID)
	paragraphID, codeID := blocks[paragraph], blocks[code]
	if paragraphID == "" || codeID == "" {
		t.Fatalf("the notes list the blocks %v, want their paragraph %q and their code block", blocks, paragraph)
	}
	if stored := apitest.StoredBlockText(t, database, notes.ID, paragraphID); strings.Contains(stored, "]:") {
		t.Fatalf("the paragraph's stored text %q holds a footnote definition, want the call alone", stored)
	}
	notesRef := "dispatch://" + issue.Key + "/artifact/" + notes.Slug
	paragraphRef := refs.BlockRef(notesRef, paragraphID)
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Read "+paragraphRef+".")
	reference := &apitest.FootnotedReference{Label: "k1", Follows: "A plain paragraph reads the note"}
	around := []string{"A plain paragraph reads the note", " too."}

	apitest.RequireFootnotedTree(t, "the node's text_tree",
		apitest.TreeAt(t, handler, "/api/v1/references?"+url.Values{"to": {paragraphRef}}.Encode(), "node.text_tree"),
		reference, around...)
	apitest.RequireFootnotedTree(t, "the comment's edge's excerpt",
		apitest.TreeAt(t, handler, "/api/v1/references?"+url.Values{
			"from": {"dispatch://" + issue.Key + "/comment/" + comment.ID}, "kind": {"mentions"},
		}.Encode(), "edges.0.excerpt.text_tree"),
		reference, around...)

	cutter := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Read "+refs.BlockRef(notesRef, codeID)+".")
	cutRead := "/api/v1/references?" + url.Values{
		"from": {"dispatch://" + issue.Key + "/comment/" + cutter.ID}, "kind": {"mentions"},
	}.Encode()
	cut := apitest.DecodeBody[struct {
		Edges []struct {
			Excerpt *graphkit.GraphExcerptReadForTest `json:"excerpt"`
		} `json:"edges"`
	}](t, apitest.TreesRequest(t, handler, cutRead, true)).Edges
	if len(cut) != 1 || cut[0].Excerpt == nil || !strings.Contains(cut[0].Excerpt.Text, "[^k1]") ||
		strings.HasSuffix(cut[0].Excerpt.Text, "```") {
		t.Fatalf("the code block's edges = %#v, want one whose excerpt writes the call and stops before the closing fence", cut)
	}
	apitest.RequireDisplayTree(t, handler, cutRead, "edges.0.excerpt.text", "edges.0.excerpt.text_tree")

	testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Intro paragraph.\n\n"+paragraph+"\n")
	apitest.RequireFootnotedTree(t, "the pin's text_tree",
		apitest.TreeAt(t, handler, "/api/v1/references?"+url.Values{"to": {paragraphRef + "@v1"}}.Encode(), "node.pin.text_tree"),
		reference, around...)
}

func TestTheReferencesReadDrawsABlockInAListItemOrAQuoteAsItsDocumentDoes(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	const words, olderWords = "shearwater", "fulmar"
	placed := uploadBlocksInContainers(t, handler, database, issue.Key, words, blocksInContainers(words))
	requireAmbiguousBlocks(t, handler, database, placed)
	node := func(t *testing.T, reference string) graph.GraphNodeReadForTest {
		t.Helper()
		return apitest.DecodeBody[graph.GraphReferencesReadForTest](t, apitest.TreesRequest(t, handler,
			"/api/v1/references?"+url.Values{"to": {reference}}.Encode(), true)).Node
	}
	twinTrees := func(t *testing.T, placed placedBlocks) []json.RawMessage {
		t.Helper()
		twins := make([]json.RawMessage, len(placed.rows))
		for index, row := range placed.rows {
			twin := node(t, placed.twins[index])
			if twin.Text != row.bare || twin.TextTree == nil {
				t.Fatalf("%s: the twin's node is %#v, want its text %q with its text_tree", row.name, twin.GraphNode, row.bare)
			}
			twins[index] = json.RawMessage(twin.TextTree)
		}
		return twins
	}
	pinned := func(t *testing.T, row blockInContainers, block string, twin json.RawMessage) json.RawMessage {
		t.Helper()
		pin := node(t, block+"@v1").Pin
		if pin == nil || pin.Version != 1 || pin.Text != row.Stored() || pin.State != "unchanged" || pin.TextTree == nil {
			t.Fatalf("the node of %s@v1 carries the pin %#v, want version 1's stored text %q, unchanged since, with its text_tree",
				block, pin, row.Stored())
		}
		requireTreeWithoutPrefix(t, "the pin's text_tree", row, json.RawMessage(pin.TextTree), twin, false)
		return json.RawMessage(pin.TextTree)
	}

	twins := twinTrees(t, placed)
	for index, row := range placed.rows {
		t.Run(row.name, func(t *testing.T) {
			read := node(t, placed.blocks[index])
			if read.Text != row.Stored() || read.TextTree == nil {
				t.Fatalf("the node is %#v, want the block's stored text %q with its text_tree", read.GraphNode, row.Stored())
			}
			requireTreeWithoutPrefix(t, "the node's text_tree", row, json.RawMessage(read.TextTree), twins[index], false)
		})
	}

	if version := testserver.EditIssueDocument(t, handler, issue.Key, placed.document.Slug, []map[string]any{
		{"op": "replace", "find": words + " paragraph opens with these words", "with": words + " paragraph opens with other words"},
	}); version.Number != 2 {
		t.Fatalf("the edit wrote version %d, want 2", version.Number)
	}
	first, seventh, twelfth := placed.rows[0], placed.rows[6], placed.rows[8]
	t.Run("row 1 at @v1: the pin of "+strings.TrimPrefix(first.name, "row 1: "), func(t *testing.T) {
		pinned(t, first, placed.blocks[0], twins[0])
	})
	t.Run("row 9: the pin at @v1 of "+strings.TrimPrefix(seventh.name, "row 7: "), func(t *testing.T) {
		pinned(t, seventh, placed.blocks[6], twins[6])
	})
	t.Run("row 13: the pin at @v1 of "+strings.TrimPrefix(twelfth.name, "row 12: "), func(t *testing.T) {
		pinned(t, twelfth, placed.blocks[8], twins[8])
	})

	older := uploadBlocksInContainers(t, handler, database, issue.Key, olderWords, []blockInContainers{
		listInAListItem(olderWords, "row 10", "row 10: the pin of a list nested in a list item at a version older than the parent tuples' history"),
	})
	olderTwins := twinTrees(t, older)
	putBlocksBeforeTheStore(t, database, older.document.ID)
	if version := testserver.EditIssueDocument(t, handler, issue.Key, older.document.Slug, []map[string]any{
		{"op": "replace", "find": olderWords + " outer item of row 10", "with": olderWords + " outer item of row 10 once more"},
	}); version.Number != 2 {
		t.Fatalf("the edit of row 10's document wrote version %d, want 2", version.Number)
	}
	requireParentsAfterVersionOne(t, database, older.document.ID)
	tenth := older.rows[0]
	t.Run(tenth.name, func(t *testing.T) {
		pinned(t, tenth, older.blocks[0], olderTwins[0])
	})

	const latestWords = "razorbill"
	latest := uploadBlocksInContainers(t, handler, database, issue.Key, latestWords, []blockInContainers{
		listCallingTheNoteInAListItem(latestWords, "row 11",
			"row 11: the pin at the latest version, older than the parent tuples' history, of a list nested in a list item, read after the block at version 0"),
	})
	latestTwins := twinTrees(t, latest)
	putBlocksBeforeTheStore(t, database, latest.document.ID)
	requireLatestVersionOneWithNoParents(t, database, latest.document.ID)
	eleventh := latest.rows[0]
	t.Run(eleventh.name, func(t *testing.T) {
		if read := node(t, latest.blocks[0]); read.Text != eleventh.Stored() || read.Pin != nil {
			t.Fatalf("the node of %s is %#v, want the block's stored text %q with no pin", latest.blocks[0], read.GraphNode, eleventh.Stored())
		}
		tree := pinned(t, eleventh, latest.blocks[0], latestTwins[0])
		want := make([]apitest.FootnotedReference, len(eleventh.items))
		for index, item := range eleventh.items {
			want[index] = apitest.FootnotedReference{Label: "1", Follows: strings.TrimSuffix(item, " the note.")}
		}
		if read := apitest.ReadFootnotedTree(t, tree); !slices.Equal(read.References, want) || read.Definitions != 0 || read.StandIns != 0 {
			t.Errorf("the pin's text_tree holds the footnote references %+v, %d footnote definitions and %d texts of the stand-in's x, want %+v and none:\n\t%s",
				read.References, read.Definitions, read.StandIns, want, tree)
		}
	})
}

func putBlocksBeforeTheStore(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	var refKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref_key of %s: %v", artifactID, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin taking the store's rows of the blocks of %s away: %v", refKey, err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`update document_blocks set node_kind = null, node_address = null, parent_block_id = null where artifact_id = $1`,
		`update block_refs set node_kind = null, node_address = null where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, artifactID); err != nil {
			t.Fatalf("take the node columns off the rows of %s: %v", refKey, err)
		}
	}
	for _, statement := range []string{
		`delete from graph_tuples where from_kind = $1 and starts_with(from_id, $2)`,
		`delete from graph_nodes where kind = $1 and starts_with(id, $2)`,
	} {
		if _, err := tx.Exec(ctx, statement, refs.BlockNodeKind, refKey+"#"); err != nil {
			t.Fatalf("take the store's rows of the blocks of %s away: %v", refKey, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit taking the store's rows of the blocks of %s away: %v", refKey, err)
	}
}

func requireParentsAfterVersionOne(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	var before, all int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where t.at <= v.created_at), count(*)
		from artifacts a
		join artifact_versions v on v.artifact_id = a.id and v.number = 1
		join graph_tuples t on t.from_kind = $2 and starts_with(t.from_id, a.ref_key || '#') and t.kind = $3
		where a.id = $1
	`, artifactID, refs.BlockNodeKind, graphstore.TuplePartOf).Scan(&before, &all); err != nil {
		t.Fatalf("count the part_of tuples of the blocks of %s: %v", artifactID, err)
	}
	if before != 0 || all == 0 {
		t.Fatalf("the store holds %d part_of tuples of the blocks of %s, %d of them dated at or before version 1's time, want some and none so dated",
			all, artifactID, before)
	}
}

func listCallingTheNoteInAListItem(words, row, name string) blockInContainers {
	read, written := make([]string, 2), make([]string, 2)
	for index, item := range []string{"b", "c"} {
		calls := "The " + words + " item " + item + " of " + row + " calls"
		read[index], written[index] = calls+" the note.", calls+"[^1] the note."
	}
	return blockInContainers{name: name, opener: "- The " + words + " outer item of " + row + ".\n  ", prefix: "  ",
		items: read, bare: "- " + strings.Join(written, "\n- ")}
}

func requireLatestVersionOneWithNoParents(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	var latest, parents int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select max(v.number) from artifact_versions v where v.artifact_id = a.id),
		       (select count(*) from graph_tuples t
		        where t.from_kind = $2 and starts_with(t.from_id, a.ref_key || '#') and t.kind = $3)
		from artifacts a
		where a.id = $1
	`, artifactID, refs.BlockNodeKind, graphstore.TuplePartOf).Scan(&latest, &parents); err != nil {
		t.Fatalf("read the latest version and the part_of tuples of the blocks of %s: %v", artifactID, err)
	}
	if latest != 1 || parents != 0 {
		t.Fatalf("the latest version of %s is %d and the store holds %d part_of tuples of its blocks, want version 1 and none",
			artifactID, latest, parents)
	}
}

func TestTheReferencesReadReadsTheNotesOfAtMostSixteenDocuments(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	const paragraph = "The pinned paragraph reads the note[^k1] too."
	pinned := testserver.UploadIssueDocument(t, handler, issue.Key, "pinned.md",
		"The pinned intro.\n\n"+paragraph+"\n\n[^k1]: The pinned note.\n")
	paragraphID := testserver.BlockIDsByText(t, handler, pinned.ID)[paragraph]
	if paragraphID == "" {
		t.Fatalf("the pinned document lists no block for its paragraph %q", paragraph)
	}
	paragraphRef := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+pinned.Slug, paragraphID)
	if version := testserver.EditIssueDocument(t, handler, issue.Key, pinned.Slug, []map[string]any{
		{"op": "replace", "find": "The pinned intro.", "with": "The pinned intro, rewritten."},
	}); version.Number != 2 {
		t.Fatalf("the edit wrote version %d, want 2", version.Number)
	}
	mentions := map[string]bool{}
	for index := 1; index <= 15; index++ {
		words := "Mention " + strconv.Itoa(index) + " reads the note"
		mentions[words] = false
		testserver.UploadIssueDocument(t, handler, issue.Key, "mention-"+strconv.Itoa(index)+".md",
			words+"[^k1] and cites "+paragraphRef+".\n\n[^k1]: The note of mention "+strconv.Itoa(index)+".\n")
	}

	read := apitest.DecodeBody[graph.GraphReferencesReadForTest](t, apitest.TreesRequest(t, handler,
		"/api/v1/references?"+url.Values{"to": {paragraphRef + "@v1"}}.Encode(), true))
	if read.Node.Text != paragraph || read.Node.TextTree == nil {
		t.Fatalf("the node = %#v, want the paragraph %q with its text_tree", read.Node, paragraph)
	}
	apitest.RequireFootnotedTree(t, "the node's text_tree", json.RawMessage(read.Node.TextTree),
		&apitest.FootnotedReference{Label: "k1", Follows: "The pinned paragraph reads the note"}, "The pinned paragraph reads the note", " too.")
	if len(read.Edges) != len(mentions) {
		t.Fatalf("the read answered %d edges, want the %d mentions", len(read.Edges), len(mentions))
	}
	for index, edge := range read.Edges {
		excerpt := edge.Excerpt
		if excerpt == nil || excerpt.TextTree == nil || strings.Contains(excerpt.Text, "]:") {
			t.Fatalf("edge %d's excerpt = %#v, want a mention's paragraph with no footnote definition, with its text_tree", index, excerpt)
		}
		words, _, called := strings.Cut(excerpt.Text, "[^k1]")
		if seen, mention := mentions[words]; !called || !mention || seen {
			t.Fatalf("edge %d's excerpt %q calls k1 after no mention's words, or after those of a mention an earlier edge answered", index, excerpt.Text)
		}
		mentions[words] = true
		apitest.RequireFootnotedTree(t, "edge "+strconv.Itoa(index)+"'s excerpt "+strconv.Quote(excerpt.Text), json.RawMessage(excerpt.TextTree),
			&apitest.FootnotedReference{Label: "k1", Follows: words}, words, " and cites ")
	}

	pin := read.Node.Pin
	if pin == nil || pin.Version != 1 || !strings.Contains(pin.Text, "[^k1]") || pin.TextTree == nil {
		t.Fatalf("the node's pin = %#v, want version 1's text, which calls k1, with its text_tree", pin)
	}
	firstVersion := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+pinned.ID+"/versions/1", nil, "alice")
	if firstVersion.Code != http.StatusOK {
		t.Fatalf("read version 1: status=%d body=%s", firstVersion.Code, firstVersion.Body.String())
	}
	if markdown := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, firstVersion).Markdown; !strings.Contains(markdown, "[^k1]: ") {
		t.Fatalf("version 1 is %q, which defines no k1, so its pin would read the call as text however many documents a read reads", markdown)
	}
	apitest.RequireFootnotedTree(t, "the pin's text_tree, the seventeenth document's", json.RawMessage(pin.TextTree), nil, paragraph)
}

func TestTheReferencesReadParsesNoSeventeenthDocumentForAPinsContainers(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	const (
		firstLine  = "The first code line of the petrel item."
		secondLine = "The second code line of the petrel item."
		prefix     = "  "
	)
	code := prefix + firstLine + "\n" + prefix + secondLine
	stored := "```\n" + code + "\n" + prefix + "```"
	pinned := testserver.UploadIssueDocument(t, handler, issue.Key, "petrel-pinned.md",
		"- The petrel item holds code.\n\n"+prefix+stored+"\n\n[^k1]: The note of the petrel item.\n")
	codeID := testserver.BlockIDsByText(t, handler, pinned.ID)[stored]
	if codeID == "" {
		t.Fatalf("the pinned document lists no block whose text is the code block %q", stored)
	}
	if text := apitest.StoredBlockText(t, database, pinned.ID, codeID); text != stored {
		t.Fatalf("the code block's stored text is %q, want %q, its lines after the first carrying the list item's %q", text, stored, prefix)
	}
	codeRef := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+pinned.Slug, codeID)

	putBlocksBeforeTheStore(t, database, pinned.ID)
	calling := strings.TrimSuffix(firstLine, ".") + "[^k1]."
	if version := testserver.EditIssueDocument(t, handler, issue.Key, pinned.Slug, []map[string]any{
		{"op": "replace", "find": firstLine, "with": calling},
	}); version.Number != 2 {
		t.Fatalf("the edit wrote version %d, want 2", version.Number)
	}
	requireParentsAfterVersionOne(t, database, pinned.ID)
	latest := strings.Replace(stored, firstLine, calling, 1)
	if text := apitest.StoredBlockText(t, database, pinned.ID, codeID); text != latest {
		t.Fatalf("the code block %s's stored text after the edit is %q, want %q", codeID, text, latest)
	}
	if text := readBlockTexts(t, database, pinned.ID, 1)[codeID]; text == nil || *text != stored || strings.Contains(*text, "[^") {
		t.Fatalf("version 1 records another text than %q for the code block %s, or none, want that text, which calls no note", stored, codeID)
	}

	mentions := map[string]bool{}
	for index := 1; index <= 15; index++ {
		words := "The petrel mention " + strconv.Itoa(index) + " reads the note"
		mentions[words] = false
		testserver.UploadIssueDocument(t, handler, issue.Key, "petrel-mention-"+strconv.Itoa(index)+".md",
			words+"[^k1] and cites "+codeRef+".\n\n[^k1]: The note of the petrel mention "+strconv.Itoa(index)+".\n")
	}

	read := apitest.DecodeBody[graph.GraphReferencesReadForTest](t, apitest.TreesRequest(t, handler,
		"/api/v1/references?"+url.Values{"to": {codeRef + "@v1"}}.Encode(), true))
	if read.Node.Text != latest || read.Node.TextTree == nil {
		t.Fatalf("the node = %#v, want the code block's stored text %q, which writes the call in its code, with its text_tree",
			read.Node.GraphNode, latest)
	}
	if len(read.Edges) != len(mentions) {
		t.Fatalf("the read answered %d edges, want the %d mentions", len(read.Edges), len(mentions))
	}
	for index, edge := range read.Edges {
		excerpt := edge.Excerpt
		if excerpt == nil || excerpt.TextTree == nil || strings.Contains(excerpt.Text, "]:") {
			t.Fatalf("edge %d's excerpt = %#v, want a mention's paragraph with no footnote definition, with its text_tree", index, excerpt)
		}
		words, _, called := strings.Cut(excerpt.Text, "[^k1]")
		if seen, mention := mentions[words]; !called || !mention || seen {
			t.Fatalf("edge %d's excerpt %q calls k1 after no mention's words, or after those of a mention an earlier edge answered", index, excerpt.Text)
		}
		mentions[words] = true
		apitest.RequireFootnotedTree(t, "edge "+strconv.Itoa(index)+"'s excerpt "+strconv.Quote(excerpt.Text), json.RawMessage(excerpt.TextTree),
			&apitest.FootnotedReference{Label: "k1", Follows: words}, words, " and cites ")
	}

	pin := read.Node.Pin
	if pin == nil || pin.Version != 1 || pin.Text != stored || strings.Contains(pin.Text, "[^") || pin.TextTree == nil {
		t.Fatalf("the node's pin = %#v, want version 1's stored text %q, which calls no note, with its text_tree", pin, stored)
	}
	got := apitest.SameShape(t, json.RawMessage(pin.TextTree))
	alone := apitest.SameShape(t, pmdoc.DisplayJSONWithout(pin.Text, pmdoc.DisplayLatest, nil))
	unprefixed := apitest.SameShape(t, pmdoc.DisplayJSONWithout(apicore.WithoutPrefixForTest(pin.Text, prefix), pmdoc.DisplayLatest, nil))
	if !bytes.Equal(got, alone) {
		t.Errorf("the pin's text_tree, the seventeenth document's, is\n\t%s\nwant the tree of its stored text %q alone, as a block whose containers the block index does not record\n\t%s",
			got, pin.Text, alone)
	}
	var root apitest.FootnotedTreeNode
	if err := json.Unmarshal(got, &root); err != nil {
		t.Fatalf("decode the pin's text_tree %s: %v", got, err)
	}
	if held := apitest.ReadFootnotedTree(t, got).Text; len(root.Content) != 1 || root.Content[0].Type != "code_block" || held != code {
		t.Errorf("the pin's text_tree holds the text %q, want one code block whose code is %q, each line keeping the list item's %q:\n\t%s",
			held, code, prefix, got)
	}
	if bytes.Equal(got, unprefixed) {
		t.Errorf("the pin's text_tree is\n\t%s\nthe tree of its stored text with the list item's %q taken off, which a seventeenth parse, of version 1's markdown, draws; want the tree of its stored text alone\n\t%s",
			got, prefix, alone)
	}
}

func TestAPinnedReferenceWhoseTextReturnedIsUnchanged(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Intro paragraph.\n\nP says one thing.\n")
	paragraphRef := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)["P says one thing."])
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "P says one thing.", "with": "P says another thing."}})
	back := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "P says another thing.", "with": "P says one thing."}})

	for version, want := range map[int]model.BlockPin{
		1: {Version: 1, Text: "P says one thing.", State: "unchanged"},
		2: {Version: 2, Text: "P says another thing.", State: "changed"},
	} {
		want.Ref = paragraphRef + "@v" + strconv.Itoa(version)
		node := apitest.GraphEdges(t, handler, url.Values{"to": {want.Ref}}).Node
		if node.Pin == nil || !reflect.DeepEqual(*node.Pin, want) ||
			node.ChangedVersion != back.Number || node.Text != "P says one thing." {
			t.Fatalf("node pinned to version %d = %#v (pin %#v), want pin %#v and changed in version %d", version, node, node.Pin, want, back.Number)
		}
	}
}

func TestAPinnedReferenceToADeletedBlockSaysItWasRemoved(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	specRef := "dispatch://" + issue.Key + "/spec"
	apitest.CreateReferenceAPIComment(t, handler, issue.Key, "Decided in "+blockRef+"@v2.")
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it now."}})
	deleted := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})

	response := apitest.GraphRequest(t, handler, url.Values{"to": {blockRef + "@v2"}})
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"edges":[]`) {
		t.Fatalf("pinned read of the deleted block: status=%d body=%s, want 200 with no edges", response.Code, response.Body.String())
	}
	issueKey := issue.Key
	alice := []model.Actor{{Kind: "user", ID: "alice", Proven: true}}
	madeAt, removedAt := apitest.VersionOf(t, database, issue.PrimaryArtifactID, 1).CreatedAt, apitest.VersionOf(t, database, issue.PrimaryArtifactID, deleted.Number).CreatedAt
	want := model.GraphNode{
		Kind: "block", ID: issue.Key + "/spec#ship_it", BlockID: "ship_it", IssueKey: &issueKey, Project: "CORE", Ref: blockRef, Document: specRef,
		MadeBy: alice, MadeAt: &madeAt, ChangedBy: alice, ChangedAt: &removedAt,
		Parent: &model.NodeParent{Kind: "artifact", ID: issue.PrimaryArtifactID, Ref: specRef,
			NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}, ParentVersion: new(deleted.Number - 1),
		State: graphstore.StateGone, Visibility: graphstore.VisibilityProject,
		Pin: &model.BlockPin{Version: 2, Ref: blockRef + "@v2", Text: apitest.ShipIt("Ship it now."), State: "removed", RemovedVersion: deleted.Number},
	}
	got := apitest.DecodeBody[model.GraphReferences](t, response).Node
	normalizeAt(t, "removed block made_at", &got.MadeAt, want.MadeAt)
	normalizeAt(t, "removed block changed_at", &got.ChangedAt, want.ChangedAt)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pinned node of the deleted block = %#v (pin %#v), want %#v (pin %#v)", got, got.Pin, want, want.Pin)
	}
	requireReferenceNotFound(t, handler, url.Values{"to": {blockRef}}, `no block "ship_it" in `+specRef)

	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": apitest.ShipIt("Ship it now.")}})
	for version, state := range map[int]string{1: "changed", 2: "unchanged"} {
		read := apitest.GraphEdges(t, handler, url.Values{"to": {blockRef + "@v" + strconv.Itoa(version)}})
		if read.Node.Pin == nil || read.Node.Pin.State != state || len(read.Edges) != 1 {
			t.Fatalf("restored block pinned to version %d = %#v (pin %#v), want %s with the comment's link", version, read.Node, read.Node.Pin, state)
		}
	}
}

func TestAPinnedReferenceAnswers404ForAVersionItCannotRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Intro paragraph.\n")
	specRef := "dispatch://" + issue.Key + "/spec"
	blockRef := specRef + "#b-ship%5Fit"
	added := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": apitest.ShipIt("Ship it.")}})
	if pin := apitest.GraphEdges(t, handler, url.Values{"to": {blockRef + "@v" + strconv.Itoa(added.Number)}}).Node.Pin; pin == nil || pin.State != "unchanged" {
		t.Fatalf("pin to the version that added the block = %#v, want unchanged", pin)
	}
	unindexed := added.Number + 1
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, $2, markdown, authors from artifact_versions where artifact_id = $1 and number = $3
	`, issue.PrimaryArtifactID, unindexed, added.Number); err != nil {
		t.Fatalf("write a version as an older build would: %v", err)
	}

	requireReferenceNotFound(t, handler, url.Values{"to": {blockRef + "@v9"}}, "no version 9 of "+specRef)
	requireReferenceNotFound(t, handler, url.Values{"to": {blockRef + "@v" + strconv.Itoa(unindexed)}},
		"version "+strconv.Itoa(unindexed)+" of "+specRef+" has no record of its blocks; the earliest is version 1")
	requireReferenceNotFound(t, handler, url.Values{"to": {blockRef + "@v1"}}, `no block "ship_it" in `+specRef+` at version 1`)
}

func TestAPinPastEveryVersionNumberAnswers404(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	specRef := "dispatch://" + issue.Key + "/spec"
	for _, version := range []string{"2147483648", "9223372036854775807"} {
		for _, direction := range []string{"to", "from"} {
			requireReferenceNotFound(t, handler, url.Values{direction: {blockRef + "@v" + version}}, "no version "+version+" of "+specRef)
		}
	}
}

func TestABlockReferenceAtTheTargetBoundIsWrittenAndRead(t *testing.T) {
	t.Parallel()
	_, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cites a block at the target bound", "Context paragraph.\n")
	name := apitest.RandomBlockID(t, text.MaxTargetBytes-len(issue.Key+"/-md#x")) + ".md"
	apitest.StoreDocumentPastTheGraphsBound(t, database, issue.Key, name)
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": name, "content": apitest.BoundCallout("x"),
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the cited document: status=%d body=%.400s", uploaded.Code, uploaded.Body.String())
	}
	cited := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	if target := issue.Key + "/" + cited.Slug + "#x"; len(target) != text.MaxTargetBytes {
		t.Fatalf("the target id is %d bytes, want the bound %d", len(target), text.MaxTargetBytes)
	}
	block := "dispatch://" + issue.Key + "/artifact/" + cited.Slug + "#b-x"

	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+block+".")
	citerRef := "dispatch://" + issue.Key + "/artifact/citer-md"
	if citer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "citer.md", "content": "This document cites " + block + ".\n",
	}, "alice"); citer.Code != http.StatusCreated {
		t.Fatalf("upload a document citing the block: status=%d body=%.400s", citer.Code, citer.Body.String())
	}

	edges := apitest.GraphEdges(t, handler, url.Values{"to": {block}}).Edges
	var fromComment, fromCiter bool
	for _, edge := range edges {
		fromComment = fromComment || apitest.BlockOf(edge.Node, "comment", comment.ID)
		fromCiter = fromCiter || edge.Node.Kind == "block" && edge.Node.Document == citerRef
	}
	if len(edges) != 2 || !fromComment || !fromCiter {
		t.Fatalf("links to the block = %#v, want the comment's and the citing document's block's", edges)
	}
	for _, direction := range []string{"to", "from"} {
		if read := apitest.GraphRequest(t, handler, url.Values{direction: {block + "y"}}); read.Code != http.StatusNotFound || apitest.ResponseCode(t, read) != "NOT_FOUND" {
			t.Fatalf("?%s= a block no version holds, one byte past the bound: status=%d body=%.400s, want 404 NOT_FOUND", direction, read.Code, read.Body.String())
		}
	}
}
