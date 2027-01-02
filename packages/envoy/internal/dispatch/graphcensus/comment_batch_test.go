package graphcensus

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStaleCommentBatchDoesNotRestoreARemovedComment(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
	const id = "11111111-1111-4111-8111-111111111111"
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, created_at)
		values ($1, 'IDEN-1', '{}', 'A remark.', $2)
	`, id, at); err != nil {
		t.Fatal(err)
	}
	ids, causes, _, err := readCommentRows(ctx, database, zeroUUID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("read the unmarked comment: %d row(s), %v; want 1", len(ids), err)
	}
	first, err := writeCommentBatch(ctx, database, ids, causes, store.MovedPostsLockBound)
	if err != nil {
		t.Fatalf("write the first run's batch: %v", err)
	}
	if first != 1 {
		t.Fatalf("the first run's batch counts %d row(s) written, want 1: the comment stood unmarked", first)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwners(ctx, tx, store.IssueOwner("IDEN-1")); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from comments where id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			with tuples as (delete from graph_tuples where (from_kind = 'comment' and from_id = $1) or (to_kind = 'comment' and to_id = $1))
			delete from graph_nodes where kind = 'comment' and id = $1
		`, id)
		return err
	}); err != nil {
		t.Fatalf("take the first run's comment away: %v", err)
	}
	written, err := writeCommentBatch(ctx, database, ids, causes, store.MovedPostsLockBound)
	if err != nil {
		t.Fatalf("write the second run's cached batch: %v", err)
	}
	if written != 0 {
		t.Errorf("the stale batch counts %d row(s) written, want 0: the comment it read went before it wrote", written)
	}
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, id); err != nil || held {
		t.Errorf("the stale batch restored node %+v (held %t, %v) without its comment row; want no node", node, held, err)
	}
}

func TestTheCommentBatchLeavesTheCallersBatch(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
	const removed, standing = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	for _, id := range []string{removed, standing} {
		if _, err := database.Pool.Exec(ctx, `
			insert into comments (id, issue_key, author, body, created_at)
			values ($1, 'IDEN-1', '{}', 'A remark.', $2)
		`, id, at); err != nil {
			t.Fatal(err)
		}
	}
	ids, causes, _, err := readCommentRows(ctx, database, zeroUUID)
	if err != nil || len(ids) != 2 || ids[0] != removed || ids[1] != standing {
		t.Fatalf("read the two unmarked comments: %v, %v; want %s then %s", ids, err, removed, standing)
	}
	if _, err := database.Pool.Exec(ctx, `delete from comments where id = $1`, removed); err != nil {
		t.Fatal(err)
	}
	written, err := writeCommentBatch(ctx, database, ids, causes, store.MovedPostsLockBound)
	if err != nil || written != 1 {
		t.Fatalf("the batch counts %d row(s) written (%v), want the standing comment alone", written, err)
	}
	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, standing); err != nil || !held {
		t.Errorf("the standing comment holds no node (held %t, %v)", held, err)
	}
	if ids[0] != removed || ids[1] != standing {
		t.Errorf("after the write the caller's batch lists %s then %s, want %s then %s, as it read them",
			ids[0], ids[1], removed, standing)
	}
}

func TestTheCommentPassSkipsACommentBetweenARefusedPartyAndWritesTheRest(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
	const refused, standing = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	var file string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		values ('ses bad', 'notes-md', 'Notes', 'file', '{"kind":"session","id":"ses bad"}', $1)
		returning id::text
	`, at).Scan(&file); err != nil {
		t.Fatalf("write the conversation file whose session holds white space: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, artifact_id, author, body) values
			($1, null, $3, '{"kind":"session","id":"ses bad"}', 'On the file.'),
			($2, 'IDEN-1', null, '{"kind":"user","id":"alice"}', 'On the issue.')
	`, refused, standing, file); err != nil {
		t.Fatalf("write the comments on the file and on the issue: %v", err)
	}
	incomplete, err := ProjectIncomplete(ctx, database.Pool, nil)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	for _, want := range []string{"comment " + refused + ": missing" + refusedCure, "comment " + standing + ": missing" + tickCure} {
		if !slices.Contains(incomplete, want) {
			t.Errorf("before the pass ProjectIncomplete answers %q, which lacks %q", incomplete, want)
		}
	}
	for run, want := range []int64{1, 0} {
		if rows, more, err := WriteOwedCommentNodes(ctx, database, 1); err != nil || rows != want || more {
			t.Fatalf("pass %d answered %d row(s), more %t (%v), want %d and none that it can write left", run+1, rows, more, err, want)
		}
	}
	for id, want := range map[string]bool{refused: false, standing: true} {
		if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, id); err != nil || held != want {
			t.Errorf("comment %s holds a node %t (%v), want %t", id, held, err, want)
		}
	}
}

