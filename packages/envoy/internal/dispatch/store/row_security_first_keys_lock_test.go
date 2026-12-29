package store

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	firstKeysCarol = `{"kind":"user","id":"carol"}`
	firstKeysOne   = "95000000-0000-4000-8000-000000000001"
	firstKeysTwo   = "95000000-0000-4000-8000-000000000002"
)

var firstKeysPassedOnlyToStartedFills = regexp.MustCompile(`(?m)^  if [^\n]* then\n    started := [^\n]*\n    if not [^\n]*\n  end if;\n`)

func passFirstKeysOnAtOnce(t *testing.T, database *Store, table string) {
	t.Helper()
	var installed string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(('public.' || $1 || '_row_security_propagate()')::regprocedure)`, table).Scan(&installed); err != nil {
		t.Fatal(err)
	}
	atOnce := firstKeysPassedOnlyToStartedFills.ReplaceAllString(installed, "")
	if atOnce == installed || strings.Contains(atOnce, "started :=") {
		t.Fatalf("the installed propagation of %s holds no single condition on the fills that have begun", table)
	}
	changeRow(t, database, atOnce)
}

func requireFilled(t *testing.T, database *Store, table string, want int) {
	t.Helper()
	var filled int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where not (`+RowSecurityClasses.unfilledRow(table, "t")+`)) from `+table+` t`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != want {
		t.Fatalf("%d rows of %s have their keys, want %d", filled, table, want)
	}
}

type firstKeysStatement struct {
	sql  string
	args []any
}

// TestTheFirstKeysOfOldRowsDeadlockWithNoOtherWriter: before any fill has begun, a request that gives old rows their first
// keys and a writer that takes the same rows in the opposite order both commit. The control passes first keys on at once,
// which holds the changed row against that writer.
func TestTheFirstKeysOfOldRowsDeadlockWithNoOtherWriter(t *testing.T) {
	t.Parallel()
	question := func(id string) firstKeysStatement {
		return firstKeysStatement{`update asks set question = 'A reworded question?', edited_at = now() where id = $1`, []any{id}}
	}
	for _, pair := range []struct {
		name, table string
		plant       func(*testing.T, *Store)
		rows        int
		change      firstKeysStatement
		changeNext  firstKeysStatement
		otherHolds  firstKeysStatement
		otherWrites firstKeysStatement
	}{
		{
			name: "the deletion of a comment and the relay of its delivery", table: "comments", rows: 1,
			plant: func(t *testing.T, database *Store) {
				plant(t, database, "comments", map[string]any{"id": firstKeysOne, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "an old comment"})
				plant(t, database, "comment_deliveries", map[string]any{"comment_id": firstKeysOne, "target": "session:reader", "attempt": 1, "delivery": "btw", "state": "pending"})
			},
			otherHolds: firstKeysStatement{`select 1 from comment_deliveries where comment_id = $1 and attempt = 1 for update`, []any{firstKeysOne}},
			change: firstKeysStatement{`update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = $2 where id = $1`,
				[]any{firstKeysOne, firstKeysCarol}},
			otherWrites: firstKeysStatement{`update comment_deliveries set claimed_at = now() where comment_id = $1 and attempt = 1 and state = 'pending'`, []any{firstKeysOne}},
			changeNext:  firstKeysStatement{`update comment_deliveries set state = 'failed', error = 'deleted', claimed_at = now() where comment_id = $1 and state = 'pending'`, []any{firstKeysOne}},
		},
		{
			name: "a document that settles two questions and the search worker that indexes them", table: "asks", rows: 2,
			plant: func(t *testing.T, database *Store) {
				for _, id := range []string{firstKeysOne, firstKeysTwo} {
					plant(t, database, "asks", map[string]any{"id": id, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "question": "An old question?", "state": "open"})
				}
			},
			change: question(firstKeysOne),
			otherWrites: firstKeysStatement{upsertSearchItemsQuery, []any{
				[]string{"ask", "ask"}, []string{firstKeysTwo, firstKeysOne}, []string{"SEEDA", "SEEDA"}, []string{"KEYCASE-1", "KEYCASE-1"},
				[]string{firstKeysCarol, firstKeysCarol}, []time.Time{time.Unix(0, 0), time.Unix(0, 0)}, []string{"ask", "ask"},
				[]string{firstKeysTwo, firstKeysOne}, []string{"", ""}, []string{"An old question?", "An old question?"}, []string{"", ""},
			}},
			changeNext: question(firstKeysTwo),
		},
	} {
		for _, atOnce := range []bool{false, true} {
			t.Run(pair.name+map[bool]string{false: "", true: ", first keys passed on at once"}[atOnce], func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openTestStore(t)
				seedContentProjects(t, database)
				if atOnce {
					passFirstKeysOnAtOnce(t, database, pair.table)
				}
				pair.plant(t, database)
				requireFilled(t, database, pair.table, 0)

				other, otherPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if pair.otherHolds.sql != "" {
					if _, err := other.Exec(ctx, pair.otherHolds.sql, pair.otherHolds.args...); err != nil {
						t.Fatal(err)
					}
				}
				request, requestPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := request.Exec(ctx, pair.change.sql, pair.change.args...); err != nil {
					t.Fatal(err)
				}
				end := func(tx pgx.Tx, err error) error {
					if err != nil {
						_ = tx.Rollback(context.Background())
						return err
					}
					return tx.Commit(ctx)
				}
				written := startRowSecurityStatement(t, ctx, other, pair.otherWrites.sql, pair.otherWrites.args...)
				otherErr, free := awaitBlockedBy(t, database, requestPID, otherPID, written)
				if free {
					otherErr = end(other, otherErr)
				}
				_, requestErr := request.Exec(ctx, pair.changeNext.sql, pair.changeNext.args...)
				requestErr = end(request, requestErr)
				if !free {
					otherErr = end(other, testwait.Receive(t, "the other writer after the request ends", written))
				}
				if atOnce {
					if !ReadSQLState(requestErr).Is(pgerrcode.DeadlockDetected) && !ReadSQLState(otherErr).Is(pgerrcode.DeadlockDetected) {
						t.Fatalf("control: the request ended with %v and the other writer with %v, want SQLSTATE %s for one of them", requestErr, otherErr, pgerrcode.DeadlockDetected)
					}
					return
				}
				if requestErr != nil || otherErr != nil {
					t.Fatalf("the request ended with %v and the other writer with %v, want both to commit", requestErr, otherErr)
				}
				requireFilled(t, database, pair.table, pair.rows)
			})
		}
	}
}

