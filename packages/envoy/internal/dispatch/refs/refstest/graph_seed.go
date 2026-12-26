package refstest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GraphArmFixture struct {
	Table, FromKind, FromID, Kind, ToKind, ToID, SourceProject, TargetProject string
}

type BacklinkFixture struct {
	ManyArms, HeldOnce, HeldTwice, RemovedBlock, AskPart, CommentBlock string
	specID, specRef, notesID, notesRef                                 string
}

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
		execFixture(t, tx, "create "+issue.key, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, 'CORE', $2, 'Backlink fixture', $3, '{"kind":"user","id":"alice"}', 'U')
		`, issue.key, number+1, issue.parent)
	}
	execFixture(t, tx, "block CORE-1", `
		insert into issue_links (issue_key, kind, target_key) values ('CORE-3', 'blocked_by', 'CORE-1')
	`)

	specID, specRef := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	_, notesRef := createReferenceArtifact(t, tx, "", "CORE", "notes")
	var notesID string
	if err := tx.QueryRow(ctx, `select id::text from artifacts where ref_key = $1`, notesRef).Scan(&notesID); err != nil {
		t.Fatalf("read the notes document's id: %v", err)
	}

	anchoredAsk := scanFixture(t, tx, "create the anchored ask", `
		insert into asks (issue_key, author, question, anchor)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'anchored?', jsonb_build_object('artifact_id', $1::text))
		returning id::text
	`, notesID)
	execFixture(t, tx, "create the owned ask", `
		insert into asks (artifact_id, author, question)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'owned?')
	`, notesID)
	execFixture(t, tx, "create the anchored comment", `
		insert into comments (issue_key, author, body, anchor)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'anchored', jsonb_build_object('artifact_id', $1::text))
	`, notesID)
	ownedComment := scanFixture(t, tx, "create the owned comment", `
		insert into comments (artifact_id, author, body)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'owned')
		returning id::text
	`, notesID)

	citingComment := scanFixture(t, tx, "create the reply comment", `
		insert into comments (issue_key, author, body, reply_to)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'a reply that cites', $1::uuid)
		returning id::text
	`, ownedComment)
	execFixture(t, tx, "create the nested reply", `
		insert into comments (issue_key, author, body, reply_to, answers)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'a nested reply', $1::uuid, $2::uuid)
	`, ownedComment, citingComment)
	execFixture(t, tx, "create the ask reply", `
		insert into comments (issue_key, author, body, ask_id)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'an answer', $1::uuid)
	`, anchoredAsk)
	rootMessage := scanFixture(t, tx, "create the root message", `
		insert into messages (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'root')
		returning id::text
	`)
	execFixture(t, tx, "create the message reply", `
		insert into messages (issue_key, author, body, in_reply_to)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'reply', $1::uuid)
	`, rootMessage)

	execFixture(t, tx, "follow the anchored ask", `
		insert into ask_followers (ask_id, session_id) values ($1::uuid, 'session-backlink')
	`, anchoredAsk)

	storedAsk := scanFixture(t, tx, "create the ask the store holds", `
		insert into asks (artifact_id, author, question, anchor)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'held by the store?', jsonb_build_object('artifact_id', $1::text))
		returning id::text
	`, notesID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	stated := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	nodes, tuples, _ := graphstore.AskFacts(storedAsk, "CORE", nil, alice, stated, graphstore.NoEvent,
		graphstore.AskPlaces{Anchor: notesRef, Owner: notesRef})
	nodes = append(nodes, graphstore.SessionNode("session-stored", alice, stated, graphstore.NoEvent))
	tuples = append(tuples,
		graphstore.Tuple{FromKind: graphstore.KindAsk, FromID: storedAsk, Kind: graphstore.TupleFollowedBy,
			ToKind: graphstore.KindSession, ToID: "session-stored", At: stated, Who: alice, Asserted: true},
		graphstore.Tuple{FromKind: graphstore.KindAsk, FromID: storedAsk, Kind: "shaped",
			ToKind: "block", ToID: notesRef + "#b1", At: stated, Who: alice, Asserted: true})
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("state the ask the store holds: %v", err)
	}
	execFixture(t, tx, "mark the ask the store holds", `
		update asks set node_kind = 'ask', node_address = id::text where id = $1::uuid
	`, storedAsk)
	execFixture(t, tx, "follow the ask the store holds", `
		insert into ask_followers (ask_id, session_id, node_kind, node_address) values ($1::uuid, 'session-stored', 'ask', $1)
	`, storedAsk)

	sourceID := scanFixture(t, tx, "create the architecture source", `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'sjawhar/core', 'main', 1, '{"kind":"user","id":"alice"}')
		returning id::text
	`)
	snapshotID := scanFixture(t, tx, "create the architecture snapshot", `
		insert into architecture_snapshots (project_key, commit, files) values ('CORE', 'abc123', '{}'::jsonb)
		returning id::text
	`)
	for _, component := range []struct{ id, parent string }{{id: "core"}, {id: "api", parent: "core"}} {
		execFixture(t, tx, "create component "+component.id, `
			insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ('CORE', $1, $1, '', nullif($2, ''), $3::bigint, $4::bigint)
		`, component.id, component.parent, snapshotID, sourceID)
	}
	execFixture(t, tx, "make api depend on core", `
		insert into component_depends (project_key, from_id, to_id) values ('CORE', 'api', 'core')
	`)
	execFixture(t, tx, "give CORE-1 components", `
		insert into issue_components (issue_key, mode) values ('CORE-1', 'explicit')
	`)
	execFixture(t, tx, "make CORE-1 affect core", `
		insert into issue_component_members (issue_key, project_key, component_id) values ('CORE-1', 'CORE', 'core')
	`)

	specBlock := specRef + "#b1"
	notesBlock := notesRef + "#b1"
	for _, block := range []struct{ artifact, node string }{{artifact: specID, node: specBlock}, {artifact: notesID, node: notesBlock}} {
		execFixture(t, tx, "index a block of "+block.node, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, 'b1', $2, 'paragraph', 'sha', 'excerpt', 1, now())
		`, block.artifact, block.node)
	}
	execFixture(t, tx, "cite the notes block from the spec block", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'b1', $2, 'block', $3, 'mentions', 1)
	`, specID, specBlock, notesBlock)
	execFixture(t, tx, "tie the ask the store holds to the notes block", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
		values ($1::uuid, 'b1', $2, 'block', $3, 'shaped', 1, 'ask', $4)
	`, specID, specBlock, notesBlock, storedAsk)

	blockComment := scanFixture(t, tx, "create the comment that holds blocks", `
		insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'three paragraphs')
		returning id::text
	`)
	for _, block := range []struct {
		id       string
		position *int
	}{{id: "b1", position: new(0)}, {id: "b2", position: new(1)}, {id: "b3"}} {
		execFixture(t, tx, "index comment block "+block.id, `
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
			                            made_at, changed_revision, changed_at, removed_at)
			values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt',
			        now(), 1, now(), case when $3::int is null then now() end)
		`, blockComment, block.id, block.position)
	}
	for _, reference := range []struct{ block, issue string }{
		{block: "b1", issue: "CORE-2"},
		{block: "b1", issue: "CORE-3"},
		{block: "b2", issue: "CORE-3"},
		{block: "b3", issue: "CORE-4"},
	} {
		execFixture(t, tx, "cite "+reference.issue+" from comment block "+reference.block, `
			insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, 'issue', $3, 'mentions')
		`, blockComment, reference.block, reference.issue)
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
		execFixture(t, tx, "index message block "+block.id, `
			insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt,
			                            made_at, changed_at, removed_at)
			values ($1::uuid, $2, 'message/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt',
			        now(), now(), case when $3::int is null then now() end)
		`, rootMessage, block.id, block.position)
	}
	for _, block := range []string{"b1", "b2"} {
		execFixture(t, tx, "cite the notes document from message block "+block, `
			insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, $2, 'message/' || $1 || '#' || $2, 'artifact', $3, 'mentions')
		`, rootMessage, block, notesRef)
	}

	commentBlock := "comment/" + blockComment + "#b1"
	removedCommentBlock := "comment/" + blockComment + "#b3"
	execFixture(t, tx, "reply to a comment block", `
		insert into comments (issue_key, author, body, replies_to_block)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'about that paragraph', $1)
	`, commentBlock)
	for _, block := range []string{messageBlock, removedMessageBlock} {
		execFixture(t, tx, "reply to message block "+block, `
			insert into messages (issue_key, author, body, replies_to_block)
			values ('CORE-1', '{"kind":"user","id":"alice"}', 'about that paragraph', $1)
		`, block)
	}

	partedAsk := scanFixture(t, tx, "create the ask that holds parts", `
		insert into asks (issue_key, author, question)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'a question in parts?')
		returning id::text
	`)
	askPart := "ask/" + partedAsk + "#b1"
	removedAskPart := "ask/" + partedAsk + "#b3"
	for _, part := range []struct {
		id       string
		position *int
	}{{id: "b1", position: new(0)}, {id: "b2", position: new(1)}, {id: "b3"}} {
		execFixture(t, tx, "index ask part "+part.id, `
			insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt,
			                        made_at, changed_revision, changed_at, removed_at)
			values ($1::uuid, $2, 'ask/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt',
			        now(), 1, now(), case when $3::int is null then now() end)
		`, partedAsk, part.id, part.position)
	}
	for _, part := range []string{"b1", "b3"} {
		execFixture(t, tx, "cite CORE-1 from ask part "+part, `
			insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, $2, 'ask/' || $1 || '#' || $2, 'issue', 'CORE-1', 'mentions')
		`, partedAsk, part)
	}
	insertReference(t, tx, "ask", partedAsk, "issue", "CORE-1")
	for _, part := range []string{askPart, removedAskPart} {
		execFixture(t, tx, "reply to ask part "+part, `
			insert into comments (issue_key, author, body, ask_id, replies_to_block)
			values ('CORE-1', '{"kind":"user","id":"alice"}', 'about that part', $1::uuid, $2)
		`, partedAsk, part)
	}

	for _, block := range []string{"b2", "b3"} {
		node := specRef + "#" + block
		execFixture(t, tx, "index spec block "+block, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', 'sha', 'excerpt', 1, now())
		`, specID, block, node)
		execFixture(t, tx, "store spec block "+block+"'s node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('block', $1, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
		`, node)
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
			execFixture(t, tx, "state a tuple of spec block "+link.block, `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('block', $1, 'mentions', $2, $3, now(), '{"kind":"user","id":"alice"}', 0, $4)
			`, node, link.toKind, link.toID, asserted)
		}
		execFixture(t, tx, "carry spec block "+link.block+"'s link", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, $2, $3, $4, $5, 'mentions', 1, 'block', $3)
		`, specID, link.block, node, link.toKind, link.toID)
	}
	execFixture(t, tx, "name spec block b2's node on its row", `
		update document_blocks set node_kind = 'block', node_address = node_id
		where artifact_id = $1::uuid and block_id = 'b2'
	`, specID)
	for _, asserted := range []bool{true, true} {
		execFixture(t, tx, "state spec block b2's membership of the spec", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, $2, 'artifact', $3, now(), '{"kind":"user","id":"alice"}', 0, $4)
		`, specRef+"#b2", "in_document", specRef, asserted)
	}

	storedComment := scanFixture(t, tx, "create the comment the store holds", `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'stored')
		returning id::text
	`)
	execFixture(t, tx, "store the comment's node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('comment', $1, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
	`, storedComment)
	execFixture(t, tx, "name the comment's node on its row", `
		update comments set node_kind = 'comment', node_address = id::text where id = $1::uuid
	`, storedComment)
	for _, relation := range []struct {
		kind     string
		asserted []bool
	}{{kind: "anchored_to", asserted: []bool{true, true}}, {kind: "owned_by", asserted: []bool{true, false}}} {
		for _, asserted := range relation.asserted {
			execFixture(t, tx, "state the stored comment's "+relation.kind, `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('comment', $1, $2, 'artifact', $3, now(), '{"kind":"user","id":"alice"}', 0, $4)
			`, storedComment, relation.kind, notesRef, asserted)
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
		execFixture(t, tx, "write the "+authored.fromKind+" node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, $1, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
		`, authored.fromKind, authored.fromID)
		execFixture(t, tx, "write the "+authored.fromKind+"'s authored_by", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, 'authored_by', $3, $4, now(), '{"kind":"user","id":"alice"}', 0)
		`, authored.fromKind, authored.fromID, authored.toKind, authored.toID)
	}
	execFixture(t, tx, "write the lens's has_kind", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('lens', $1, 'has_kind', 'lens_kind', 'pre-mortem', now(), '{"kind":"user","id":"alice"}', 0)
	`, backlinkLens)
	writeBacklinkReasoning(t, tx, specRef, specBlock, commentBlock)
	for _, changed := range []struct{ fromKind, fromID string }{
		{"lens", backlinkLens}, {"block", backlinkFinding}, {"risk", backlinkRisk}, {"lens", backlinkGoneLens},
	} {
		execFixture(t, tx, "write the changed_by_run of "+changed.fromKind+" "+changed.fromID, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, 'changed_by_run', 'interaction', '22222222-2222-4222-8222-222222222222', now(), '{"kind":"user","id":"alice"}', 0)
		`, changed.fromKind, changed.fromID)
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
		execFixture(t, tx, "write the "+node.kind+" "+node.id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, $3, 'project', $4, now(), '{"kind":"user","id":"alice"}', 0)
		`, node.kind, node.id, node.supertag, node.state)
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
		execFixture(t, tx, "write "+tuple.fromKind+" "+tuple.fromID+" -"+tuple.kind+"-> "+tuple.toKind+" "+tuple.toID, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}', 0, $6)
		`, tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID, tuple.asserted)
	}
}
