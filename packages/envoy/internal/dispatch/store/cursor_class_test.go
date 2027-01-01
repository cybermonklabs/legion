package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlparse"
)

func TestCursorStatementsCarryTheirQueriesClass(t *testing.T) {
	t.Parallel()
	for _, row := range []classRow{
		{"declare c cursor for select 1", Read},
		{`declare "cursor with spaces" binary insensitive no scroll cursor without hold for select 1`, Read},
		{"declare c asensitive scroll cursor for with rows as (select 1) select * from rows", Read},
		{"declare c cursor for select public.search_coverage_issue_refresh('missing')", Write},
		{"declare c cursor for select * from things for update", Lock},
		{"declare c cursor for select public.owner_lock('exclusive', 1, array['owner'], 2.0, 3.0)", Lock},
		{"declare c cursor with hold for select 1", Write},
		{"fetch c", Read},
		{"fetch next from c", Read},
		{"fetch prior in c", Read},
		{"fetch first from c", Read},
		{"fetch last from c", Read},
		{"fetch absolute -3 from c", Read},
		{"fetch relative +2 from c", Read},
		{"fetch forward 100 from c", Read},
		{"fetch backward all from c", Read},
		{`fetch all from "cursor with spaces"`, Read},
		{"fetch 100 from c", Read},
		{"move forward 5 from c", Read},
		{"move backward from c", Read},
		{"close c", Read},
		{"close all", Read},
	} {
		t.Run(row.sql, func(t *testing.T) {
			if got := ClassOf(row.sql); got != row.want {
				t.Errorf("ClassOf = %s, want %s", got, row.want)
			}
			if got, err := sqlparse.ClassOf(row.sql, MigrationFunctionClass); err != nil || got != row.want {
				t.Errorf("PostgreSQL's parse = %s, %v, want %s", got, err, row.want)
			}
		})
	}
	for _, sql := range []string{
		"declare c unusual cursor for select 1", "declare c cursor select 1", "declare c cursor for",
		"declare c binary no cursor for select 1",
		"declare c cursor for delete from things", "fetch sideways 3 from c", "fetch 1.5 from c",
		"fetch absolute from c", "fetch forward 1 from c select 1", "close c select 1",
		"fetch forward - from c", "fetch backward + from c", "fetch - from c",
	} {
		if got := ClassOf(sql); got != Write {
			t.Errorf("ClassOf(%q) = %s, want Write for an unknown form", sql, got)
		}
	}
}

func TestACursorOverAWritingFunctionRecordsAWriteBeforeItsFirstFetch(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	marked := 0
	ctx := WithBeforeCommit(t.Context(), func(_ context.Context, _ pgx.Tx) error {
		marked++
		return nil
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `declare writing_cursor cursor for select public.search_coverage_issue_refresh('not-fetched')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if marked != 1 {
		t.Fatalf("the cursor committed before its first FETCH and took %d write steps, want 1", marked)
	}
}
