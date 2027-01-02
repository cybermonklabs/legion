package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type backlinkFixture struct {
	database     *store.Store
	manyArms     string
	heldOnce     string
	heldTwice    string
	askPart      string
	commentBlock string
}

func newBacklinkFixture(t *testing.T) backlinkFixture {
	t.Helper()
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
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
		graphstore.Tuple{FromKind: graphstore.KindAsk, FromID: storedAsk, Kind: graphstore.LinkFollowedBy,
			ToKind: graphstore.KindSession, ToID: "session-stored", At: stated, Who: alice, Asserted: true},
		graphstore.Tuple{FromKind: graphstore.KindAsk, FromID: storedAsk, Kind: graphstore.LinkShaped,
			ToKind: BlockNodeKind, ToID: notesRef + "#b1", At: stated, Who: alice, Asserted: true})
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
	} {
		execFixture(t, tx, "cite "+reference.issue+" from comment block "+reference.block, `
			insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, 'issue', $3, 'mentions')
		`, blockComment, reference.block, reference.issue)
	}
	for _, issue := range []string{"CORE-2", "CORE-3"} {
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
	execFixture(t, tx, "cite the notes document from the current message block", `
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
		values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 'artifact', $2, 'mentions')
	`, rootMessage, notesRef)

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
	execFixture(t, tx, "cite CORE-1 from a current ask part", `
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
		values ($1::uuid, 'b1', 'ask/' || $1 || '#b1', 'issue', 'CORE-1', 'mentions')
	`, partedAsk)
	insertReference(t, tx, "ask", partedAsk, "issue", "CORE-1")
	for _, part := range []string{askPart, removedAskPart} {
		execFixture(t, tx, "reply to ask part "+part, `
			insert into comments (issue_key, author, body, ask_id, replies_to_block)
			values ('CORE-1', '{"kind":"user","id":"alice"}', 'about that part', $1::uuid, $2)
		`, partedAsk, part)
	}

	for block, state := range map[string]string{"b2": graphstore.StateLive, "b3": graphstore.StateLive, "b4": graphstore.StateGone} {
		node := specRef + "#" + block
		execFixture(t, tx, "index spec block "+block, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', 'sha', 'excerpt', 1, now())
		`, specID, block, node)
		execFixture(t, tx, "store spec block "+block+"'s node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('block', $1, 'paragraph', 'project', $2, now(), '{"kind":"user","id":"alice"}', 0)
		`, node, state)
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
	execFixture(t, tx, "name the nodes of spec blocks b2 and b4 on their rows", `
		update document_blocks set node_kind = 'block', node_address = node_id
		where artifact_id = $1::uuid and block_id in ('b2', 'b4')
	`, specID)
	for _, asserted := range []bool{true, true} {
		execFixture(t, tx, "state spec block b2's membership of the spec", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, $2, 'artifact', $3, now(), '{"kind":"user","id":"alice"}', 0, $4)
		`, specRef+"#b2", graphstore.TupleInDocument, specRef, asserted)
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
		{ResultNodeKind, backlinkResult},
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
	if _, err := database.Pool.Exec(ctx, `analyze graph_nodes`); err != nil {
		t.Fatalf("analyze graph_nodes: %v", err)
	}
	return backlinkFixture{
		database:     database,
		manyArms:     "CORE-1",
		heldOnce:     "CORE-2",
		heldTwice:    "CORE-3",
		askPart:      askPart,
		commentBlock: commentBlock,
	}
}

func execFixture(t *testing.T, tx pgx.Tx, what, statement string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func scanFixture(t *testing.T, tx pgx.Tx, what, statement string, args ...any) string {
	t.Helper()
	var id string
	if err := tx.QueryRow(context.Background(), statement, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return id
}

func viewBacklinkTargets(t *testing.T, q store.Queryer, toKind string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select distinct to_id from graph_edges where to_kind = $1 order by to_id`, toKind)
	if err != nil {
		t.Fatalf("read the %s nodes the view points at: %v", toKind, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a %s node the view points at: %v", toKind, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s nodes the view points at: %v", toKind, err)
	}
	if len(ids) == 0 {
		t.Fatalf("no arm of the view points at a %s node: the fixture leaves that kind's arms empty", toKind)
	}
	return append(ids, "nothing-points-at-this")
}

func backlinkExclusionCases(toKind string) [][]string {
	cases := [][]string{nil, {"mentions"}}
	for _, arm := range backlinkArms[toKind] {
		if !slices.ContainsFunc(cases, func(kinds []string) bool { return slices.Equal(kinds, []string{arm.kind}) }) {
			cases = append(cases, []string{arm.kind})
		}
	}
	if toKind == "ask" {
		cases = append(cases, AskBacklinkExclusions)
	}
	return cases
}

var releaseOneView = `(select g.kind, g.from_kind, g.from_id,
		case g.to_kind when 'message' then 'comment' when 'message_block' then 'comment_block' else g.to_kind end as to_kind,
		case g.to_kind when 'message_block' then 'comment/' || substr(g.to_id, 9) else g.to_id end as to_id
	from graph_edges g where g.from_kind not in ('message', 'message_block'))`

func TestBacklinkCountsReadArmByArmAgreeWithTheView(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	ctx := context.Background()
	pool := fixture.database.Pool

	var arms int
	if err := pool.QueryRow(ctx, `
		select count(*) from (
			select distinct g.from_kind, g.kind from graph_edges g where g.to_kind = 'issue' and g.to_id = $1
		) pair
	`, fixture.manyArms).Scan(&arms); err != nil {
		t.Fatalf("count the arms pointing at %s: %v", fixture.manyArms, err)
	}
	if arms < 3 {
		t.Fatalf("%s is pointed at through %d (from_kind, kind) pairs; want at least 3, so a dropped arm changes its count", fixture.manyArms, arms)
	}

	for _, toKind := range nodeKinds {
		t.Run(toKind, func(t *testing.T) {
			t.Parallel()
			ids := viewBacklinkTargets(t, pool, toKind)
			switch toKind {
			case "comment_block":
				ids = append(ids, fixture.askPart)
			case "ask_block":
				ids = append(ids, fixture.commentBlock)
			}
			for _, exclusions := range backlinkExclusionCases(toKind) {
				counts, err := BacklinkCounts(ctx, pool, model.Actor{}, toKind, ids, exclusions)
				if err != nil {
					t.Fatalf("count %s backlinks excluding %v: %v", toKind, exclusions, err)
				}
				viewKind, _ := MovedPostTarget(toKind, "")
				viewIDs := make([]string, len(ids))
				for index, id := range ids {
					_, viewIDs[index] = MovedPostTarget(toKind, id)
				}
				want := map[string]int{}
				for id, count := range refstest.ViewBacklinkCounts(t, pool, releaseOneView, viewKind, viewIDs, nodeKinds, exclusions) {
					if toKind == ItemMessage.BlockKind() {
						id = string(ItemMessage) + strings.TrimPrefix(id, string(ItemComment))
					}
					want[id] = count
				}
				if !maps.Equal(counts, want) {
					t.Errorf("%s backlink counts excluding %v = %v; the view says %v", toKind, exclusions, counts, want)
				}
			}
		})
	}

	counts, err := BacklinkCounts(ctx, pool, model.Actor{}, "issue", []string{fixture.heldOnce, fixture.heldTwice}, nil)
	if err != nil {
		t.Fatalf("count the block-held issues' backlinks: %v", err)
	}
	want := map[string]int{fixture.heldOnce: 1, fixture.heldTwice: 2}
	if !maps.Equal(counts, want) {
		t.Errorf("block-held issue backlink counts = %v; want %v: each link counted once where a block holds it", counts, want)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the count without memberships: %v", err)
	}
	defer tx.Rollback(ctx)
	documents := viewBacklinkTargets(t, tx, "artifact")
	stated, err := BacklinkCounts(ctx, tx, model.Actor{}, "artifact", documents, nil)
	if err != nil {
		t.Fatalf("count the documents' backlinks: %v", err)
	}
	if tag, err := tx.Exec(ctx, `delete from graph_tuples where kind = $1`, graphstore.TupleInDocument); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("take the in_document tuples away: %d rows, %v", tag.RowsAffected(), err)
	}
	unstated, err := BacklinkCounts(ctx, tx, model.Actor{}, "artifact", documents, nil)
	if err != nil {
		t.Fatalf("count the documents' backlinks without the in_document tuples: %v", err)
	}
	if !maps.Equal(stated, unstated) {
		t.Errorf("document backlink counts = %v without the in_document tuples; want %v, as with them", unstated, stated)
	}
}

