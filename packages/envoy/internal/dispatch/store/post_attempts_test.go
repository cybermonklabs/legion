package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	postAttemptLookupPost        = "d9a1901e-3411-4410-a87e-000000000001"
	postAttemptLookupOtherPost   = "d9a1901e-3411-4410-a87e-000000000002"
	postAttemptLookupMissingPost = "d9a1901e-3411-4410-a87e-000000000003"
)

func postAttemptLookupRows(t *testing.T, ctx context.Context) pgx.Tx {
	t.Helper()
	database := store.OpenLatestMigratedTestStore(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the attempt lookup fixture: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	postAttemptUnarmed(t, tx, func() {
		for _, statement := range []string{
			`select set_config('dispatch.mirroring', 'on', true)`,
			`insert into public.projects (key, name, default_assignee)
			values ('ATTEMPT', 'Attempt lookups', 'alice')`,
			`insert into public.issues (key, project_key, number, title, created_by, rank)
			values ('ATTEMPT-1', 'ATTEMPT', 1, 'Attempt lookups', '{"kind":"user","id":"alice"}', 'U0001')`,
			`insert into public.comments (id, issue_key, author, body) values
			('` + postAttemptLookupPost + `', 'ATTEMPT-1', '{"kind":"user","id":"alice"}', 'Two target-local series.'),
			('` + postAttemptLookupOtherPost + `', 'ATTEMPT-1', '{"kind":"user","id":"alice"}', 'An independent post.')`,
			`insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id) values
			('` + postAttemptLookupPost + `', 'session:b', 'steer', 'b'),
			('` + postAttemptLookupPost + `', 'role:replacement', 'steer', 'b')`,
			`insert into public.comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, state) values
			('` + postAttemptLookupPost + `', 'role:reviewer', 1, 1, 'steer', 'former-holder', 'sent'),
			('` + postAttemptLookupPost + `', 'session:b', 1, 2, 'steer', 'b', 'sent'),
			('` + postAttemptLookupPost + `', 'role:reviewer', 2, 3, 'steer', 'b', 'sent'),
			('` + postAttemptLookupPost + `', 'session:b', 2, null, 'steer', 'b', 'pending'),
			('` + postAttemptLookupOtherPost + `', 'role:reviewer', 1, 7, 'steer', 'b', 'sent')`,
			`insert into public.messages (id, issue_key, author, body, target)
			values ('` + postAttemptLookupPost + `', 'ATTEMPT-1', '{"kind":"user","id":"alice"}', 'A legacy-only address.', 'role:replacement')`,
			`insert into public.message_deliveries (message_id, attempt, delivery, session_id, state)
			values ('` + postAttemptLookupPost + `', 4, 'steer', 'b', 'sent')`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("seed attempt lookup rows with %q: %v", statement, err)
			}
		}
	})
	return tx
}

func TestPostAttemptLookupsUseExactCommentAddresses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := postAttemptLookupRows(t, ctx)
	if _, err := tx.Exec(ctx, `set local search_path = ''`); err != nil {
		t.Fatalf("clear the lookup transaction's search path: %v", err)
	}

	for _, row := range []struct {
		name   string
		post   string
		target string
		local  int
		legacy int
	}{
		{"A1 to k1", postAttemptLookupPost, "role:reviewer", 1, 1},
		{"B1 to k2", postAttemptLookupPost, "session:b", 1, 2},
		{"A2 to k3", postAttemptLookupPost, "role:reviewer", 2, 3},
		{"another post", postAttemptLookupOtherPost, "role:reviewer", 1, 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			legacy, err := store.LegacyAttempt(ctx, tx, row.post, row.target, row.local)
			if err != nil || legacy != row.legacy {
				t.Fatalf("LegacyAttempt(%s, %q, %d) = %d, %v; want %d, nil",
					row.post, row.target, row.local, legacy, err, row.legacy)
			}
			target, local, err := store.CommentAttempt(ctx, tx, row.post, row.legacy)
			if err != nil || target != row.target || local != row.local {
				t.Fatalf("CommentAttempt(%s, %d) = %q, %d, %v; want %q, %d, nil",
					row.post, row.legacy, target, local, err, row.target, row.local)
			}
		})
	}
}

func TestLegacyAttemptReturnsNoRowsForUnassignedOrMissingAddresses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := postAttemptLookupRows(t, ctx)
	for _, row := range []struct {
		name   string
		post   string
		target string
		local  int
	}{
		{"unassigned alias", postAttemptLookupPost, "session:b", 2},
		{"missing target", postAttemptLookupPost, "session:absent", 1},
		{"missing local attempt", postAttemptLookupPost, "role:reviewer", 3},
		{"missing post", postAttemptLookupMissingPost, "role:reviewer", 1},
		{"missing address on another post", postAttemptLookupOtherPost, "session:b", 1},
		{"resolved session is not a target", postAttemptLookupPost, "session:former-holder", 1},
		{"current mention has no attempt", postAttemptLookupPost, "role:replacement", 1},
		{"message-only address", postAttemptLookupPost, "role:replacement", 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			legacy, err := store.LegacyAttempt(ctx, tx, row.post, row.target, row.local)
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("LegacyAttempt(%s, %q, %d) = %d, %v; want pgx.ErrNoRows",
					row.post, row.target, row.local, legacy, err)
			}
		})
	}
}

func TestCommentAttemptReturnsNoRowsForMissingAliases(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := postAttemptLookupRows(t, ctx)
	for _, row := range []struct {
		name   string
		post   string
		legacy int
	}{
		{"message-only alias", postAttemptLookupPost, 4},
		{"another post's alias", postAttemptLookupPost, 7},
		{"missing alias on another post", postAttemptLookupOtherPost, 1},
		{"missing post", postAttemptLookupMissingPost, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			target, local, err := store.CommentAttempt(ctx, tx, row.post, row.legacy)
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("CommentAttempt(%s, %d) = %q, %d, %v; want pgx.ErrNoRows",
					row.post, row.legacy, target, local, err)
			}
		})
	}
}

func TestPostAttemptLookupsPropagateDatabaseErrors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	tx := postAttemptLookupRows(t, ctx)
	for _, row := range []struct {
		name   string
		lookup func(pgx.Tx) error
	}{
		{"LegacyAttempt", func(tx pgx.Tx) error {
			_, err := store.LegacyAttempt(ctx, tx, "not-a-uuid", "role:reviewer", 1)
			return err
		}},
		{"CommentAttempt", func(tx pgx.Tx) error {
			_, _, err := store.CommentAttempt(ctx, tx, "not-a-uuid", 1)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the lookup error savepoint: %v", err)
			}
			defer savepoint.Rollback(ctx)
			err = row.lookup(savepoint)
			var databaseError *pgconn.PgError
			if !errors.As(err, &databaseError) || databaseError.Code != pgerrcode.InvalidTextRepresentation {
				t.Fatalf("%s with an invalid post = %v; want PostgreSQL error %s",
					row.name, err, pgerrcode.InvalidTextRepresentation)
			}
		})
	}
}
