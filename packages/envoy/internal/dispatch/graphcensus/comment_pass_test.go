package graphcensus

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type movedPost struct {
	id            string
	issueKey      *string
	author        model.Actor
	createdAt     time.Time
	directSession *string
	replyTo       *string
}

func insertMovedPost(ctx context.Context, tx pgx.Tx, post movedPost) error {
	author, err := json.Marshal(post.author)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into comments (id, issue_key, author, body, created_at, moved, direct_session_id, reply_to, answers)
		values ($1, $2, $3, 'A post the copy carried.', $4, true, $5, $6, $6)
	`, post.id, post.issueKey, author, post.createdAt, post.directSession, post.replyTo)
	return err
}

func writeMovedPost(t *testing.T, database *store.Store, post movedPost) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the moved post's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := insertMovedPost(ctx, tx, post); err != nil {
		t.Fatalf("write the moved post %s: %v", post.id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the moved post %s: %v", post.id, err)
	}
}

func writeMovedPostWithEvent(t *testing.T, writes addressingWrites, post movedPost, eventType string, target *string) int64 {
	t.Helper()
	return writes.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		if err := insertMovedPost(ctx, tx, post); err != nil {
			return model.Event{}, err
		}
		message := model.Message{
			ID: post.id, IssueKey: post.issueKey, Author: post.author, Body: "A post the copy carried.",
			Target: target, InReplyTo: post.replyTo, CreatedAt: post.createdAt,
		}
		return model.Event{IssueKey: post.issueKey, Type: eventType, Actor: post.author, Payload: model.MessageEventPayload{Message: message}}, nil
	}).ID
}

func writePartylessCommentNode(t *testing.T, database *store.Store, id string, author model.Actor, at time.Time, cause int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the partyless node's write: %v", err)
	}
	defer tx.Rollback(ctx)
	node, tuples := graphstore.CommentFacts(nil, id, author, at, cause, "", "", "", nil)
	nodes := []graphstore.Node{node}
	if authors, facts, named := graphstore.AuthorFacts(graphstore.KindComment, id, author, at, cause); named {
		nodes, tuples = append(nodes, authors...), append(tuples, facts...)
	}
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("write the partyless node of %s: %v", id, err)
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
		t.Fatalf("set dispatch.mirroring: %v", err)
	}
	if _, err := tx.Exec(ctx, `update comments set node_kind = $2, node_address = $1 where id = $1::uuid`, id, graphstore.KindComment); err != nil {
		t.Fatalf("name the partyless node on %s: %v", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the partyless node of %s: %v", id, err)
	}
}

func requireCommentScope(t *testing.T, database *store.Store, id, what, project string, parties ...string) {
	t.Helper()
	node, found, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindComment, id)
	if err != nil || !found {
		t.Fatalf("read the node of %s (%s): found %t, %v", what, id, found, err)
	}
	slices.Sort(parties)
	held := slices.Clone(node.Parties)
	slices.Sort(held)
	if node.Project != project || !slices.Equal(held, parties) {
		t.Errorf("the node of %s stands in project %q between %v, want project %q between %v", what, node.Project, held, project, parties)
	}
}

// The comment pass (WriteOwedCommentNodes) states the node and the facts of every comment the bridge
// made from a message, rows that name no node: a moved issue post, the root of a moved direct conversation and a session's reply in it, and a direct post
// whose message has no event. Each node stands in its issue's project or between its conversation's
// parties - the thread head's author and the session - and it and every tuple out of it are caused
// by the post's own message event, message.created for a root and message.answered for a reply, or
// by the sentinel where its message's writer appended none. A direct post whose node a build before
// this one stated with no parties gets its conversation's parties too. Then the store census's
// comparison of the comments with their nodes and the project census of the comments read no
// difference, and the comment's own address resolves to it.
//
// Before the pass the census reads each moved post as a row naming no node: so the test fails on a
// pass that writes no comment, on a cause read off comment.created alone (the sentinel then causes
// every moved post), and on the parties read off a conversation's file alone (a direct post's node
// then stands between no parties, and the partyless node keeps none).
func TestTheCensusPassStatesEachNodelessCommentsGraphFacts(t *testing.T) {
	ctx := context.Background()
	writes := newAddressingWrites(t)
	database := writes.database
	alice := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: "ses_moved_direct"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	issueKey, directSession, otherSession := "CENS-1", session.ID, "ses_moved_partyless"
	sessionTarget := "session:" + directSession

	issuePost := movedPost{id: uuid.NewString(), issueKey: &issueKey, author: alice, createdAt: at}
	issueEvent := writeMovedPostWithEvent(t, writes, issuePost, "message.created", nil)
	root := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(time.Minute), directSession: &directSession}
	rootEvent := writeMovedPostWithEvent(t, writes, root, "message.created", &sessionTarget)
	reply := movedPost{id: uuid.NewString(), author: session, createdAt: at.Add(2 * time.Minute), directSession: &directSession, replyTo: &root.id}
	replyEvent := writeMovedPostWithEvent(t, writes, reply, "message.answered", &sessionTarget)
	eventless := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(3 * time.Minute), directSession: &directSession}
	writeMovedPost(t, database, eventless)
	partyless := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(4 * time.Minute), directSession: &otherSession}
	writeMovedPost(t, database, partyless)
	writePartylessCommentNode(t, database, partyless.id, alice, partyless.createdAt, graphstore.NoEvent)

	before := storeCensusOf(t, database)
	if comments := censusKind(t, before, "comment"); comments.Moved != 4 || comments.RowDifferences != 0 {
		t.Fatalf("before the pass the census reads %+v, want 4 moved comment rows naming no node and no row difference", comments)
	}

	incomplete, err := ProjectIncomplete(ctx, database.Pool, nil)
	if want := "comment " + partyless.id + ": unscoped" + tickCure; err != nil || !slices.Contains(incomplete, want) {
		t.Errorf("before the pass ProjectIncomplete answers %q (%v), which lacks %q", incomplete, err, want)
	}

	if rows, more, err := WriteOwedCommentNodes(ctx, database, 1); err != nil || rows != 5 || more {
		t.Fatalf("the pass of one batch answered %d row(s), more %t (%v), want the four moved posts' nodes, the partyless one's parties and none left", rows, more, err)
	}

	requireCommentCause(t, database, issuePost.id, issueEvent)
	requireCommentCause(t, database, root.id, rootEvent)
	requireCommentCause(t, database, reply.id, replyEvent)
	requireCommentCause(t, database, eventless.id, graphstore.NoEvent)
	requireCommentScope(t, database, issuePost.id, "the moved issue post", "CENS")
	requireCommentScope(t, database, root.id, "the moved direct root", "", "person:alice", sessionTarget)
	requireCommentScope(t, database, reply.id, "the session's moved reply", "", "person:alice", sessionTarget)
	requireCommentScope(t, database, eventless.id, "the moved post with no event", "", "person:alice", sessionTarget)
	requireCommentScope(t, database, partyless.id, "the direct post an earlier census stated partyless", "", "person:alice", "session:"+otherSession)
	if stated, err := graphstore.History(ctx, database.Pool, graphstore.KindComment, partyless.id, graphstore.AttributeParties); err != nil || len(stated) != 1 ||
		stated[0].ToID != "person:alice session:"+otherSession || !stated[0].At.Equal(partyless.createdAt) || stated[0].SourceEvent != graphstore.NoEvent {
		t.Errorf("the log states the parties %+v of the partyless direct post (%v), want them once, at its node's time under its node's cause", stated, err)
	}
	if rows, more, err := WriteOwedCommentNodes(ctx, database, 1); err != nil || rows != 0 || more {
		t.Errorf("a second pass answered %d row(s), more %t (%v), want nothing written", rows, more, err)
	}

	after := storeCensusOf(t, database)
	comments := censusKind(t, after, "comment")
	for _, difference := range append(slices.Clone(comments.ReportedRows), comments.ReportedNodes...) {
		t.Errorf("after the pass the census reads a comment difference at %s: %s", difference.At, difference.Cause)
	}
	if comments.Rows < 5 || comments.Moved != 0 || comments.RowDifferences != 0 || comments.NodeDifferences != 0 {
		t.Errorf("after the pass the census of the comments reads %+v, want every moved post's row with its node and no difference", comments)
	}
	for _, kind := range after.Projects {
		if kind.Kind == graphstore.KindComment && (kind.Rows < 5 || kind.Moved != 0 || kind.Findings() != 0) {
			t.Errorf("after the pass the project census of the comments reads %+v, want every moved post's node in its project or between its parties", kind)
		}
	}

	reader := model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}
	for _, id := range []string{issuePost.id, root.id, reply.id, eventless.id} {
		node, found, err := refs.Node(ctx, database.Pool, reader, graphstore.KindComment, id, false)
		if err != nil || !found || node.ID != id {
			t.Errorf("the address of moved post %s resolves to %+v (found %t, %v), want the post", id, node, found, err)
		}
	}
}

func TestTheCommentPassStopsAtItsBatchBound(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	seedIdentityIssue(t, database, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "alice"})
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select 'IDEN-1', '{"kind":"user","id":"alice"}', 'Remark ' || n from generate_series(1, $1::int) n
	`, commentBatch+1); err != nil {
		t.Fatalf("write one comment more than a batch holds, naming no node: %v", err)
	}
	if rows, more, err := WriteOwedCommentNodes(ctx, database, 1); err != nil || rows != commentBatch || !more {
		t.Fatalf("a pass of one batch answered %d row(s), more %t (%v), want %d and more", rows, more, err, commentBatch)
	}
	if rows, more, err := WriteOwedCommentNodes(ctx, database, 1); err != nil || rows != 1 || more {
		t.Fatalf("the next pass answered %d row(s), more %t (%v), want the one comment left and no more", rows, more, err)
	}
}

