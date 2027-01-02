package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestSeedFinishLeavesOnACopyWhatItsDumpOwed(t *testing.T) {
	t.Parallel()
	for _, image := range []bool{false, true} {
		t.Run(fmt.Sprintf("image migrated %t", image), func(t *testing.T) {
			t.Parallel()
			db := openServedDatabase(t)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			owe := func(document string, since time.Time) {
				t.Helper()
				exec("set session_replication_role = replica; insert into document_block_versions (artifact_id, store_owed_at, store_owed_rule) values ('" +
					document + "', '" + since.Format(time.RFC3339Nano) + "', 2); set session_replication_role = origin")
			}
			const old, late, made = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
			dump := time.Date(2026, 12, 31, 8, 54, 11, 0, time.UTC)
			copied := dump.Add(48 * time.Hour)
			exec(copyProgressDDL)
			exec(`insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record) values ('c', $1, '', 0, jsonb_build_object(
				'source', jsonb_build_object('kind', 'dump'), 'clone', jsonb_build_object('recovery_point', $2::timestamptz), 'time_shift_seconds', 172800))`, copyStepCensus, dump)
			owe(old, copied.Add(-72*time.Hour))
			owe(late, copied)
			exec(`insert into refs_one_source_seed_owed (kind, id, enqueued_at) values ('artifact', $1, $2)`, old, copied.Add(-time.Hour))

			finish := func() (string, time.Duration, error) {
				logged := &logtest.Buffer{}
				f, clock := fakeFinisher(10*time.Hour, logged)
				f.imageMigrated = image
				start := *clock
				err := f.finish(t.Context(), db.Pool)
				return logged.String(), clock.Sub(start), err
			}
			said, waited, err := finish()
			if err != nil || waited != 0 {
				t.Fatalf("with only what the dump owed, seed-finish ended after %s: %v, want at once and no error", waited, err)
			}
			for _, want := range []string{"block_index_documents: 2 of the dump's own stay", "refs_one_source_seed_owed: 1 of the dump's own stay"} {
				if !strings.Contains(said, want) {
					t.Errorf("seed-finish logged no %q:\n%s", want, said)
				}
			}

			owe(made, copied.Add(time.Second))
			_, waited, err = finish()
			if got := fmt.Sprint(err); waited != seedFinishStandstill || !strings.Contains(got, "still owes block_index_documents (1) since the dump") ||
				!strings.Contains(got, made) || strings.Contains(got, old) || strings.Contains(got, late) {
				t.Errorf("with a document owed since the copy, seed-finish ended after %s: %v, want %s and that document alone named", waited, err, seedFinishStandstill)
			}

			exec(`update public.loadtest_copy_progress set record = jsonb_set(record, '{source,kind}', '"seed"')`)
			exec(`delete from document_block_versions where artifact_id = $1`, made)
			for _, held := range []struct{ by, settle string }{
				{"refs_one_source_seed_owed (1)", "delete from refs_one_source_seed_owed"},
				{"block_index_documents (2)", "delete from document_block_versions"},
			} {
				if _, _, err = finish(); !strings.Contains(fmt.Sprint(err), "still owes "+held.by) {
					t.Errorf("on a copy of a seed, seed-finish ended with %v, want it held by %s", err, held.by)
				}
				exec(held.settle)
			}
		})
	}
}

func TestSeedFinishReportsALongWait(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		settled time.Duration
		reports int
	}{
		{"settled before the first report is due", 14 * time.Minute, 0},
		{"settled after 50 minutes", 50 * time.Minute, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logged := &logtest.Buffer{}
			f, clock := fakeFinisher(10*time.Hour, logged)
			start := *clock
			err := f.waitOwed(t.Context(), func(context.Context) (int64, error) {
				if clock.Sub(start) >= c.settled {
					return 0, nil
				}
				return 3, nil
			}, func(n int64) string { return fmt.Sprintf("%d graphs unbuilt", n) })
			if got := strings.Count(logged.String(), "still waiting: 3 graphs unbuilt\n"); err != nil || got != c.reports {
				t.Errorf("the wait ended with %v and %d reports, want none and %d:\n%s", err, got, c.reports, logged.String())
			}
		})
	}
}
