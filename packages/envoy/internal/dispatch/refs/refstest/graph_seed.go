package refstest

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GraphArmFixture struct {
	Table, FromKind, FromID, Kind, ToKind, ToID, SourceProject, TargetProject string
}

// OnItsOwnItem is true of an arm from a question or a comment to its own document, or to the question or comment that
// it answers. Both ends are of one issue or of one project's document, so a project hides the two together.
func (arm GraphArmFixture) OnItsOwnItem() bool {
	return (arm.FromKind == "ask" || arm.FromKind == "comment") &&
		slices.Contains([]string{"anchored_to", "owned_by", "replies_to", "answers"}, arm.Kind)
}

type BacklinkFixture struct {
	ManyArms, HeldOnce, HeldTwice, RemovedBlock, AskPart, CommentBlock string
	specID, specRef, notesID, notesRef                                 string
}

// SeedBacklinks keeps the SQL of its row writes in graph-seed/*.sql because Go shares no _test.go
// file across packages, and the writer rules of internal/lint hold the SQL in every other Go file
// to the write paths of the server.
func SeedBacklinks(t testing.TB, database *store.Store) BacklinkFixture {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer tx.Rollback(ctx)

	createReferenceProject(t, tx, "CORE")
	for number, issue := range []struct {
		key    string
		parent *string
	}{
		{key: "CORE-1"},
		{key: "CORE-2", parent: new("CORE-1")},
		{key: "CORE-3"},
		{key: "CORE-4"},
	} {
		execFixture(t, tx, "create "+issue.key, graphSeedSQL(t, "issue"), issue.key, number+1, issue.parent)
	}
	execFixture(t, tx, "block CORE-1", graphSeedSQL(t, "issue-blocked-by"))

	specID, specRef := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	_, notesRef := createReferenceArtifact(t, tx, "", "CORE", "notes")
	var notesID string
	if err := tx.QueryRow(ctx, `select id::text from artifacts where ref_key = $1`, notesRef).Scan(&notesID); err != nil {
		t.Fatalf("read the notes document's id: %v", err)
	}

	anchoredAsk := scanFixture(t, tx, "create the anchored ask", graphSeedSQL(t, "anchored-ask"), notesID)
	execFixture(t, tx, "create the owned ask", graphSeedSQL(t, "owned-ask"), notesID)
	execFixture(t, tx, "create the anchored comment", graphSeedSQL(t, "anchored-comment"), notesID)
	ownedComment := scanFixture(t, tx, "create the owned comment", graphSeedSQL(t, "owned-comment"), notesID)

	citingComment := scanFixture(t, tx, "create the reply comment", graphSeedSQL(t, "citing-reply"), ownedComment)
	execFixture(t, tx, "create the nested reply", graphSeedSQL(t, "nested-reply"), ownedComment, citingComment)
	execFixture(t, tx, "create the ask reply", graphSeedSQL(t, "ask-reply"), anchoredAsk)
	rootMessage := scanFixture(t, tx, "create the root message", graphSeedSQL(t, "root-message"))
	execFixture(t, tx, "create the message reply", graphSeedSQL(t, "message-reply"), rootMessage)

	execFixture(t, tx, "follow the anchored ask", graphSeedSQL(t, "ask-follower"), anchoredAsk)

	storedAsk := scanFixture(t, tx, "create the ask the store holds", graphSeedSQL(t, "stored-ask"), notesID)
	execFixture(t, tx, "state the ask the store holds", graphSeedSQL(t, "stored-ask-facts"), storedAsk, notesRef)
	execFixture(t, tx, "mark the ask the store holds", graphSeedSQL(t, "stored-ask-row-node"), storedAsk)
	execFixture(t, tx, "follow the ask the store holds", graphSeedSQL(t, "stored-ask-follower"), storedAsk)

	sourceID := scanFixture(t, tx, "create the architecture source", graphSeedSQL(t, "architecture-source"))
	snapshotID := scanFixture(t, tx, "create the architecture snapshot", graphSeedSQL(t, "architecture-snapshot"))
	for _, component := range []struct{ id, parent string }{{id: "core"}, {id: "api", parent: "core"}} {
		execFixture(t, tx, "create component "+component.id, graphSeedSQL(t, "component"), component.id, component.parent, snapshotID, sourceID)
	}
	execFixture(t, tx, "make api depend on core", graphSeedSQL(t, "component-depends"))
	execFixture(t, tx, "give CORE-1 components", graphSeedSQL(t, "issue-components"))
	execFixture(t, tx, "make CORE-1 affect core", graphSeedSQL(t, "issue-component-member"))

	specBlock := specRef + "#b1"
	notesBlock := notesRef + "#b1"
	for _, block := range []struct{ artifact, node string }{{artifact: specID, node: specBlock}, {artifact: notesID, node: notesBlock}} {
		execFixture(t, tx, "index a block of "+block.node, graphSeedSQL(t, "first-document-block"), block.artifact, block.node)
	}
	execFixture(t, tx, "cite the notes block from the spec block", graphSeedSQL(t, "document-block-mention"), specID, specBlock, notesBlock)
	execFixture(t, tx, "tie the ask the store holds to the notes block", graphSeedSQL(t, "document-block-shaped-ask"), specID, specBlock, notesBlock, storedAsk)

	blockComment := scanFixture(t, tx, "create the comment that holds blocks", graphSeedSQL(t, "block-comment"))
	for _, block := range []struct {
		id       string
		position *int
	}{{id: "b1", position: new(0)}, {id: "b2", position: new(1)}, {id: "b3"}} {
		execFixture(t, tx, "index comment block "+block.id, graphSeedSQL(t, "comment-block"), blockComment, block.id, block.position)
	}
	for _, reference := range []struct{ block, issue string }{
		{block: "b1", issue: "CORE-2"},
		{block: "b1", issue: "CORE-3"},
		{block: "b2", issue: "CORE-3"},
		{block: "b3", issue: "CORE-4"},
	} {
		execFixture(t, tx, "cite "+reference.issue+" from comment block "+reference.block, graphSeedSQL(t, "comment-block-mention"), blockComment, reference.block, reference.issue)
	}
	for _, issue := range []string{"CORE-2", "CORE-3", "CORE-4"} {
		insertReference(t, tx, "comment", blockComment, "issue", issue)
	}

	messageBlock := "message/" + rootMessage + "#b1"
	removedMessageBlock := "message/" + rootMessage + "#b2"
	for _, block := range []struct {
		id       string
		position *int
	}{{id: "b1", position: new(0)}, {id: "b2"}} {
		execFixture(t, tx, "index message block "+block.id, graphSeedSQL(t, "message-block"), rootMessage, block.id, block.position)
	}
	for _, block := range []string{"b1", "b2"} {
		execFixture(t, tx, "cite the notes document from message block "+block, graphSeedSQL(t, "message-block-mention"), rootMessage, block, notesRef)
	}

	commentBlock := "comment/" + blockComment + "#b1"
	removedCommentBlock := "comment/" + blockComment + "#b3"
	execFixture(t, tx, "reply to a comment block", graphSeedSQL(t, "comment-block-reply"), commentBlock)
	for _, block := range []string{messageBlock, removedMessageBlock} {
		execFixture(t, tx, "reply to message block "+block, graphSeedSQL(t, "message-block-reply"), block)
	}

	partedAsk := scanFixture(t, tx, "create the ask that holds parts", graphSeedSQL(t, "parted-ask"))
	askPart := "ask/" + partedAsk + "#b1"
	removedAskPart := "ask/" + partedAsk + "#b3"
	for _, part := range []struct {
		id       string
		position *int
	}{{id: "b1", position: new(0)}, {id: "b2", position: new(1)}, {id: "b3"}} {
		execFixture(t, tx, "index ask part "+part.id, graphSeedSQL(t, "ask-block"), partedAsk, part.id, part.position)
	}
	for _, part := range []string{"b1", "b3"} {
		execFixture(t, tx, "cite CORE-1 from ask part "+part, graphSeedSQL(t, "ask-block-mention"), partedAsk, part)
	}
	insertReference(t, tx, "ask", partedAsk, "issue", "CORE-1")
	for _, part := range []string{askPart, removedAskPart} {
		execFixture(t, tx, "reply to ask part "+part, graphSeedSQL(t, "ask-block-reply"), partedAsk, part)
	}

	for _, block := range []string{"b2", "b3"} {
		node := specRef + "#" + block
		execFixture(t, tx, "index spec block "+block, graphSeedSQL(t, "document-block"), specID, block, node)
		execFixture(t, tx, "store spec block "+block+"'s node", graphSeedSQL(t, "document-block-node"), node)
	}
	for _, link := range []struct {
		block, toKind, toID string
		asserted            []bool
	}{
		{block: "b2", toKind: "issue", toID: "CORE-1", asserted: []bool{true, true}},
		{block: "b2", toKind: "ask_block", toID: askPart, asserted: []bool{true}},
		{block: "b2", toKind: "ask_block", toID: removedAskPart, asserted: []bool{true}},
		{block: "b3", toKind: "issue", toID: "CORE-1", asserted: []bool{true, false}},
	} {
		node := specRef + "#" + link.block
		for _, asserted := range link.asserted {
			execFixture(t, tx, "state a tuple of spec block "+link.block, graphSeedSQL(t, "document-block-tuple"), node, link.toKind, link.toID, asserted)
		}
		execFixture(t, tx, "carry spec block "+link.block+"'s link", graphSeedSQL(t, "document-block-link"), specID, link.block, node, link.toKind, link.toID)
	}
	execFixture(t, tx, "name spec block b2's node on its row", graphSeedSQL(t, "document-block-row-node"), specID)
	for _, asserted := range []bool{true, true} {
		execFixture(t, tx, "state spec block b2's membership of the spec", graphSeedSQL(t, "document-block-membership"), specRef+"#b2", "in_document", specRef, asserted)
	}

	storedComment := scanFixture(t, tx, "create the comment the store holds", graphSeedSQL(t, "stored-comment"))
	execFixture(t, tx, "store the comment's node", graphSeedSQL(t, "stored-comment-node"), storedComment)
	execFixture(t, tx, "name the comment's node on its row", graphSeedSQL(t, "stored-comment-row-node"), storedComment)
	for _, relation := range []struct {
		kind     string
		asserted []bool
	}{{kind: "anchored_to", asserted: []bool{true, true}}, {kind: "owned_by", asserted: []bool{true, false}}} {
		for _, asserted := range relation.asserted {
			execFixture(t, tx, "state the stored comment's "+relation.kind, graphSeedSQL(t, "stored-comment-tuple"), storedComment, relation.kind, notesRef, asserted)
		}
	}

	for _, target := range [][2]string{
		{"issue", "CORE-1"},
		{"artifact", notesRef},
		{"ask", anchoredAsk},
		{"comment", ownedComment},
		{"message", rootMessage},
		{"component", "CORE/core"},
		{"session", "session-backlink"},
		{"person", "person-backlink@example.com"},
		{"role", "role-backlink"},
		{"page", "role/role-backlink"},
		{"block", notesBlock},
		{"comment_block", commentBlock},
		{"comment_block", removedCommentBlock},
		{"message_block", messageBlock},
		{"message_block", removedMessageBlock},
		{"ask_block", askPart},
		{"ask_block", removedAskPart},
		{"lens_kind", "pre-mortem"},
		{"constraint", "5eed0000-1e45-4000-8000-000000000001"},
		{"lens", backlinkLens},
		{"lens_block", backlinkFinding},
		{"risk", backlinkRisk},
		{"interaction", "22222222-2222-4222-8222-222222222222"},
		{"result", backlinkResult},
	} {
		insertReference(t, tx, "comment", citingComment, target[0], target[1])
	}
	insertReference(t, tx, "artifact", specID, "block", notesBlock)
	insertReference(t, tx, "message", rootMessage, "artifact", notesRef)
	insertReference(t, tx, "future", "x#y", "issue", "CORE-1")
	for _, authored := range []struct{ fromKind, fromID, toKind, toID string }{
		{"lens", backlinkLens, "person", "person-backlink@example.com"},
		{"interaction", "22222222-2222-4222-8222-222222222222", "session", "session-backlink"},
	} {
		execFixture(t, tx, "write the "+authored.fromKind+" node", graphSeedSQL(t, "authored-node"), authored.fromKind, authored.fromID)
		execFixture(t, tx, "write the "+authored.fromKind+"'s authored_by", graphSeedSQL(t, "authored-by-tuple"), authored.fromKind, authored.fromID, authored.toKind, authored.toID)
	}
	execFixture(t, tx, "write the lens's has_kind", graphSeedSQL(t, "lens-kind-tuple"), backlinkLens)
	writeBacklinkReasoning(t, tx, specRef, specBlock, commentBlock)
	for _, changed := range []struct{ fromKind, fromID string }{
		{"lens", backlinkLens}, {"block", backlinkFinding}, {"risk", backlinkRisk}, {"lens", backlinkGoneLens},
	} {
		execFixture(t, tx, "write the changed_by_run of "+changed.fromKind+" "+changed.fromID, graphSeedSQL(t, "changed-by-run-tuple"), changed.fromKind, changed.fromID)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}
	return BacklinkFixture{
		ManyArms:     "CORE-1",
		HeldOnce:     "CORE-2",
		HeldTwice:    "CORE-3",
		RemovedBlock: "CORE-4",
		AskPart:      askPart,
		CommentBlock: commentBlock,
		specID:       specID, specRef: specRef, notesID: notesID, notesRef: notesRef,
	}
}

