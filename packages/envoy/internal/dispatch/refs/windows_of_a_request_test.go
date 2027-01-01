package refs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const takeTheServersTables = `revoke all on embedding_queue, search_upkeep_counts, search_upkeep_enqueues, search_upkeep_issues,
	search_upkeep_mark_texts, search_upkeep_marks, search_upkeep_state, search_upkeep_window_ages, search_upkeep_window_slots,
	server_process_search_upkeep from dispatch_app`

func TestARequestWritesAnItemsWindowsWithNoRightOnTheSearchUpkeepsTables(t *testing.T) {
	t.Parallel()
	const body = "A comment with a window."
	for _, schema := range windowSchemas {
		for _, row := range []struct{ name, takes, refused string }{
			{name: "as released"},
			{"control: without the right to take the slot", `search_upkeep_touch_slots(integer[])`, "search_upkeep_touch_slots"},
			{"control: without the right to name the slot", `search_upkeep_slot(text, text)`, "search_upkeep_slot"},
			{"control: without the right to queue", `embedding_windows_enqueue(text, text, jsonb)`, "embedding_windows_enqueue"},
			{"control: without the right to take from the queue", `embedding_windows_dequeue(text, text, text[])`, "embedding_windows_dequeue"},
		} {
			t.Run(schema.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				database := openWindowDatabase(t, schema.dropped)
				var comment string
				inTransaction(t, database, "write the comment", func(tx pgx.Tx) error {
					createReferenceProject(t, tx, "WIND")
					createReferenceIssue(t, tx, "WIND-1", "WIND")
					if err := tx.QueryRow(t.Context(), `insert into comments (issue_key, author, body)
						values ('WIND-1', '{"kind":"user","id":"alice"}', $1) returning id::text`, body).Scan(&comment); err != nil {
						return err
					}
					_, err := IndexItem(t.Context(), tx, ItemComment, comment, body, text.Origins{}, time.Now(), nil, nil)
					return err
				})
				inTransaction(t, database, "take the server's tables from the request role", func(tx pgx.Tx) error {
					execFixture(t, tx, "take the tables", takeTheServersTables)
					if row.takes != "" {
						execFixture(t, tx, "take the function", `revoke execute on function `+row.takes+` from dispatch_app`)
					}
					return nil
				})
				request := storetest.Request(t, database).Pool
				writer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"WIND"}})
				save := func(write func(ctx context.Context, tx pgx.Tx) error) error {
					return pgx.BeginFunc(writer, request, func(tx pgx.Tx) error { return write(writer, tx) })
				}

				err := save(func(ctx context.Context, tx pgx.Tx) error {
					_, err := WriteItemWindows(ctx, tx, ItemComment, comment)
					return err
				})
				if row.refused != "" {
					if !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !strings.Contains(err.Error(), "permission denied for function "+row.refused) {
						t.Fatalf("the request's write of the windows answers %v, want permission denied for function %s", err, row.refused)
					}
					return
				}
				if err != nil {
					t.Fatalf("the request's write of the windows: %v", err)
				}
				const held = `select 'queued ' || id from embedding_queue where kind = 'comment_block'
					union all select 'stored ' || id from embeddings where kind = 'comment_block' order by 1`
				want := []string{"queued comment/" + comment + "#b1"}
				if !schema.dropped {
					want = append(want, "stored comment/"+comment+"#b1")
				}
				if got := textRows(t, database, held); !slices.Equal(got, want) {
					t.Fatalf("after the request's write the comment's windows are %v, want %v", got, want)
				}
				if err := save(func(ctx context.Context, tx pgx.Tx) error {
					return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { return TombstoneItem(b, ItemComment, comment) })
				}); err != nil {
					t.Fatalf("the request's deletion of the comment: %v", err)
				}
				if got := textRows(t, database, held); len(got) != 0 {
					t.Errorf("after the request's deletion the comment's windows are %v, want none", got)
				}
			})
		}
	}
}