func TestTheCommentPassGoesOnPastADirectPostWhoseScopeItCannotRead(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	const unreadable, standing, session = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "ses_direct"
	if _, err := database.Pool.Exec(ctx, `
		select set_config('dispatch.mirroring', 'on', true);
		insert into comments (id, author, body, direct_session_id, created_at, moved) values
			('`+unreadable+`', '{"kind":"user","id":7}', 'An author no build can read.', '`+session+`', '2026-12-01 09:00:00+00', true),
			('`+standing+`', '{"kind":"user","id":"alice"}', 'One.', '`+session+`', '2026-12-01 09:01:00+00', true);
	`); err != nil {
		t.Fatalf("write the direct posts: %v", err)
	}
	for _, id := range []string{unreadable, standing} {
		writePartylessCommentNode(t, database, id, model.Actor{Kind: "user", ID: "alice"}, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), graphstore.NoEvent)
	}
	for run, want := range []int64{1, 0} {
		rows, more, err := WriteOwedCommentNodes(ctx, database, 1)
		if rows != want || more || err == nil || !strings.Contains(err.Error(), unreadable) {
			t.Fatalf("pass %d answered %d row(s), more %t (%v), want %d, no more, and an error that names %s", run+1, rows, more, err, want, unreadable)
		}
	}
	requireCommentScope(t, database, standing, "the direct post after it", "", "person:alice", "session:"+session)
}
