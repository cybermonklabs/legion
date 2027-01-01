package graphcensus

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type restoreFixture struct {
	spec, decisions, notes       testDocument
	returning, moving, colliding string
}

type testDocument struct{ id, refKey string }

func seedRestoreFixture(t *testing.T, database *store.Store) restoreFixture {
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed the issue", `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`)
	document := func(slug, name string, primary bool, role *string) testDocument {
		t.Helper()
		var written testDocument
		if err := database.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, role, created_by)
			values ('CORE-1', 'CORE', $1, $2, 'doc', $3, $4, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, slug, name, primary, role).Scan(&written.id, &written.refKey); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		exec("write version 1 of "+name, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1::uuid, 1, 'Version one.', '[{"kind":"user","id":"alice"}]')
		`, written.id)
		exec("stand the block index of "+name, `update document_block_versions set version = 1 where artifact_id = $1::uuid`, written.id)
		return written
	}
	decisionsRole := "decisions"
	fixture := restoreFixture{
		spec:      document("spec", "spec.md", true, nil),
		decisions: document("decisions-md", "decisions.md", false, &decisionsRole),
		notes:     document("notes-md", "notes.md", false, nil),
	}
	insertTestBlock(t, database, fixture.spec, "held-x", "paragraph")
	insertTestBlock(t, database, fixture.decisions, "ask-b", "ask")
	insertTestBlock(t, database, fixture.notes, "cites", "paragraph")
	fixture.returning = seedAnsweredAsk(t, database, fixture.spec, "ask-a")
	fixture.colliding = seedAnsweredAsk(t, database, fixture.spec, "held-x")
	fixture.moving = seedAnsweredAsk(t, database, fixture.decisions, "ask-b")
	return fixture
}

func insertTestBlock(t *testing.T, database *store.Store, document testDocument, blockID, blockType string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, $2, $3, $4, '', $5, 1, now());
	`, document.id, blockID, document.refKey+"#"+blockID, blockType, "Block "+blockID+"."); err != nil {
		t.Fatalf("write block %s of %s: %v", blockID, document.refKey, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, $2, 1, $3)
	`, document.id, blockID, "Block "+blockID+"."); err != nil {
		t.Fatalf("record the text of block %s of %s: %v", blockID, document.refKey, err)
	}
}

func seedAnsweredAsk(t *testing.T, database *store.Store, document testDocument, blockID string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, anchor, block_artifact_id, block_id, state, answer)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Ship it?', jsonb_build_object('artifact_id', $1::text),
		        $1::uuid, $2, 'answered', jsonb_build_object('user', 'bob', 'text', 'Yes.', 'selected', '[]'::jsonb, 'at', now()))
		returning id::text
	`, document.id, blockID).Scan(&id); err != nil {
		t.Fatalf("write the ask of block %s: %v", blockID, err)
	}
	at := time.Now().UTC()
	writeTestTuples(t, database, []graphstore.Node{graphstore.AskNode(id, "CORE", nil, censusWriter, at)}, []graphstore.Tuple{{
		FromKind: graphstore.KindAsk, FromID: id, Kind: graphstore.TupleAnswerState,
		ToKind: graphstore.KindValue, ToID: asks.StateAnswered,
		At: at, Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
	}})
	return id
}

func writeTestTuples(t *testing.T, database *store.Store, nodes []graphstore.Node, tuples []graphstore.Tuple) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the store write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("write the store: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the store write: %v", err)
	}
}

