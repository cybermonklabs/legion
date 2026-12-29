package refs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

const (
	plainCommentID    = "5eed0000-0000-4000-8000-000000000001"
	secondCommentID   = "5eed0000-0000-4000-8000-000000000002"
	thirdCommentID    = "5eed0000-0000-4000-8000-000000000003"
	commentDocumentID = "5eed0000-0000-4000-8000-0000000000d0"
	sessionDocumentID = "5eed0000-0000-4000-8000-0000000000d1"
	commentIssue      = "ROWS-1"
)

func openCommentOwners(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ROWS', 'Comment rows', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('` + commentIssue + `', 'ROWS', 1, 'The rows', '{"kind":"user","id":"alice"}', 'n')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by)
		 values ('` + commentDocumentID + `', 'ROWS', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifacts (id, session_id, slug, name, kind, created_by)
		 values ('` + sessionDocumentID + `', 'session-1', 'shot-png', 'shot.png', 'image', '{"kind":"session","id":"session-1"}')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("write the comments' owners: %v", err)
		}
	}
	return database
}

func commentOnIssue(id string) PlainComment {
	return PlainComment{ID: id, IssueKey: new(commentIssue), Author: model.Actor{Kind: "user", ID: "alice"}, Body: "One remark.", CreatedAt: time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)}
}

func insertPlainComment(t *testing.T, database *store.Store, comment PlainComment) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error { return InsertComment(t.Context(), tx, comment) }); err != nil {
		t.Fatalf("write %+v: %v", comment, err)
	}
}

func storedCommentFacts(t *testing.T, q store.Queryer) (counts [3]int) {
	t.Helper()
	if err := q.QueryRow(t.Context(), `select (select count(*) from comments), (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).
		Scan(&counts[0], &counts[1], &counts[2]); err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestACommentIsWrittenBesideItsNodeAndTuples(t *testing.T) {
	t.Parallel()
	database := openCommentOwners(t)
	onDocument, onSessions := commentOnIssue(secondCommentID), commentOnIssue(thirdCommentID)
	onDocument.IssueKey, onDocument.ArtifactID = nil, new(commentDocumentID)
	onSessions.IssueKey, onSessions.ArtifactID = nil, new(sessionDocumentID)
	for name, c := range map[string]struct {
		comment PlainComment
		project *string
		parties []string
		tuples  []string
	}{
		"an issue's comment": {commentOnIssue(plainCommentID), new("ROWS"), nil,
			[]string{"authored_by person/alice", "project value/ROWS", "state value/live", "visibility value/project"}},
		"a project document's comment": {onDocument, new("ROWS"), nil,
			[]string{"authored_by person/alice", "owned_by artifact/ROWS/notes", "project value/ROWS", "state value/live", "visibility value/project"}},
		"a session document's comment": {onSessions, nil, []string{"session:session-1"},
			[]string{"authored_by person/alice", "owned_by artifact/agent/session-1/shot-png", "parties value/session:session-1", "state value/live", "visibility value/project"}},
	} {
		insertPlainComment(t, database, c.comment)
		var row, node bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select from comments where id = $1 and issue_key is not distinct from $2 and artifact_id is not distinct from $3::uuid
			         and author = '{"kind":"user","id":"alice"}' and body = $4 and created_at = $5 and node_kind = 'comment' and node_address = id::text),
			       exists (select from graph_nodes where kind = 'comment' and id = $1::text and project_key is not distinct from $6
			         and parties is not distinct from $7::text[])
		`, c.comment.ID, c.comment.IssueKey, c.comment.ArtifactID, c.comment.Body, c.comment.CreatedAt, c.project, c.parties).Scan(&row, &node); err != nil {
			t.Fatal(err)
		}
		if !row || !node {
			t.Errorf("after the write of %s its row is stored: %t, its node in its owner's scope: %t", name, row, node)
		}
		rows, err := database.Pool.Query(t.Context(), `
			select kind || ' ' || to_kind || '/' || to_id from graph_tuples where from_kind = 'comment' and from_id = $1 and asserted order by 1`, c.comment.ID)
		if err != nil {
			t.Fatal(err)
		}
		tuples, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if slices.Sort(tuples); !slices.Equal(tuples, c.tuples) {
			t.Errorf("%s has the tuples %q, want %q", name, tuples, c.tuples)
		}
	}
}

