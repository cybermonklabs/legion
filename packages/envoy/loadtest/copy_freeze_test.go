package main

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheMultiplyFreezesEachTableThatItVacuums makes a small copy whose last vacuum takes the small tables too.
// PostgreSQL then counts every page of each of them, and of its TOAST table, as frozen. The record of the copy's
// steps is left out, since the copy writes it after the vacuum too.
func TestTheMultiplyFreezesEachTableThatItVacuums(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	// A vacuum freezes no row whose commit is not on disk yet, and the test server commits without waiting for that.
	if _, err := database.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set synchronous_commit = on', current_database()); end $$`); err != nil {
		t.Fatal(err)
	}
	database.Pool.Reset()
	writeSmallCopySource(t, database, "OPEN", 3)
	t.Run("write a long comment", func(t *testing.T) {
		var words strings.Builder
		for i := range 300 {
			fmt.Fprintf(&words, "%x ", sha256.Sum256([]byte(strconv.Itoa(i))))
		}
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/OPEN-1/comments", `{"body":"`+words.String()+`"}`)
	})
	opts := copyOptions{CopyID: "freeze", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), VacuumFrom: 16 << 10}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatal(err)
	}
	type pages struct {
		Name                   string
		Held, Frozen           int
		ToastHeld, ToastFrozen int
	}
	rows, err := database.Pool.Query(ctx, `select c.relname::text, c.relpages, c.relallfrozen, coalesce(o.relpages, 0), coalesce(o.relallfrozen, 0)
		from loadtest_copy_progress p join pg_class c on c.oid = to_regclass(quote_ident(p.table_name)) left join pg_class o on o.oid = c.reltoastrelid
		where p.copy_id = $1 and p.step = $2 and p.table_name not in ('', 'loadtest_copy_progress') order by 1`, opts.CopyID, copyStepVacuum)
	if err != nil {
		t.Fatal(err)
	}
	vacuumed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pages])
	if err != nil {
		t.Fatal(err)
	}
	var held, toasted int
	for _, table := range vacuumed {
		held += table.Held
		toasted += table.ToastHeld
		if table.Frozen != table.Held || table.ToastFrozen != table.ToastHeld {
			t.Errorf("%s has %d of %d pages frozen, and its TOAST table %d of %d, want all", table.Name, table.Frozen, table.Held, table.ToastFrozen, table.ToastHeld)
		}
	}
	if held == 0 || toasted == 0 {
		t.Errorf("premise: the vacuum took %d tables with %d pages and %d TOAST pages, want pages of both", len(vacuumed), held, toasted)
	}
	t.Logf("the vacuum took %d tables with %d pages and %d TOAST pages", len(vacuumed), held, toasted)
}