func citeFromComment(t *testing.T, database *store.Store, comment, target string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'block', $2)
	`, comment, target); err != nil {
		t.Fatalf("cite %s from comment %s: %v", target, comment, err)
	}
}

func citeFromNotes(t *testing.T, database *store.Store, notes testDocument, target string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'block', $2)
	`, notes.id, target); err != nil {
		t.Fatalf("cite %s from %s: %v", target, notes.refKey, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ($1::uuid, 'cites', $3, 'block', $2, 1)
	`, notes.id, target, notes.refKey+"#cites"); err != nil {
		t.Fatalf("cite %s from a block of %s: %v", target, notes.refKey, err)
	}
}

func declining(asks ...string) ReturnDeclined {
	return func(_ context.Context, _ store.Queryer, work RestoreWork) (bool, error) {
		return slices.Contains(asks, work.Ask), nil
	}
}

func danglingOf(t *testing.T, database *store.Store, declined ReturnDeclined) (moved, returning []string) {
	t.Helper()
	ctx := context.Background()
	work, err := ReadRestoreWork(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the restore's work: %v", err)
	}
	report, err := danglingCitations(ctx, database.Pool, work, declined)
	if err != nil {
		t.Fatalf("count the dangling citations: %v", err)
	}
	for _, citation := range report.Citations {
		cited := citation.SourceKind + ":" + citation.SourceID + " -> " + citation.Target
		switch citation.Set {
		case DanglingMoved:
			moved = append(moved, cited)
		case DanglingReturning:
			returning = append(returning, cited)
		default:
			t.Fatalf("the counter counted %+v in a set it has none of", citation)
		}
	}
	if int64(len(moved)) != report.Count(DanglingMoved) || int64(len(returning)) != report.Count(DanglingReturning) {
		t.Fatalf("the report counts %d and %d, and holds %v and %v", report.Count(DanglingMoved), report.Count(DanglingReturning), moved, returning)
	}
	return moved, returning
}

func TestTheDanglingCounterReadsBothSetsAroundAMove(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	fixture := seedRestoreFixture(t, database)
	oldAddress := fixture.decisions.refKey + "#ask-b"
	newAddress := fixture.spec.refKey + "#ask-b"
	returningAddress := fixture.spec.refKey + "#ask-a"
	editedOut := fixture.decisions.refKey + "#edited-out"
	firstComment, secondComment := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	citeFromComment(t, database, firstComment, oldAddress)
	citeFromNotes(t, database, fixture.notes, oldAddress)
	citeFromComment(t, database, secondComment, returningAddress)
	citeFromNotes(t, database, fixture.notes, returningAddress)
	citeFromComment(t, database, firstComment, fixture.decisions.refKey+"#never-held")
	citeFromComment(t, database, firstComment, fixture.spec.refKey+"#held-x")
	if _, err := database.Pool.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text) values ($1::uuid, 'edited-out', 1, 'A section an edit deleted.')
	`, fixture.decisions.id); err != nil {
		t.Fatalf("record the text of the block an edit deleted: %v", err)
	}
	citeFromComment(t, database, secondComment, editedOut)

	work, err := ReadRestoreWork(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the restore's work: %v", err)
	}
	wantWork := []RestoreWork{
		{Shape: RestoreMoves, Issue: "CORE-1", Ask: fixture.moving, Address: oldAddress, BlockID: "ask-b", Spec: fixture.spec.refKey},
		{Shape: RestoreReturns, Issue: "CORE-1", Ask: fixture.returning, Address: returningAddress, BlockID: "ask-a", Spec: fixture.spec.refKey},
		{Shape: RestoreReturns, Issue: "CORE-1", Ask: fixture.colliding, Address: fixture.spec.refKey + "#held-x", BlockID: "held-x", Spec: fixture.spec.refKey, Collides: true},
	}
	if !reflect.DeepEqual(work, wantWork) {
		t.Fatalf("the restore's work is\n%+v\nwant\n%+v", work, wantWork)
	}
	if collisions := CollisionsOf(work); !reflect.DeepEqual(collisions, []Collision{{Issue: "CORE-1", BlockID: "held-x"}}) {
		t.Fatalf("the collision census is %+v, want held-x of CORE-1 alone", collisions)
	}

	moved, returning := danglingOf(t, database, declining())
	wantReturning := []string{"artifact:" + fixture.notes.id + " -> " + returningAddress, "comment:" + secondComment + " -> " + returningAddress}
	if len(moved) != 0 || !reflect.DeepEqual(returning, wantReturning) {
		t.Fatalf("before the move the counter reads moved %v and returning %v, want none and %v", moved, returning, wantReturning)
	}
	if _, returning = danglingOf(t, database, declining(fixture.returning)); len(returning) != 0 {
		t.Fatalf("with the return of %s declined the counter reads returning %v, want none: the restore writes no block back there", fixture.returning, returning)
	}
	if _, err := danglingCitations(ctx, database.Pool, work, nil); !errors.Is(err, ErrNoReturnDeclined) {
		t.Fatalf("the counter given no test of the returns the restore declines answered %v, want %v", err, ErrNoReturnDeclined)
	}
	report, err := StoreCensus(ctx, database.Pool.Config().ConnString(), false, declining())
	if err != nil {
		t.Fatalf("take the store census: %v", err)
	}
	var printed strings.Builder
	report.WriteVerbose(&printed)
	for _, line := range []string{
		"census: dangling_citations moved=0 returning=2\n",
		"census: dangling_citation set=returning from=comment:" + secondComment + " to=" + returningAddress + "\n",
		"census: collisions issue=CORE-1 block=held-x\n",
	} {
		if !strings.Contains(printed.String(), line) {
			t.Fatalf("the census prints no line %q:\n%s", line, printed.String())
		}
	}

	if _, err := database.Pool.Exec(ctx, `
		delete from document_blocks where artifact_id = $1::uuid and block_id = 'ask-b'
	`, fixture.decisions.id); err != nil {
		t.Fatalf("move the ask block out of the decisions document: %v", err)
	}
	facts.ExecItems(t, database.Pool, `update asks set block_artifact_id = $1::uuid where id = $2::uuid`, fixture.spec.id, fixture.moving)
	insertTestBlock(t, database, fixture.spec, "ask-b", "ask")
	move := graphstore.Tuple{FromKind: refs.BlockNodeKind, FromID: oldAddress, Kind: graphstore.TupleMovedTo, ToKind: refs.BlockNodeKind, ToID: newAddress, Asserted: true}
	appendTuple(t, database, move)
	if moved, _ = danglingOf(t, database, declining()); len(moved) != 0 {
		t.Fatalf("the move with its moved_to reads the moved set %v, want none", moved)
	}

	move.Asserted = false
	appendTuple(t, database, move)
	moved, _ = danglingOf(t, database, declining())
	wantMoved := []string{"artifact:" + fixture.notes.id + " -> " + oldAddress, "comment:" + firstComment + " -> " + oldAddress}
	if !reflect.DeepEqual(moved, wantMoved) {
		t.Fatalf("a move whose moved_to is retracted reads the moved set %v, want its two citations %v", moved, wantMoved)
	}

	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_retirements (artifact_id, versions_through)
		values ($1::uuid, coalesce((select max(number) from artifact_versions where artifact_id = $1::uuid), 0))
	`, fixture.decisions.id); err != nil {
		t.Fatalf("record the decisions document's retirement: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update artifacts set role = null where id = $1::uuid`, fixture.decisions.id); err != nil {
		t.Fatalf("clear the decisions document's role: %v", err)
	}
	if moved, _ = danglingOf(t, database, declining()); !reflect.DeepEqual(moved, wantMoved) {
		t.Fatalf("once the decisions document is retired the moved set reads %v, want the move's two citations %v still", moved, wantMoved)
	}

	move.Asserted = true
	appendTuple(t, database, move)
	insertTestBlock(t, database, fixture.spec, "ask-a", "ask")
	moved, returning = danglingOf(t, database, declining())
	if len(moved) != 0 || len(returning) != 0 {
		t.Fatalf("after the move and the return the counter reads moved %v and returning %v, want none of either", moved, returning)
	}
}