func TestACommentUnderAnIdOfAnotherIsRefusedByTheRowsKeyAndLeavesNothing(t *testing.T) {
	t.Parallel()
	database := openCommentOwners(t)
	insertPlainComment(t, database, commentOnIssue(plainCommentID))
	before := storedCommentFacts(t, database.Pool)
	tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	err = pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error { return InsertComment(t.Context(), tx, commentOnIssue(plainCommentID)) })
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "23505" || refused.TableName != "comments" || refused.ConstraintName != "comments_pkey" {
		t.Fatalf("a comment under the id of another: %v, want a refusal by comments_pkey", err)
	}
	if after := storedCommentFacts(t, tx); after != before {
		t.Errorf("the refused write left %v comments, nodes and tuples, want %v", after, before)
	}
	if err := InsertComment(t.Context(), tx, commentOnIssue(secondCommentID)); err != nil {
		t.Fatalf("a second comment in the transaction of the refused one: %v", err)
	}
	var same bool
	if err := tx.QueryRow(t.Context(), `
		select to_jsonb(held) - '{id,node_address}'::text[] = to_jsonb(added) - '{id,node_address}'::text[]
		from comments held, comments added where held.id = $1 and added.id = $2
	`, plainCommentID, secondCommentID).Scan(&same); err != nil {
		t.Fatal(err)
	}
	if !same {
		t.Error("two comments written with one owner, author, body and time differ in more than their ids")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := storedCommentFacts(t, database.Pool); after != before {
		t.Errorf("the caller's rollback left %v comments, nodes and tuples, want %v", after, before)
	}
}

func TestACommentThatCannotBeProjectedIsRefused(t *testing.T) {
	t.Parallel()
	database := openCommentOwners(t)
	before := storedCommentFacts(t, database.Pool)
	noOwner, twoOwners, noAuthor, noIssue := commentOnIssue(plainCommentID), commentOnIssue(plainCommentID), commentOnIssue(plainCommentID), commentOnIssue(plainCommentID)
	twoOwners.ArtifactID = new(commentDocumentID)
	noOwner.IssueKey, noAuthor.Author, noIssue.IssueKey = nil, model.Actor{Kind: "user"}, new("ROWS-404")
	for name, comment := range map[string]PlainComment{"no owner": noOwner, "two owners": twoOwners, "no author": noAuthor, "an issue the store does not hold": noIssue} {
		err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error { return InsertComment(t.Context(), tx, comment) })
		if err == nil {
			t.Errorf("a comment with %s was written", name)
		}
	}
	if after := storedCommentFacts(t, database.Pool); after != before {
		t.Errorf("the refused comments left %v comments, nodes and tuples, want %v", after, before)
	}
}

func TestACommentsInsertTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	database := openCommentOwners(t)
	comment := commentOnIssue(plainCommentID)
	holds := []*lockstep.Hold{lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "the issue's owner lock", Step: lockstep.StepOwner, Taken: true, Statement: lockstep.OwnerLockStatement,
		Unlocked: []string{"graph_nodes", "graph_tuples", "comments"},
	}, store.IssueOwner(commentIssue))}
	node, _ := graphstore.CommentFacts(nil, comment.ID, comment.Author, comment.CreatedAt, graphstore.NoEvent, "", "", "ROWS", nil)
	people, _, _ := graphstore.AuthorFacts(graphstore.KindComment, comment.ID, comment.Author, comment.CreatedAt, graphstore.NoEvent)
	for _, held := range append([]graphstore.Node{node}, people...) {
		hold := &lockstep.Hold{Name: "the node row of " + held.Kind + "/" + held.ID, Step: lockstep.StepNode, Taken: true,
			Kind: held.Kind, ID: held.ID, Unlocked: []string{"comments"}}
		lockstep.Begin(t, database, hold)
		if err := graphstore.Write(t.Context(), hold.Tx, []graphstore.Node{held}, nil); err != nil {
			t.Fatalf("hold %s: %v", hold.Name, err)
		}
		holds = append(holds, hold)
	}
	single := storetest.SingleConnection(t, database)
	var pid int64
	if err := single.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(context.Background(), single.Pool, func(tx pgx.Tx) error { return InsertComment(context.Background(), tx, comment) })
	}()
	if queued := lockstep.Follow(t, database, "the comment's write", uint32(pid), done, holds); !slices.Equal(queued, holds) {
		t.Fatalf("the write queued behind %s, want %s", lockstep.HoldNames(queued), lockstep.HoldNames(holds))
	}
	var stored bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from comments where id = $1)`, comment.ID).Scan(&stored); err != nil || !stored {
		t.Fatalf("after the holds were released the comment is stored: %t, %v", stored, err)
	}
}
