//go:build testhooks

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	oldDocument   = "6d000000-0000-4000-8000-000000000001"
	otherDocument = "6d000000-0000-4000-8000-000000000002"
	oldRowsOfPage = 7
)

type oldRowsCase struct{ table, insert, change string }

var oldRowsCases = []oldRowsCase{
	{
		table: "document_blocks",
		insert: `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
			select '` + oldDocument + `', 'b' || n, 'old#b' || n, 'paragraph', n, repeat('x', 1000), 1, now(), n from generate_series($1::int, $2::int) n`,
		change: `update document_blocks set node_kind = node_kind, node_address = node_address, parent_block_id = 'b0', position = position + 1
			where artifact_id = $1::uuid and block_id like $2`,
	},
	{
		table: "document_block_texts",
		insert: `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
			select '` + oldDocument + `', 'b' || n, 1, repeat('x', 1000) from generate_series($1::int, $2::int) n`,
		change: `update document_block_text_store set kept_text = repeat('y', 1000) where artifact_id = $1::uuid and block_id like $2`,
	},
}

func plantOldDocuments(t *testing.T, database *Store) {
	t.Helper()
	for document, project := range map[string]string{oldDocument: "ALPHA", otherDocument: "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "artifacts", map[string]any{"id": document, "project_key": project, "slug": "spec", "kind": "doc", "ref_key": project + "/spec", "subject_project": project})
		plant(t, database, "artifact_versions", map[string]any{"artifact_id": document, "number": 1, "project_key": project})
	}
}

func (rows oldRowsCase) plantUnkeyed(t *testing.T, database *Store, first, last int) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), rows.insert, first, last)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (rows oldRowsCase) plantOneUnkeyedWithRoomInFront(t *testing.T, database *Store, pages, unkeyed int) {
	t.Helper()
	plantOldDocuments(t, database)
	changeRow(t, database, rows.insert, 1, unkeyed-1)
	rows.plantUnkeyed(t, database, unkeyed, unkeyed)
	changeRow(t, database, rows.insert, unkeyed+1, pages*oldRowsOfPage)
	requireFilled(t, database, rows.table, pages*oldRowsOfPage-1)
	changeRow(t, database, `delete from `+rows.table+` where ctid < '(1,0)'::tid`)
	testwait.Eventually(t, "a vacuum to remove the deleted rows of "+rows.table+", which an older snapshot may still read", func() bool {
		changeRow(t, database, `vacuum (index_cleanup on) `+rows.table)
		return deadRowsOf(t, database, rows.table) == 0
	})
}

func (rows oldRowsCase) requireMovedBehind(t *testing.T, ctx context.Context, q Queryer, block, project string) {
	t.Helper()
	var behind bool
	var held string
	if err := q.QueryRow(ctx, `select ctid < '(1,0)'::tid, coalesce(project_key, '') from `+rows.table+` where block_id = $1`, block).Scan(&behind, &held); err != nil || !behind || held != project {
		t.Fatalf("the change brought the row to the first page: %t, with the project %q (%v), want true and %q", behind, held, err, project)
	}
}

func (rows oldRowsCase) wantProject(t *testing.T, database *Store, block, project string) {
	t.Helper()
	contentWant(t, database, `select coalesce(project_key, '') from `+rows.table+` where block_id = '`+block+`'`, project)
}

func stampCalls(t *testing.T, tx pgx.Tx, change string, args ...any) int {
	t.Helper()
	var plans []struct {
		Triggers []struct {
			Name  string `json:"Trigger Name"`
			Calls int
		}
	}
	if err := tx.QueryRow(t.Context(), `explain (analyze, timing off, format json) `+change, args...).Scan(&plans); err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, plan := range plans {
		for _, trigger := range plan.Triggers {
			if strings.HasPrefix(trigger.Name, "zz_row_security_stamp") {
				calls += trigger.Calls
			}
		}
	}
	return calls
}