// Every stored message is a comment with the same id, and the copy gives the comment the message's
// own references and its blocks' links as well, so the counter reads a moved post's citation once,
// as the comment's. Of two moved issue messages that cite the returning ask's old
// address, one cites it from its text and the other from one of its blocks.
func TestTheDanglingCounterCountsAMovedPostsCitationOnce(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	fixture := seedRestoreFixture(t, database)
	returningAddress := fixture.spec.refKey + "#ask-a"
	message := func(body string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text
		`, body).Scan(&id); err != nil {
			t.Fatalf("write the message %q: %v", body, err)
		}
		return id
	}
	fromText := message("Its text cites the returning ask.")
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'block', $2)
	`, fromText, returningAddress); err != nil {
		t.Fatalf("cite %s from the text of message %s: %v", returningAddress, fromText, err)
	}
	fromBlock := message("Its block cites the returning ask.")
	if _, err := database.Pool.Exec(ctx, `
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ($1::uuid, 'b1', 'message/' || $1::uuid || '#b1', 0, 'paragraph', 'sha-b1', 'Its block cites', now(), now())
	`, fromBlock); err != nil {
		t.Fatalf("index the block of message %s: %v", fromBlock, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id)
		values ($1::uuid, 'b1', 'message/' || $1::uuid || '#b1', 'block', $2)
	`, fromBlock, returningAddress); err != nil {
		t.Fatalf("cite %s from the block of message %s: %v", returningAddress, fromBlock, err)
	}
	copied := []string{fromText, fromBlock}
	for _, statement := range []string{
		`delete from comments where id = any($1::uuid[])`, `select message_comments_make($1::uuid[])`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, copied); err != nil {
			t.Fatalf("make the messages' comments as the copy does (%s): %v", statement, err)
		}
	}

	_, returning := danglingOf(t, database, declining())
	want := []string{"comment:" + fromText + " -> " + returningAddress, "comment:" + fromBlock + " -> " + returningAddress}
	slices.Sort(want)
	if !reflect.DeepEqual(returning, want) {
		t.Fatalf("the counter reads the returning set %v, want each moved post once, as its comment: %v", returning, want)
	}
}

// A direct post, a comment of no issue and no document, counts as no reference of what it names. Of
// two direct posts and two comments of an issue that cite the returning ask's old address, one of
// each from its text and the other from one of its blocks, the counter reads the issue's two alone.
func TestTheDanglingCounterCountsNoCitationOfADirectPost(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	fixture := seedRestoreFixture(t, database)
	returningAddress := fixture.spec.refKey + "#ask-a"
	comment := func(owner, value string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (`+owner+`, author, body) values ($1, '{"kind":"user","id":"alice"}', 'It cites the returning ask.') returning id::text
		`, value).Scan(&id); err != nil {
			t.Fatalf("write a comment whose %s is %s: %v", owner, value, err)
		}
		return id
	}
	citeFromBlock := func(comment string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'comment/' || $1::uuid || '#b1', 0, 'paragraph', 'sha-b1', 'It cites', 1, now())
		`, comment); err != nil {
			t.Fatalf("index the block of comment %s: %v", comment, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
			values ($1::uuid, 'b1', 'comment/' || $1::uuid || '#b1', 'block', $2)
		`, comment, returningAddress); err != nil {
			t.Fatalf("cite %s from the block of comment %s: %v", returningAddress, comment, err)
		}
	}
	citeFromComment(t, database, comment("direct_session_id", "s-direct"), returningAddress)
	citeFromBlock(comment("direct_session_id", "s-direct"))
	fromText, fromBlock := comment("issue_key", "CORE-1"), comment("issue_key", "CORE-1")
	citeFromComment(t, database, fromText, returningAddress)
	citeFromBlock(fromBlock)

	_, returning := danglingOf(t, database, declining())
	want := []string{"comment:" + fromText + " -> " + returningAddress, "comment:" + fromBlock + " -> " + returningAddress}
	slices.Sort(want)
	if !reflect.DeepEqual(returning, want) {
		t.Fatalf("the counter reads the returning set %v, want the citations of the issue's comments alone: %v", returning, want)
	}
}
