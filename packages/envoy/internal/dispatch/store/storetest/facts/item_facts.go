package facts

import (
	"context"
	_ "embed"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// HandWrittenRows gives each comment, question and follower that a statement inserts by hand its
// node and its facts, and holds what the helpers of this package call. The databases that
// storetest.Open gives have it.
//
//go:embed hand_written_rows.sql
var HandWrittenRows string

func byHand(t testing.TB, database Execer, statement string, args ...any) {
	t.Helper()
	if _, err := database.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("change a row by hand with its facts: %v", err)
	}
}

// LoadHandWrittenRows loads HandWrittenRows into a database that storetest.Open did not give. A test
// of what the server, a migration or the guard does must not load it.
func LoadHandWrittenRows(t testing.TB, database Execer) {
	t.Helper()
	byHand(t, database, HandWrittenRows)
}

// DropHandWrittenRows takes HandWrittenRows out of a database that storetest.Open gave, for a test of
// what another build writes there.
func DropHandWrittenRows(t testing.TB, database Execer) {
	t.Helper()
	byHand(t, database, `drop schema by_hand cascade`)
}

// LendHandWrittenRows loads HandWrittenRows for the rows that a seed writes, and takeBack drops them
// again. A database that has them already keeps them. PostgreSQL drops no trigger of a table that
// still owes a deferred check, so takeBack makes the transaction that it runs in check at once. A
// transaction that failed takes them back by itself.
func LendHandWrittenRows(ctx context.Context, database Execer) (takeBack func(context.Context) error, err error) {
	held, err := database.Exec(ctx, `select from pg_namespace where nspname = 'by_hand'`)
	if err != nil {
		return nil, fmt.Errorf("look for the facts of hand-written rows: %w", err)
	}
	if held.RowsAffected() > 0 {
		return func(context.Context) error { return nil }, nil
	}
	if _, err := database.Exec(ctx, HandWrittenRows); err != nil {
		return nil, fmt.Errorf("load the facts of hand-written rows: %w", err)
	}
	return func(ctx context.Context) error {
		if _, err := database.Exec(ctx, `set constraints all immediate; drop schema by_hand cascade`); err != nil {
			return fmt.Errorf("drop the facts of hand-written rows: %w", err)
		}
		return nil
	}, nil
}

// Settle puts a question in state with this answer and this resolution, each a JSON text or a value
// that encodes as one, or nil for none.
func Settle(t testing.TB, database Execer, askID, state string, answer, resolution any) {
	t.Helper()
	byHand(t, database, `select by_hand.settle($1, $2, $3, $4)`, askID, state, answer, resolution)
}

// SetAuthor makes author, a JSON text or a value that encodes as one, the author of a comment (kind
// "comment") or of a question (kind "ask"), as if the server had stored it so.
func SetAuthor(t testing.TB, database Execer, kind, id string, author any) {
	t.Helper()
	byHand(t, database, `select by_hand.set_author($1, $2, $3)`, kind, id, author)
}

// FollowAsk makes a session follow a question.
func FollowAsk(t testing.TB, database Execer, askID, sessionID string) {
	t.Helper()
	byHand(t, database, `select by_hand.follow($1, $2)`, askID, sessionID)
}

// UnfollowAsk ends what FollowAsk began.
func UnfollowAsk(t testing.TB, database Execer, askID, sessionID string) {
	t.Helper()
	byHand(t, database, `select by_hand.unfollow($1, $2)`, askID, sessionID)
}

// ExecItems runs a statement that changes comments or questions by hand, and makes the graph say of
// each what its row says then.
func ExecItems(t testing.TB, database Database, statement string, args ...any) pgconn.CommandTag {
	t.Helper()
	changed, err := TryExecItems(t.Context(), database, statement, args...)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

// TryExecItems is ExecItems for a goroutine that may not end the test.
func TryExecItems(ctx context.Context, database Database, statement string, args ...any) (changed pgconn.CommandTag, err error) {
	if err = pgx.BeginFunc(ctx, database, func(tx pgx.Tx) (err error) {
		if changed, err = tx.Exec(ctx, statement, args...); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `select by_hand.follow_rows()`)
		return err
	}); err != nil {
		return changed, fmt.Errorf("change rows by hand with their facts: %w", err)
	}
	return changed, nil
}

// LetRowsDiffer lets a test hold a comment or a question that has no node, or that differs from the
// graph. From then on its database gives no row its facts and refuses none. Each trigger goes in a
// transaction of its own: the background work of a test's server can hold one of these tables while it
// waits for another.
func LetRowsDiffer(t testing.TB, database Execer) {
	t.Helper()
	for _, table := range []string{"asks", "comments", "ask_followers", "artifacts", "graph_nodes", "graph_tuples"} {
		for _, trigger := range []string{"hand_written_facts", "item_guard_insert", "item_guard_update", "item_guard_delete"} {
			byHand(t, database, "drop trigger if exists "+trigger+" on public."+table)
		}
	}
}

// EmptyAnswers takes the answer and the resolution out of the row of every question and leaves them in
// the graph, so a test can show that a read takes them from there. It also drops the checks that hold a
// row's state to them.
func EmptyAnswers(t testing.TB, database Execer) {
	t.Helper()
	byHand(t, database, `
		alter table public.asks drop constraint if exists asks_answer_state_check, drop constraint if exists asks_resolution_state_check;
		alter table public.asks disable trigger user;
		update public.asks set answer = null, resolution = null;
		alter table public.asks enable trigger user`)
}
