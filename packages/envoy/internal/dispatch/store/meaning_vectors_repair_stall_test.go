package store

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestMeaningVectorRepairNamesStalledTransactions(t *testing.T) {
	for _, tc := range []struct {
		name            string
		prepared, stale bool
	}{
		{"old transaction", false, true}, {"recent transaction control", false, false}, {"prepared transaction", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openLabelTestStore(t)
			ctx := context.Background()
			execFixture(t, ctx, db, "clear bootstrap repairs", `delete from meaning_vectors_owner_repairs`)
			if tc.prepared {
				var max int
				if err := db.Pool.QueryRow(ctx, `select current_setting('max_prepared_transactions')::integer`).Scan(&max); err != nil {
					t.Fatal(err)
				}
				if max == 0 {
					t.Skip("Postgres has prepared transactions disabled")
				}
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var pid int
			if err := tx.QueryRow(ctx, `select pg_backend_pid(),pg_current_xact_id()::text`).Scan(&pid, new(string)); err != nil {
				t.Fatal(err)
			}
			gid := fmt.Sprintf("meaning_stall_%d", pid)
			prepared := false
			if tc.prepared {
				// The store's transaction and pool refuse transaction control sent as text, so the
				// prepare goes through the connection the transaction wraps.
				if _, err := InnerConnForTest(tx).Exec(ctx, `prepare transaction '`+gid+`'`); err != nil {
					t.Fatal(err)
				}
				prepared = true
				t.Cleanup(func() {
					if prepared {
						preparedControl(t, ctx, db, "rollback prepared", `rollback prepared '`+gid+`'`)
					}
				})
			}
			queued := "clock_timestamp()"
			if tc.stale {
				queued = "clock_timestamp()-interval '11 minutes'"
			}
			execFixture(t, ctx, db, "queue observed repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,queued_at,seen_at)
				values('issue','LABL-1',`+queued+`,clock_timestamp())`)
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 0 {
				t.Fatalf("held repair: count=%d error=%v", n, err)
			}
			out := logs.String()
			if tc.stale {
				want := fmt.Sprintf("blocking_pid=%d", pid)
				if tc.prepared {
					want = "prepared_gid=" + gid
				}
				if !strings.Contains(out, "meaning vector owner repair stalled") || !strings.Contains(out, want) {
					t.Fatalf("stalled warning lacks %q: %s", want, out)
				}
			} else if strings.Contains(out, "meaning vector owner repair stalled") {
				t.Fatalf("recent entry warned: %s", out)
			}
			if tc.prepared {
				preparedControl(t, ctx, db, "commit prepared", `commit prepared '`+gid+`'`)
				prepared = false
			} else if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 1 {
				t.Fatalf("released repair: count=%d error=%v", n, err)
			}
		})
	}
}