const (
	backlinkLens         = "11111111-1111-4111-8111-111111111111"
	backlinkDocumentLens = "11111111-1111-4111-8111-111111111112"
	backlinkFindingLens  = "11111111-1111-4111-8111-111111111113"
	backlinkBlockLens    = "11111111-1111-4111-8111-111111111114"
	backlinkGoneLens     = "11111111-1111-4111-8111-111111111115"
	backlinkResultLens   = "11111111-1111-4111-8111-111111111116"
	backlinkFinding      = "lens/" + backlinkLens + "#f1"
	backlinkRisk         = "33333333-3333-4333-8333-333333333331"
	backlinkConstraint   = "44444444-4444-4444-8444-444444444441"
	backlinkResult       = "55555555-5555-4555-8555-555555555551"
)

func writeBacklinkReasoning(t testing.TB, tx pgx.Tx, spec, specBlock, commentBlock string) {
	t.Helper()
	for _, node := range []struct{ kind, id, supertag, state string }{
		{"lens", backlinkDocumentLens, "lens", "live"},
		{"lens", backlinkFindingLens, "lens", "live"},
		{"lens", backlinkBlockLens, "lens", "live"},
		{"lens", backlinkGoneLens, "lens", "gone"},
		{"lens", backlinkResultLens, "lens", "live"},
		{"block", backlinkFinding, "block", "live"},
		{"risk", backlinkRisk, "risk", "live"},
		{"constraint", backlinkConstraint, "constraint", "live"},
	} {
		execFixture(t, tx, "write the "+node.kind+" "+node.id, graphSeedSQL(t, "reasoning-node"), node.kind, node.id, node.supertag, node.state)
	}
	for _, tuple := range []struct {
		fromKind, fromID, kind, toKind, toID string
		asserted                             bool
	}{
		{"lens", backlinkLens, "part_of", "issue", "CORE-1", true},
		{"block", backlinkFinding, "part_of", "lens", backlinkLens, true},
		{"block", backlinkFinding, "authored_by", "person", "person-backlink@example.com", true},
		{"risk", backlinkRisk, "part_of", "lens", backlinkLens, true},
		{"risk", backlinkRisk, "prevented_by", "block", specBlock, true},
		{"lens", backlinkDocumentLens, "part_of", "artifact", spec, true},
		{"lens", backlinkDocumentLens, "triggered_by", "lens", backlinkLens, true},
		{"lens", backlinkFindingLens, "part_of", "lens_block", backlinkFinding, true},
		{"lens", backlinkBlockLens, "part_of", "comment_block", commentBlock, true},
		{"constraint", backlinkConstraint, "part_of", "issue", "CORE-1", true},
		{"lens", backlinkResultLens, "part_of", "result", backlinkResult, true},
		{"lens", backlinkGoneLens, "part_of", "issue", "CORE-1", true},
		{"constraint", backlinkConstraint, "part_of", "issue", "CORE-2", true},
		{"constraint", backlinkConstraint, "part_of", "issue", "CORE-2", false},
	} {
		execFixture(t, tx, "write "+tuple.fromKind+" "+tuple.fromID+" -"+tuple.kind+"-> "+tuple.toKind+" "+tuple.toID, graphSeedSQL(t, "reasoning-tuple"), tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID, tuple.asserted)
	}
}
