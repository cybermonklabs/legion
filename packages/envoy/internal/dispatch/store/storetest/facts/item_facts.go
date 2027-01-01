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

type itemExecer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type itemDatabase interface {
	Begin(context.Context) (pgx.Tx, error)
}

func byHand(t testing.TB, database itemExecer, statement string, args ...any) {
	t.Helper()
	if _, err := database.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("change a row by hand with its facts: %v", err)
	}
}

// LoadHandWrittenRows loads HandWrittenRows into a database that storetest.Open did not give. A test
// of what the server, a migration or the guard does must not load it.
func LoadHandWrittenRows(t testing.TB, database itemExecer) {
	t.Helper()
	byHand(t, database, HandWrittenRows)
}

// DropHandWrittenRows takes HandWrittenRows out of a database that storetest.Open gave, for a test of
// what another build writes there.
func DropHandWrittenRows(t testing.TB, database itemExecer) {
	t.Helper()
	byHand(t, database, `drop schema by_hand cascade`)
}

// Settle puts a question in state with this answer and this resolution, each a JSON text or a value
// that encodes as one, or nil for none.
func Settle(t testing.TB, database itemExecer, askID, state string, answer, resolution any) {
	t.Helper()
	byHand(t, database, `select by_hand.settle($1, $2, $3, $4)`, askID, state, answer, resolution)
}

// SetAuthor makes author, a JSON text or a value that encodes as one, the author of a comment (kind
// "comment") or of a question (kind "ask"), as if the server had stored it so.
func SetAuthor(t testing.TB, database itemExecer, kind, id string, author any) {
	t.Helper()
	byHand(t, database, `select by_hand.set_author($1, $2, $3)`, kind, id, author)
}

// FollowAsk makes a session follow a question.
func FollowAsk(t testing.TB, database itemExecer, askID, sessionID string) {
	t.Helper()
	byHand(t, database, `select by_hand.follow($1, $2)`, askID, sessionID)
}

// UnfollowAsk ends what FollowAsk began.
func UnfollowAsk(t testing.TB, database itemExecer, askID, sessionID string) {
	t.Helper()
	byHand(t, database, `select by_hand.unfollow($1, $2)`, askID, sessionID)
}

// ExecItems runs a statement that changes comments or questions by hand, and makes the graph say of
// each what its row says then.
func ExecItems(t testing.TB, database itemDatabase, statement string, args ...any) pgconn.CommandTag {
	t.Helper()
	changed, err := TryExecItems(t.Context(), database, statement, args...)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

// TryExecItems is ExecItems for a goroutine that may not end the test.
func TryExecItems(ctx context.Context, database itemDatabase, statement string, args ...any) (changed pgconn.CommandTag, err error) {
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
// graph. From then on its database gives no row its facts and refuses none.
func LetRowsDiffer(t testing.TB, database itemExecer) {
	t.Helper()
	byHand(t, database, `
		drop trigger if exists hand_written_facts on public.asks;
		drop trigger if exists hand_written_facts on public.comments;
		drop trigger if exists hand_written_facts on public.ask_followers;
		drop trigger if exists item_guard_insert on public.asks;
		drop trigger if exists item_guard_update on public.asks;
		drop trigger if exists item_guard_insert on public.comments;
		drop trigger if exists item_guard_update on public.comments;
		drop trigger if exists item_guard_update on public.artifacts;
		drop trigger if exists item_guard_delete on public.artifacts;
		drop trigger if exists item_guard_update on public.graph_nodes;
		drop trigger if exists item_guard_delete on public.graph_nodes;
		drop trigger if exists item_guard_insert on public.graph_tuples;
		drop trigger if exists item_guard_update on public.graph_tuples;
		drop trigger if exists item_guard_delete on public.graph_tuples`)
}
