package store_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type rowFill struct {
	Table, Trigger, Stamp string
	Late                  bool
}

func readRowFills(t *testing.T, q store.Queryer) []rowFill {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select c.relname::text, fill.tgname::text, stamp.tgname::text, fill.tgname > stamp.tgname
		from pg_trigger stamp
		join pg_class c on c.oid = stamp.tgrelid and c.relnamespace = 'public'::regnamespace
		join pg_proc p on p.oid = stamp.tgfoid and p.proname like '%\_row\_security\_stamp'
		join pg_trigger fill on fill.tgrelid = stamp.tgrelid
		join pg_proc filling on filling.oid = fill.tgfoid and filling.proname not like '%\_row\_security\_stamp'
		where stamp.tgtype & 7 = 7 and fill.tgtype & 7 = 7 and not fill.tgisinternal and fill.tgparentid = 0
		order by 1, 2`)
	if err != nil {
		t.Fatalf("read the triggers that run before an insert beside a stamp: %v", err)
	}
	fills, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rowFill])
	if err != nil {
		t.Fatalf("read the triggers that run before an insert beside a stamp: %v", err)
	}
	return fills
}

func TestEveryFillOfANewRowRunsBeforeItsStamp(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	fills := readRowFills(t, database.Pool)
	if len(fills) == 0 {
		t.Fatal("no table has a trigger that fills a new row beside its stamp, so this test compares nothing")
	}
	for _, fill := range fills {
		if fill.Late {
			t.Errorf("%s of %s runs after %s, so the keys of a new row are made without what it writes. "+
				"PostgreSQL runs the triggers of one event by name: give it a name that sorts before the stamp's.", fill.Trigger, fill.Table, fill.Stamp)
		}
	}

	for _, fill := range fills {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		const late = "zzz_late"
		if _, err := tx.Exec(t.Context(), `alter trigger `+pgx.Identifier{fill.Trigger}.Sanitize()+` on `+pgx.Identifier{"public", fill.Table}.Sanitize()+` rename to `+late); err != nil {
			t.Fatalf("control, rename %s of %s: %v", fill.Trigger, fill.Table, err)
		}
		if !slices.Contains(readRowFills(t, tx), rowFill{Table: fill.Table, Trigger: late, Stamp: fill.Stamp, Late: true}) {
			t.Errorf("control: %s of %s has a name that sorts after its stamp's, and the check does not find it", fill.Trigger, fill.Table)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d triggers fill a new row beside its stamp: %v", len(fills), fills)
}