func TestBacklinkCountsRefuseANodeKindWithNoDeclaredArms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := BacklinkCounts(ctx, database.Pool, model.Actor{}, "pull_request", []string{"x"}, nil); err == nil {
		t.Fatal("counting the backlinks of a node kind with no declared arms answered without an error")
	}
	for _, kind := range nodeKinds {
		if _, ok := backlinkArms[kind]; !ok {
			t.Errorf("nodeRegistry resolves %q but backlinkArms declares no arms for it, so every count of that kind is refused", kind)
		}
	}
}

var planSettings = []string{
	"set local enable_seqscan = off",
	"set local enable_hashjoin = off",
	"set local enable_mergejoin = off",
}

// The count for one reader also reads the rule of each source: it scans the one row that says whether sessions have their projects
// (session_projects_filled) and sorts the few rows of one session.
func TestBacklinkCountStatementReadsEveryArmThroughAnIndex(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	ctx := context.Background()

	check := func(toKind string, held bool) func(t *testing.T) {
		return func(t *testing.T) {
			t.Parallel()
			connection, err := fixture.database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire a connection for the plans: %v", err)
			}
			defer connection.Release()

			firstKeys := explaintest.NewIndexKeys(fixture.database.Pool)
			ids := viewBacklinkTargets(t, fixture.database.Pool, toKind)
			for exclusionCase, exclusions := range backlinkExclusionCases(toKind) {
				for shapeIndex, shape := range backlinkAddressShapes(ids) {
					seen := VisibilityArg(model.Actor{})
					args := []any{shape.addresses, nodeKinds, seen}
					types := []string{shape.sqlType, "text[]", "jsonb"}
					literals := []string{shape.literal, textArrayLiteral(nodeKinds), "null"}
					if len(exclusions) > 0 {
						args = append(args, exclusions)
						types = append(types, "text[]")
						literals = append(literals, textArrayLiteral(exclusions))
					}
					viewer := ""
					if held {
						argument := json.RawMessage(access.VisibilityArgument(accessNotPRIV))
						args, types, literals = append(args, argument), append(types, "jsonb"), append(literals, `'`+string(argument)+`'::jsonb`)
						viewer = "$" + strconv.Itoa(len(args))
					}
					statement, ok := heldBacklinkCountSQL(toKind, exclusions, shape.one, viewer)
					if !ok {
						t.Fatalf("no arms declared for %s, the kind nodeRegistry resolves", toKind)
					}
					name := fmt.Sprintf("backlink_count_%s_%t_%d_%d", toKind, held, exclusionCase, shapeIndex)
					for mode, plan := range map[string]json.RawMessage{
						"custom": customPlan(t, connection, statement, args),
						"generic": explaintest.GenericPlan(t, ctx, connection, name, statement,
							types, literals, planSettings...),
					} {
						unkeyed := slices.DeleteFunc(explaintest.ScansWithoutIndexCond(t, plan), func(scan string) bool { return held && scan == "Seq Scan on session_projects_filled" })
						if len(unkeyed) > 0 {
							t.Errorf("the %s backlink count over %s excluding %v reads %s under its %s plan, which no index serves:\n%s",
								toKind, shape.name, exclusions, strings.Join(unkeyed, ", "), mode, plan)
						}
						subject := fmt.Sprintf("the %s backlink count over %s excluding %v under its %s plan", toKind, shape.name, exclusions, mode)
						firstKeys.RequireIndexKeyed(t, plan, explaintest.AnyIndex, subject, explaintest.CondOptional)
						if !held {
							requireNoSortForEachRow(t, plan, subject)
						}
						if atMain, ok := refstest.Main16d6d3e2BacklinkCountSQL(toKind, exclusions, shape.one); ok && !held {
							var control json.RawMessage
							if mode == "generic" {
								control = explaintest.GenericPlan(t, ctx, connection, "main_16d6d3e2_"+name, atMain,
									types, literals, planSettings...)
							} else {
								control = customPlan(t, connection, atMain, args)
							}
							explaintest.RequireControlFails(t, "main's statement at 16d6d3e2 for "+subject, "the control",
								"an arm that sorts each row's history from one that does not", control,
								func(tb testing.TB) { requireNoSortForEachRow(tb, control, "main's statement at 16d6d3e2 for "+subject) })
						}
					}
				}
			}
		}
	}
	for _, toKind := range nodeKinds {
		t.Run(toKind, check(toKind, false))
		t.Run(toKind+" for a reader who sees one project", check(toKind, true))
	}
}

