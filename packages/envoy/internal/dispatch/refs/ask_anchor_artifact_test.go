package refs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// insertAnchoredReferenceAsk records an ask anchored on anchorArtifactID, whatever that text is,
// optionally naming an ask block on blockArtifactID. The anchor is written as the server writes
// one, so the only difference between the rows a test seeds is the artifact_id it holds.
func insertAnchoredReferenceAsk(t *testing.T, tx pgx.Tx, id, issueKey, anchorArtifactID string, blockArtifactID *string) string {
	t.Helper()
	anchor, err := json.Marshal(model.Anchor{ArtifactID: anchorArtifactID, MarkID: id, Version: 1, Quote: "brown"})
	if err != nil {
		t.Fatalf("encode the ask's anchor: %v", err)
	}
	if _, err := tx.Exec(context.Background(), `
		insert into asks (id, issue_key, author, question, anchor, block_artifact_id)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'Anchored ask', $3, $4)
	`, id, issueKey, anchor, blockArtifactID); err != nil {
		t.Fatalf("insert the ask anchored on %q: %v", anchorArtifactID, err)
	}
	return id
}

// An ask an earlier release could store holds an anchor artifact_id that is not a uuid beside a
// block_artifact_id: asks_anchor_artifact (migration 0032) casts the anchor only where
// block_artifact_id is null, so an ask carrying both columns holds an artifact_id no index has
// ever cast. loadAskNodes guards its cast with store.CastableUUID, so that row reads rather than
// answering SQLSTATE 22P02 for the whole read: an artifact_id that casts to no uuid names no
// document, so the ask belongs to its ask block's document, as it would with no artifact_id at
// all and as both search arms link it, at that branch's version - none here, since Dispatch has
// recorded no text of the block and so does not know the version that first held it. The ask
// anchored canonically beside it keeps the document parent and version it had.
func TestAskNodeAnswersOverAnAnchorArtifactIDThatDoesNotCast(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	specID, specRefKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	blockID, _ := createReferenceArtifact(t, tx, "", "CORE", "handbook-md")
	canonical := insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000a1", "CORE-1", specID, nil)
	uncastable := insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000a2", "CORE-1", "not-a-uuid", &blockID)

	node, found, err := Node(ctx, tx, model.Actor{}, "ask", canonical, false)
	if err != nil || !found {
		t.Fatalf("read the canonically anchored ask node: found=%t err=%v", found, err)
	}
	wantParent := model.NodeParent{Kind: "artifact", ID: specID, Ref: "dispatch://" + specRefKey}
	if node.Parent == nil || *node.Parent != wantParent {
		t.Fatalf("canonically anchored ask parent = %#v, want %#v", node.Parent, wantParent)
	}
	if node.ParentVersion == nil || *node.ParentVersion != 1 {
		t.Fatalf("canonically anchored ask parent version = %v, want the anchored version 1", node.ParentVersion)
	}

	node, found, err = Node(ctx, tx, model.Actor{}, "ask", uncastable, false)
	if err != nil || !found {
		t.Fatalf("read the ask whose anchor artifact_id does not cast: found=%t err=%v", found, err)
	}
	wantBlock := model.NodeParent{Kind: "artifact", ID: blockID, Ref: "dispatch://CORE/artifact/handbook-md"}
	if node.Parent == nil || *node.Parent != wantBlock {
		t.Fatalf("uncastable anchor ask parent = %#v, want its ask block's document %#v", node.Parent, wantBlock)
	}
	if node.ParentVersion != nil {
		t.Fatalf("uncastable anchor ask parent version = %v, want none: the anchor's version is not this document's", *node.ParentVersion)
	}
}

// The addresses the project rule reads are text: a graph_edges row holds the address its writer
// wrote, and no migration holds an ask, a comment, a message or a result id to a uuid. So
// seenKindSQL casts each through store.CastableUUID, and an address in no uuid spelling resolves
// to no row and is a node nobody sees - rather than raising SQLSTATE 22P02, which would refuse
// every node the one statement asked about, the ones the viewer does see among them.
//
// Control: take the guard off seenKindSQL's item arm (`seenItemSQL(ItemKind(kind),
// "("+address+")::uuid", param)`, as it read before): keepSeen answers SQLSTATE 22P02 for the
// pair, and the line "read which nodes the viewer sees" fails with that error.
func TestANodeIDThatCastsToNoUUIDIsSeenByNobody(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	specID, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	ask := insertAnchoredReferenceAsk(t, tx, "00000000-0000-4000-8000-0000000000b1", "CORE-1", specID, nil)
	const uncastable = "not-a-uuid"
	nodes := map[[2]string]resolvedNode{
		{string(ItemAsk), ask}:        {GraphNode: model.GraphNode{Kind: string(ItemAsk), ID: ask}},
		{string(ItemAsk), uncastable}: {GraphNode: model.GraphNode{Kind: string(ItemAsk), ID: uncastable}},
	}
	// A restricted member of CORE: a viewer no arm of the clause answers without reading the
	// row, so the statement reads both addresses.
	viewer := model.Viewer{Restricted: true, Sees: []string{"CORE"}}
	if err := keepSeen(ctx, tx, viewer, false, nodes); err != nil {
		t.Fatalf("read which nodes the viewer sees: %v", err)
	}
	if _, kept := nodes[[2]string{string(ItemAsk), ask}]; !kept {
		t.Errorf("the ask of the project the viewer sees was dropped, want it kept: the statement answered %v", nodes)
	}
	if _, kept := nodes[[2]string{string(ItemAsk), uncastable}]; kept {
		t.Errorf("the ask address %q, which casts to no uuid, was kept, want a node nobody sees", uncastable)
	}
}