func TestTheCommentPassGoesOnPastACommentItCannotWrite(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	seedIdentityIssue(t, database, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "alice"})
	const unwritable = "11111111-1111-4111-8111-111111111111"
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body) values
			($1, 'IDEN-1', '{"kind":"user","id":7}', 'An author no build can read.'),
			('22222222-2222-4222-8222-222222222222', 'IDEN-1', '{"kind":"user","id":"alice"}', 'One.'),
			('33333333-3333-4333-8333-333333333333', 'IDEN-1', '{"kind":"user","id":"alice"}', 'Two.')
	`, unwritable); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	for run, want := range []int64{2, 0} {
		rows, more, err := WriteOwedCommentNodes(ctx, database, 1)
		if rows != want || more || err == nil || !strings.Contains(err.Error(), unwritable) {
			t.Fatalf("pass %d answered %d row(s), more %t (%v), want %d, no more, and an error that names %s", run+1, rows, more, err, want, unwritable)
		}
	}
}

func TestTheCommentPassLeavesABatchWhoseIssueIsHeldToTheNext(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := testwait.Context(t)
	seedIdentityIssue(t, database, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "alice"})
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('IDEN-2', 'IDEN', 2, 'Two', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("write the issue no one holds: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body)
		select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, case when n <= $1::int then 'IDEN-1' else 'IDEN-2' end,
		       '{"kind":"user","id":"alice"}', 'Remark ' || n
		from generate_series(1, $1::int + 1) n
	`, commentBatch); err != nil {
		t.Fatalf("write a batch of comments on the held issue and one on the other: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner("IDEN-1")); err != nil {
		t.Fatalf("hold the issue: %v", err)
	}
	if rows, more, err := WriteOwedCommentNodes(ctx, database, 2); err != nil || rows != 1 || !more {
		t.Fatalf("with the issue held the pass answered %d row(s), more %t (%v), want the other issue's comment and more", rows, more, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of the issue: %v", err)
	}
	if rows, more, err := WriteOwedCommentNodes(ctx, database, 2); err != nil || rows != commentBatch || more {
		t.Fatalf("with the issue free the pass answered %d row(s), more %t (%v), want %d and no more", rows, more, err, commentBatch)
	}
}

func TestTheCommentPassEndsAtOnceWhenTheStoreFailsEveryWrite(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	ctx := context.Background()
	seedIdentityIssue(t, database, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), model.Actor{Kind: "user", ID: "alice"})
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body) values
			('11111111-1111-4111-8111-111111111111', 'IDEN-1', '{"kind":"user","id":"alice"}', 'One.'),
			('22222222-2222-4222-8222-222222222222', 'IDEN-1', '{"kind":"user","id":"alice"}', 'Two.')
	`); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	ids, causes, _, err := readCommentRows(ctx, database, zeroUUID)
	if err != nil || len(ids) != 2 {
		t.Fatalf("read the unmarked comments: %d row(s), %v; want 2", len(ids), err)
	}
	readOnly := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	})
	closed := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	closed.Pool.Close()
	for name, failing := range map[string]*store.Store{"read-only": readOnly, "closed": closed} {
		written, held, unwritable, err := writeComments(ctx, failing, ids, causes, time.Minute)
		if written != 0 || held || unwritable != nil || err == nil {
			t.Errorf("a %s store answered %d row(s), held %t, unwritable %v, error %v; want its error alone, and no comment blamed",
				name, written, held, unwritable, err)
		}
	}
}