func placedArms(toKind string, excludeKinds []string) int {
	kind, _ := MovedPostTarget(toKind, "")
	kinds := []string{kind}
	if item := ItemKind(kind); slices.Contains(itemKinds, item) {
		kinds = append(kinds, item.BlockKind())
	}
	count := 0
	for _, kind := range kinds {
		for _, arm := range backlinkArms[kind] {
			if len(arm.storedFrom) > 0 && arm.placed() && !slices.Contains(excludeKinds, arm.kind) {
				count++
			}
		}
	}
	return count
}

// TestEveryPlacedArmOfABacklinkCountSearchesItsIndexByTheAddress leaves graph_tuples no index but graph_tuples_placed_in, so the
// plan of a count shows whether each arm over what is placed on a node can search that index by the address.
func TestEveryPlacedArmOfABacklinkCountSearchesItsIndexByTheAddress(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	ctx := context.Background()
	var others []string
	if err := fixture.database.Pool.QueryRow(ctx, `select array(
		select case when c.conname is null then format('drop index %s', i.indexrelid::regclass)
			else format('alter table graph_tuples drop constraint %I cascade', c.conname) end
		from pg_index i left join pg_constraint c on c.conindid = i.indexrelid and c.conrelid = i.indrelid
		where i.indrelid = 'graph_tuples'::regclass and i.indexrelid <> 'graph_tuples_placed_in'::regclass)`).Scan(&others); err != nil {
		t.Fatalf("list the other indexes of graph_tuples: %v", err)
	}
	for _, statement := range others {
		if _, err := fixture.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	kinds := 0
	for _, toKind := range nodeKinds {
		arms := placedArms(toKind, nil)
		if arms == 0 {
			continue
		}
		kinds++
		for index, shape := range backlinkAddressShapes(viewBacklinkTargets(t, fixture.database.Pool, toKind)) {
			statement, ok := backlinkCountSQL(toKind, nil, shape.one)
			if !ok {
				t.Fatalf("no arms declared for %s, the kind nodeRegistry resolves", toKind)
			}
			for mode, plan := range map[string]json.RawMessage{
				"custom": customPlan(t, connection, statement, []any{shape.addresses, nodeKinds, VisibilityArg(model.Actor{})}),
				"generic": explaintest.GenericPlan(t, ctx, connection, fmt.Sprintf("placed_arms_%s_%d", toKind, index), statement,
					[]string{shape.sqlType, "text[]", "jsonb"}, []string{shape.literal, textArrayLiteral(nodeKinds), "null"}, planSettings...),
			} {
				keyed := 0
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Index == "graph_tuples_placed_in" && strings.Contains(node.IndexCond, "to_id") {
						keyed++
					}
				}
				if keyed != arms {
					t.Errorf("the %s backlink count over %s searches graph_tuples_placed_in by to_id in %d of its %d placed arms under its %s plan:\n%s",
						toKind, shape.name, keyed, arms, mode, explaintest.Outline(t, plan))
				}
			}
		}
	}
	if kinds == 0 {
		t.Fatal("no count reads what is placed on a node")
	}
}

