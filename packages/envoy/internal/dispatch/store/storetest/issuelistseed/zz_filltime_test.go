package issuelistseed_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZFillTimes(t *testing.T) {
	for _, profile := range []issuelistseed.Profile{issuelistseed.Production, issuelistseed.Tenfold} {
		db := storetest.Open(t)
		ctx := context.Background()
		if _, err := issuelistseed.Seed(ctx, db.Pool, profile); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, "vacuum analyze issues"); err != nil {
			t.Fatal(err)
		}
		var issues, never int
		if err := db.Pool.QueryRow(ctx, "select count(*), count(*) filter (where last_seq = 0) from issues").Scan(&issues, &never); err != nil {
			t.Fatal(err)
		}
		for _, fill := range []struct{ name, insert string }{
			{"issue_folds", "insert into public.issue_folds (key, project_key, key_folded, title_folded) select key, project_key, public.issue_fold(key), public.issue_fold(title) from public.issues"},
			{"issues_never_appended", "insert into public.issues_never_appended (key) select key from public.issues where last_seq = 0"},
		} {
			for run := 1; run <= 3; run++ {
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, "truncate "+fill.name); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				tag, err := tx.Exec(ctx, fill.insert)
				elapsed := time.Since(start)
				if err != nil {
					t.Fatal(err)
				}
				_ = tx.Rollback(ctx)
				t.Logf("FILL %s %s run %d: %d issues, %d at last_seq 0: wrote %d rows in %.1f ms", profile, fill.name, run, issues, never, tag.RowsAffected(), float64(elapsed.Microseconds())/1000)
			}
		}
	}
}
