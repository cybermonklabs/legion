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
)

// movedPost is one comment the copy or the mirror writes from a message: its row's columns as the
// copy writes them, and none of them names a node.
type movedPost struct {
	id                         string
	issueKey                   *string
	author                     model.Actor
	createdAt                  time.Time
	directSession, carriedRole *string
	replyTo                    *string
}

// insertMovedPost writes post's comments row in tx as the copy and the mirror write one: under the
// mirroring guard, marked moved, naming no node.
func insertMovedPost(ctx context.Context, tx pgx.Tx, post movedPost) error {
	author, err := json.Marshal(post.author)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into comments (id, issue_key, author, body, created_at, moved, direct_session_id, carried_role, reply_to, answers, send_key_form)
		values ($1, $2, $3, 'A post the copy carried.', $4, true, $5, $6, $7, $7, 'message')
	`, post.id, post.issueKey, author, post.createdAt, post.directSession, post.carriedRole, post.replyTo)
	return err
}

// writeMovedPost writes post with no event, as the copy carries a message whose writer appended
// none: a post to a role no attempt has brought to a session yet.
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

// writeMovedPostWithEvent writes post beside the message event its message's writer appended,
// eventType (message.created for a root, message.answered for a reply), whose payload is the
// message under the post's id, sent to target: the event a moved post's comment row has, which
// names the message the comment twins.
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

// writePartylessCommentNode states the node of comment id as a build before this one's census
// states a comment's node from the comments row alone (refs.CommentsNamingNoNode at that build),
// caused by cause: its facts, who wrote it and its base attributes, with no project and no
// parties, and names it on the row.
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
		t.Fatalf("set the mirroring guard: %v", err)
	}
	if _, err := tx.Exec(ctx, `update comments set node_kind = $2, node_address = $1 where id = $1::uuid`, id, graphstore.KindComment); err != nil {
		t.Fatalf("name the partyless node on %s: %v", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the partyless node of %s: %v", id, err)
	}
}

// requireCommentScope fails unless comment id's node stands in project and between parties.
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

// The comment pass of the block-index tick's object pass (WriteOwedObjectNodes) states the node
// and the facts of every comment the copy and the mirror wrote from a message, rows that name no
// node: a moved issue post, the root of a moved direct conversation and a session's reply in it,
// and a moved post to a role no attempt has brought to a session yet. Each node stands in its
// issue's project or between its conversation's parties - the thread head's author and the
// post's owner, its session or, with none, the role of its mark - and it and every tuple out of it
// are caused by the post's own message event, message.created for a root and message.answered for
// a reply, or by the sentinel where its message's writer appended none. A direct post whose node a
// build before this one stated with no parties gets its conversation's parties too. Then the
// store census's comparison of the comments with their nodes and the project census of the
// comments read no difference, and the comment's own address resolves to it.
//
// The pass runs with a batch budget of one, which the four kinds spend on the issue the seed
// writes with no node: the comments have a budget of their own.
//
// Before the pass the census reads each moved post as a row naming no node: so the test fails on
// a pass that writes no comment, on a cause read off comment.created alone (the sentinel then
// causes every moved post), and on the parties read off a conversation's file alone (a direct
// post's node then stands between no parties, and the partyless node keeps none).
func TestTheCensusPassStatesEachNodelessCommentsGraphFacts(t *testing.T) {
	ctx := context.Background()
	writes := newAddressingWrites(t)
	database := writes.database
	alice := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: "ses_moved_direct"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	issueKey, directSession, otherSession, role := "CENS-1", session.ID, "ses_moved_partyless", "role:reviewer"
	sessionTarget := "session:" + directSession

	issuePost := movedPost{id: uuid.NewString(), issueKey: &issueKey, author: alice, createdAt: at}
	issueEvent := writeMovedPostWithEvent(t, writes, issuePost, "message.created", nil)
	root := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(time.Minute), directSession: &directSession}
	rootEvent := writeMovedPostWithEvent(t, writes, root, "message.created", &sessionTarget)
	reply := movedPost{id: uuid.NewString(), author: session, createdAt: at.Add(2 * time.Minute), directSession: &directSession, replyTo: &root.id}
	replyEvent := writeMovedPostWithEvent(t, writes, reply, "message.answered", &sessionTarget)
	rolePost := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(3 * time.Minute), carriedRole: &role}
	writeMovedPost(t, database, rolePost)
	partyless := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(4 * time.Minute), directSession: &otherSession}
	writeMovedPost(t, database, partyless)
	writePartylessCommentNode(t, database, partyless.id, alice, partyless.createdAt, graphstore.NoEvent)

	before := storeCensusOf(t, database)
	if comments := censusKind(t, before, "comment"); comments.Moved != 4 || comments.RowDifferences != 0 {
		t.Fatalf("before the pass the census reads %+v, want 4 moved comment rows naming no node and no row difference", comments)
	}

	pass, err := WriteOwedObjectNodes(ctx, database, 1)
	if err != nil || pass.More {
		t.Fatalf("the object pass of one batch answered %+v and %v, want the comments written on a budget of their own and none left", pass, err)
	}

	requireCommentCause(t, database, issuePost.id, issueEvent)
	requireCommentCause(t, database, root.id, rootEvent)
	requireCommentCause(t, database, reply.id, replyEvent)
	requireCommentCause(t, database, rolePost.id, graphstore.NoEvent)
	requireCommentScope(t, database, issuePost.id, "the moved issue post", "CENS")
	requireCommentScope(t, database, root.id, "the moved direct root", "", "person:alice", sessionTarget)
	requireCommentScope(t, database, reply.id, "the session's moved reply", "", "person:alice", sessionTarget)
	requireCommentScope(t, database, rolePost.id, "the moved post to a role", "", "person:alice", role)
	requireCommentScope(t, database, partyless.id, "the direct post an earlier census stated partyless", "", "person:alice", "session:"+otherSession)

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

	reader := model.Actor{Kind: "user", ID: "alice"}
	for _, id := range []string{issuePost.id, root.id, reply.id, rolePost.id} {
		node, found, err := refs.Node(ctx, database.Pool, reader, graphstore.KindComment, id, false)
		if err != nil || !found || node.ID != id {
			t.Errorf("the address of moved post %s resolves to %+v (found %t, %v), want the post", id, node, found, err)
		}
	}
}

// The mirror's trigger that sets a carried role post's owner, for a base write that names the
// session an attempt reached, writes no node and no projected column: it sets the comment's
// direct_session_id and records the move in comment_owner_moves. Until the comment pass runs the
// post's node keeps the parties it was stated with, its author and the role. The pass restates
// each moved node between the author and the owner's session, stating the parties at the time of
// the move and keeping the node's cause, and deletes the row in that transaction; a move of a
// comment whose node no pass has stated yet is deleted too, and its node is stated with the new
// owner's parties.
//
// The test fails on a pass that leaves the rows (they stand), on one that reads no move (the nodes
// keep the role), and on one that moves the node's cause or dates the parties elsewhere.
func TestTheCensusPassRestatesAnOwnerMovedByTheMirror(t *testing.T) {
	ctx := context.Background()
	writes := newAddressingWrites(t)
	database := writes.database
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	role, holder := "role:reviewer", "ses_role_holder"
	head := movedPost{id: uuid.NewString(), author: alice, createdAt: at, carriedRole: &role}
	reply := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(time.Minute), carriedRole: &role, replyTo: &head.id}
	unstated := movedPost{id: uuid.NewString(), author: alice, createdAt: at.Add(2 * time.Minute), carriedRole: &role}
	writeMovedPost(t, database, head)
	writeMovedPost(t, database, reply)

	if pass, err := WriteOwedObjectNodes(ctx, database, 0); err != nil || pass.More {
		t.Fatalf("the first object pass answered %+v and %v, want every node written", pass, err)
	}
	requireCommentScope(t, database, head.id, "the role post with no owner", "", "person:alice", role)
	requireCommentScope(t, database, reply.id, "the reply in the role post's thread", "", "person:alice", role)
	stated, _, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, head.id)
	if err != nil {
		t.Fatalf("read the head's node: %v", err)
	}

	writeMovedPost(t, database, unstated)
	movedAt := at.Add(time.Hour)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner move: %v", err)
	}
	defer tx.Rollback(ctx)
	moved := []string{head.id, reply.id, unstated.id}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`select set_config('dispatch.mirroring', 'on', true)`, nil},
		{`update comments set direct_session_id = $1 where id = any($2::uuid[])`, []any{holder, moved}},
		{`insert into comment_owner_moves (comment_id, moved_at) select id, $2 from unnest($1::uuid[]) as moved (id)`, []any{moved, movedAt}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("move the owner as the mirror's trigger moves it (%s): %v", strings.Fields(statement.sql)[0], err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the owner move: %v", err)
	}
	requireCommentScope(t, database, head.id, "the role post before the pass reads its move", "", "person:alice", role)

	if pass, err := WriteOwedObjectNodes(ctx, database, 0); err != nil || pass.More {
		t.Fatalf("the object pass after the move answered %+v and %v, want every move read", pass, err)
	}
	for _, post := range []movedPost{head, reply, unstated} {
		requireCommentScope(t, database, post.id, "a post whose owner moved", "", "person:alice", "session:"+holder)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from comment_owner_moves`).Scan(&left); err != nil || left != 0 {
		t.Errorf("after the pass comment_owner_moves holds %d rows (%v), want every move read and deleted", left, err)
	}
	restated, _, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, head.id)
	if err != nil {
		t.Fatalf("read the head's node again: %v", err)
	}
	if restated.SourceEvent != stated.SourceEvent || !restated.MadeAt.Equal(stated.MadeAt) {
		t.Errorf("the restated node is caused by %d and made at %s, want the cause %d and the time %s it was stated with",
			restated.SourceEvent, restated.MadeAt, stated.SourceEvent, stated.MadeAt)
	}
	var partiesAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		select at from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_id = $4
	`, graphstore.KindComment, head.id, graphstore.AttributeParties, "person:alice session:"+holder).Scan(&partiesAt); err != nil {
		t.Fatalf("read the head's parties after the move: %v", err)
	}
	if !partiesAt.Equal(movedAt) {
		t.Errorf("the head's new parties are stated at %s, want the move's time %s", partiesAt, movedAt)
	}
}