func requireNoSortForEachRow(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if (node.Type == "Sort" || node.Type == "Incremental Sort") && strings.HasPrefix(node.Subplan, "SubPlan") {
			t.Errorf("%s sorts for each row a node reads, in %s:\n%s", subject, node.Subplan, explaintest.Outline(t, plan))
		}
	}
}

type backlinkAddressShape struct {
	name      string
	one       bool
	addresses any
	sqlType   string
	literal   string
}

func backlinkAddressShapes(ids []string) []backlinkAddressShape {
	return []backlinkAddressShape{
		{name: "every address", addresses: ids, sqlType: "text[]", literal: textArrayLiteral(ids)},
		{name: "one address", one: true, addresses: ids[0], sqlType: "text",
			literal: `'` + strings.ReplaceAll(ids[0], `'`, `''`) + `'::text`},
	}
}

func customPlan(t *testing.T, connection *pgxpool.Conn, statement string, args []any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the custom plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range planSettings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, args...).Scan(&raw); err != nil {
		t.Fatalf("explain the backlink count: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

func textArrayLiteral(values []string) string {
	elements := make([]string, 0, len(values))
	for _, value := range values {
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		elements = append(elements, `"`+escaped+`"`)
	}
	return `'` + strings.ReplaceAll(`{`+strings.Join(elements, ",")+`}`, `'`, `''`) + `'::text[]`
}

type graphViewArm struct {
	table    string
	fromKind string
	kind     string
	toKind   string
}

func (a graphViewArm) String() string {
	return fmt.Sprintf("from %s: from_kind=%q kind=%q to_kind=%q", a.table, a.fromKind, a.kind, a.toKind)
}

var graphViewArms = []graphViewArm{
	{table: "refs"},
	{table: "issues", fromKind: "issue", kind: "child_of", toKind: "issue"},
	{table: "issue_links", fromKind: "issue", kind: "blocked_by", toKind: "issue"},
	{table: "artifacts", fromKind: "artifact", kind: "attached_to", toKind: "issue"},
	{table: "asks", fromKind: "ask", kind: "anchored_to", toKind: "artifact"},
	{table: "comments", fromKind: "comment", kind: "anchored_to", toKind: "artifact"},
	{table: "asks", fromKind: "ask", kind: "owned_by", toKind: "artifact"},
	{table: "comments", fromKind: "comment", kind: "owned_by", toKind: "artifact"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "comment"},
	{table: "comments", fromKind: "comment", kind: "answers", toKind: "comment"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "ask"},
	{table: "messages", fromKind: "message", kind: "replies_to", toKind: "message"},
	{table: "ask_followers", fromKind: "ask", kind: "followed_by", toKind: "session"},
	{table: "components", fromKind: "component", kind: "part_of", toKind: "component"},
	{table: "component_depends", fromKind: "component", kind: "depends_on", toKind: "component"},
	{table: "issue_component_members", fromKind: "issue", kind: "affects", toKind: "component"},
	{table: "block_refs", fromKind: "block"},
	{table: "graph_tuples"},
	{table: "graph_tuples", fromKind: "lens_block"},
	{table: "document_blocks", fromKind: "block", kind: "part_of", toKind: "artifact"},
	{table: "document_blocks", fromKind: "block", kind: "part_of", toKind: "artifact"},
	{table: "comment_blocks", fromKind: "comment_block", kind: "part_of", toKind: "comment"},
	{table: "message_blocks", fromKind: "message_block", kind: "part_of", toKind: "message"},
	{table: "ask_blocks", fromKind: "ask_block", kind: "part_of", toKind: "ask"},
	{table: "comment_block_refs", fromKind: "comment_block"},
	{table: "message_block_refs", fromKind: "message_block"},
	{table: "ask_block_refs", fromKind: "ask_block"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "comment_block"},
	{table: "comments", fromKind: "comment", kind: "replies_to", toKind: "ask_block"},
	{table: "messages", fromKind: "message", kind: "replies_to", toKind: "message_block"},
}

func TestTheGraphViewGainsNoArmTheBacklinkCountDoesNotKnow(t *testing.T) {
	t.Parallel()
	fixture := newBacklinkFixture(t)
	var definition string
	if err := fixture.database.Pool.QueryRow(context.Background(),
		`select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatalf("read the graph_edges definition: %v", err)
	}

	got := parseGraphViewArms(t, definition)
	gotText, wantText := armTexts(got), armTexts(graphViewArms)
	if !slices.Equal(gotText, wantText) {
		t.Fatalf("graph_edges' arms are not the arms this test knows.\nthe view:\n  %s\nthis test:\n  %s\n"+
			"Declare each new arm in backlinkArms (or, when its to_kind is a column, in mentionBacklinkArms), "+
			"add it to graphViewArms in this test, and fill it in newBacklinkFixture.",
			strings.Join(gotText, "\n  "), strings.Join(wantText, "\n  "))
	}

	var declared, viewed []string
	for kind, arms := range backlinkArms {
		for _, arm := range arms {
			if len(arm.storedFrom) > 0 {
				continue
			}
			declared = append(declared, kind+"/"+arm.kind)
			if arm.named != "" {
				declared = append(declared, kind+"/"+arm.kind)
			}
		}
	}
	mentionTables := map[string]bool{}
	for _, arm := range mentionBacklinkArms(backlinkTarget{kind: "issue"}, nil) {
		match := regexp.MustCompile(`\bfrom (\w+)`).FindStringSubmatch(arm)
		if match == nil {
			t.Fatalf("a mention arm names no table: %s", arm)
		}
		mentionTables[match[1]] = false
	}
	for _, arm := range got {
		if arm.fromKind == string(ItemMessage) || arm.fromKind == ItemMessage.BlockKind() {
			continue
		}
		if arm.toKind != "" {
			viewed = append(viewed, arm.toKind+"/"+arm.kind)
		} else if _, ok := mentionTables[arm.table]; !ok {
			t.Errorf("the view's arm over %s selects its to_kind as a column, but mentionBacklinkArms does not read %s", arm.table, arm.table)
		} else {
			mentionTables[arm.table] = true
		}
		if arm.fromKind != "" && !slices.Contains(nodeKinds, arm.fromKind) {
			t.Errorf("the view's arm over %s writes from_kind %q, which nodeRegistry does not resolve: "+
				"BacklinkCounts filters the source kind on the refs arm alone, which is exact only while every other arm's source kind is one this build reads",
				arm.table, arm.fromKind)
		}
	}
	for table, seen := range mentionTables {
		if !seen {
			t.Errorf("mentionBacklinkArms reads %s, but no arm of the view selects its to_kind as a column from it", table)
		}
	}
	slices.Sort(declared)
	slices.Sort(viewed)
	if !slices.Equal(declared, viewed) {
		t.Errorf("backlinkArms declares %v; the view's literal-kind arms are %v", declared, viewed)
	}
}

func armTexts(arms []graphViewArm) []string {
	texts := make([]string, 0, len(arms))
	for _, arm := range arms {
		texts = append(texts, arm.String())
	}
	slices.Sort(texts)
	return texts
}

var (
	armLiteralItem = regexp.MustCompile(`^'([^']*)'::text AS (\w+)$`)
	armColumnItem  = regexp.MustCompile(`^[a-z_][a-z0-9_]*\.(\w+)$`)
)

func parseGraphViewArms(t *testing.T, definition string) []graphViewArm {
	t.Helper()
	body := strings.TrimSuffix(strings.TrimRight(definition, "\n"), ";")
	var arms []graphViewArm
	for index, text := range strings.Split(body, "\nUNION ALL\n") {
		where := fmt.Sprintf("arm %d of graph_edges", index+1)
		lines := strings.Split(text, "\n")
		if !strings.HasPrefix(lines[0], " SELECT ") {
			t.Fatalf("%s does not open with a SELECT: %q", where, lines[0])
		}
		items := []string{strings.TrimPrefix(lines[0], " SELECT ")}
		table := ""
		for _, line := range lines[1:] {
			if rest, found := strings.CutPrefix(line, "   FROM "); found {
				fields := strings.Fields(rest)
				if len(fields) == 0 {
					t.Fatalf("%s names no relation after its FROM: %q", where, line)
				}
				table = fields[0]
				if table == "(" {
					table = subSelectRelation(t, where, lines)
				}
				break
			}
			if !strings.HasPrefix(line, "    ") {
				t.Fatalf("%s holds a line that is neither a select item nor its FROM: %q", where, line)
			}
			items = append(items, strings.TrimPrefix(line, "    "))
		}
		if table == "" {
			t.Fatalf("%s has no FROM line:\n%s", where, text)
		}
		if len(items) != 8 {
			t.Fatalf("%s selects %d items; want the view's 8, one per column:\n%s", where, len(items), text)
		}
		for position, item := range items {
			last := position == len(items)-1
			if strings.HasSuffix(item, ",") == last {
				t.Fatalf("%s: select item %q is not one item on one line", where, item)
			}
			items[position] = strings.TrimSuffix(item, ",")
		}
		arms = append(arms, graphViewArm{
			table:    table,
			fromKind: armLiteral(t, where, items[0], "from_kind"),
			kind:     armLiteral(t, where, items[2], "kind"),
			toKind:   armLiteral(t, where, items[3], "to_kind"),
		})
	}
	return arms
}

func subSelectRelation(t *testing.T, where string, lines []string) string {
	t.Helper()
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) <= len("   ") {
			continue
		}
		if rest, found := strings.CutPrefix(trimmed, "FROM "); found {
			if fields := strings.Fields(rest); len(fields) > 0 && fields[0] != "(" {
				return fields[0]
			}
		}
	}
	t.Fatalf("%s opens a sub-select that names no relation:\n%s", where, strings.Join(lines, "\n"))
	return ""
}

func armLiteral(t *testing.T, where, item, column string) string {
	t.Helper()
	if match := armLiteralItem.FindStringSubmatch(item); match != nil {
		if match[2] != column {
			t.Fatalf("%s: select item %q fills %s, not %s", where, item, match[2], column)
		}
		return match[1]
	}
	if match := armColumnItem.FindStringSubmatch(item); match != nil {
		if match[1] != column {
			t.Fatalf("%s: select item %q fills %s, not %s", where, item, match[1], column)
		}
		return ""
	}
	t.Fatalf("%s: select item %q for %s is neither a '<value>'::text AS <name> literal nor a column reference", where, item, column)
	return ""
}