func TestAChangeLeavesOldRowsToAFillThatHasNotBegun(t *testing.T) {
	t.Parallel()
	for _, rows := range oldRowsCases {
		t.Run(rows.table, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			plantOldDocuments(t, database)
			const changed = 3
			rows.plantUnkeyed(t, database, 1, changed)
			begun := `insert into key_fills (table_name, started_at, done_at) values ('` + rows.table + `', now(), now());`
			for _, state := range []struct {
				name, before, change string
				calls                int
				project              string
			}{
				{"no row of the fill", ``, rows.change, 0, ""},
				{"the fill only named", `insert into key_fills (table_name) values ('` + rows.table + `')`, rows.change, 0, ""},
				{"another fill begun", `insert into key_fills (table_name, started_at) values ('artifacts', now())`, rows.change, 0, ""},
				{"the fill begun", `insert into key_fills (table_name, started_at) values ('` + rows.table + `', now())`, rows.change, changed, "ALPHA"},
				{"the fill ended", begun, rows.change, changed, "ALPHA"},
				{"the fill begun again", begun + `update key_fills set next_block = 0, stale = 0, done_at = null where table_name = '` + rows.table + `'`, rows.change, changed, "ALPHA"},
				{"the fill to mark its beginning again", begun + `update key_fills set started_at = null, next_block = 0, stale = 0, done_at = null where table_name = '` + rows.table + `'`, rows.change, 0, ""},
				{"no row of the fill, another document", ``, `update ` + rows.table + ` set artifact_id = '` + otherDocument + `' where artifact_id = $1::uuid and block_id like $2`, changed, "BETA"},
				{"control: a stamp at each update", contentFinalRegistry().unfilledTriggerSQL(rows.table), rows.change, changed, "ALPHA"},
			} {
				t.Run(state.name, func(t *testing.T) {
					tx, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(t.Context())
					if _, err := tx.Exec(t.Context(), state.before); err != nil {
						t.Fatal(err)
					}
					calls := stampCalls(t, tx, state.change, oldDocument, "%")
					var held int
					if err := tx.QueryRow(t.Context(), `select count(*) from `+rows.table+` where coalesce(project_key, '') = $1 and owner is null`, state.project).Scan(&held); err != nil {
						t.Fatal(err)
					}
					if calls != state.calls || held != changed {
						t.Errorf("the change of %d rows called the stamp %d times, and %d of them have the project %q, want %d calls and all", changed, calls, held, state.project, state.calls)
					}
				})
			}
		})
	}
}

// TestARowThatMovesBehindItsFillGetsItsKeys: the fill has passed the first page and finds nothing after it, so it ends
// without another walk. In the control no change stamps a row, and the fill ends without the row that moved there.
func TestARowThatMovesBehindItsFillGetsItsKeys(t *testing.T) {
	t.Parallel()
	for _, rows := range oldRowsCases {
		for name, project := range map[string]string{"as the triggers stand": "ALPHA", "control: no stamp of a row without keys": ""} {
			t.Run(rows.table+", "+name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				rows.plantOneUnkeyedWithRoomInFront(t, database, 10, 40)
				if project == "" {
					changeRow(t, database, `drop trigger zz_row_security_stamp_unfilled on `+rows.table)
				}
				changeRow(t, database, `insert into key_fills (table_name, started_at, next_block) values ($1, now(), 1)`, rows.table)

				changeRow(t, database, rows.change, oldDocument, "b40")
				rows.requireMovedBehind(t, t.Context(), database.Pool, "b40", project)
				keyRows(t, database, RowSecurityClasses, rows.table)
				if record := readKeyFill(t, database, rows.table); !record.done {
					t.Fatalf("the fill reads %+v, want it done", record)
				}
				rows.wantProject(t, database, "b40", project)
			})
		}
	}
}

// TestAFillWaitsForAChangeThatLeftItsRowsToIt: the change looks while the mark of the fill's beginning is not committed. Its
// row stands behind the first batch of the fill, and the change brings it to the first page. A change that has looked and
// has written no row yet holds the fill back too.
func TestAFillWaitsForAChangeThatLeftItsRowsToIt(t *testing.T) {
	t.Parallel()
	const pages, unkeyed, block = 86, 500, "b500"
	for _, rows := range oldRowsCases {
		for name, changed := range map[string]string{"a row that moved": block, "no row yet": "none"} {
			t.Run(rows.table+", "+name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openTestStore(t)
				rows.plantOneUnkeyedWithRoomInFront(t, database, pages, unkeyed)
				changeRow(t, database, `create function hold_fill_mark() returns trigger language plpgsql as $$
					begin
						perform pg_advisory_xact_lock(95);
						return null;
					end $$;
					create trigger hold_fill_mark after insert or update of started_at on key_fills
						for each row when (new.table_name = '`+rows.table+`') execute function hold_fill_mark()`)
				gate, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(95)`); err != nil {
					t.Fatal(err)
				}
				run := startKeyFill(t, ctx, database, RowSecurityClasses, rows.table)
				testwait.Until(t, "the transaction that marks the beginning to stop before its commit", func() (bool, bool) {
					held := pidQueuedBehind(t, gate, int32(run.pid))
					return held, held
				})

				change, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := change.Exec(ctx, rows.change, oldDocument, changed); err != nil {
					t.Fatal(err)
				}
				if changed == block {
					rows.requireMovedBehind(t, ctx, change, block, "")
				}
				if err := gate.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if !run.waits(t) {
					t.Error("the fill went on beside a change that had left its rows to it")
				}
				if err := change.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				run.finish(t)
				rows.wantProject(t, database, block, "ALPHA")
			})
		}
	}
}