// TestAnEditOfAnOldMessageUnderManyRepliesGoesThrough: the first message of a conversation is an old row, and each of its
// replies answers the one before and has its keys. Its author is a party of all of them, which the fill of messages tells
// each reply. The control passes the author on from reply to reply inside the edit, and exceeds PostgreSQL's stack.
func TestAnEditOfAnOldMessageUnderManyRepliesGoesThrough(t *testing.T) {
	t.Parallel()
	const length = 800
	for _, atOnce := range []bool{false, true} {
		t.Run(map[bool]string{false: "before the fill", true: "first keys passed on at once"}[atOnce], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			if atOnce {
				passFirstKeysOnAtOnce(t, database, "messages")
			}
			plant(t, database, "messages", map[string]any{"id": firstKeysOne, "author": map[string]any{"kind": "user", "id": "dave"}, "body": "message 1",
				"target": "role:reader", "created_at": "2026-01-01T00:01:00Z"})
			changeRow(t, database, `insert into messages (id, author, body, target, created_at, in_reply_to)
				select md5('reply-' || n)::uuid, $1::jsonb, 'message ' || n, 'role:reader', '2026-01-01'::timestamptz + n * interval '1 minute',
					case when n = 2 then $2::uuid else md5('reply-' || n - 1)::uuid end
				from generate_series(2, $3::int) n order by n`, firstKeysCarol, firstKeysOne, length)
			requireFilled(t, database, "messages", length-1)

			_, err := database.Pool.Exec(t.Context(), `update messages set body = 'edited', edited_at = now() where id = $1`, firstKeysOne)
			if atOnce {
				if !ReadSQLState(err).Is(pgerrcode.StatementTooComplex) {
					t.Fatalf("control: the edit ended with %v, want SQLSTATE %s", err, pgerrcode.StatementTooComplex)
				}
				return
			}
			if err != nil {
				t.Fatalf("edit the first message of %d: %v", length, err)
			}
			requireFilled(t, database, "messages", length)
		})
	}
}
