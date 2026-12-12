package store_test

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pmAwaitFillRetry(t *testing.T, recorder *logtest.Recorder, done <-chan pmBatchAnswer) {
	t.Helper()
	testwait.Until(t, "the running pass to retain and retry its skipped key", func() (string, bool) {
		select {
		case answer := <-done:
			t.Fatalf("pass ended with a held, stale member: %+v", answer)
		default:
		}
		last := "no log record"
		for _, record := range recorder.Records() {
			last = record.Message
			if last == "dispatch: the priority member projects pass retries skipped rows" {
				return last, true
			}
		}
		return last, false
	})
}

func pmStaleStart(t *testing.T) {
	db := pmOpen(t)
	if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmExec(t, db.Pool, `delete from priority_members where issue_key='BETA-1';update issues set project_key='ACME',number=9 where key='BETA-1'`)
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	for _, want := range []int64{1, 0} {
		n, err := db.FillPriorityMemberProjects(t.Context())
		if err != nil || n != want {
			t.Fatalf("start rewritten=%d err=%v, want %d", n, err, want)
		}
	}
	pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
	var endCounts []int64
	for _, record := range recorder.Records() {
		if record.Message == "dispatch: the priority member projects pass ended" {
			record.Attrs(func(a slog.Attr) bool {
				if a.Key == "rewritten" {
					endCounts = append(endCounts, a.Value.Int64())
				}
				return true
			})
		}
	}
	if !slices.Equal(endCounts, []int64{1, 0}) {
		t.Fatalf("pass end lines counted rewrites %v", endCounts)
	}
}

func pmEarlierFill(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `truncate priority_members,priority_member_projects_owed;
		select public.priority_members_recompute(array['ACME-1','BETA-1','GAMMA-1','GAMMA-2'],null,false)`)
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
	if n := pmPending(t, db); n != 4 {
		t.Fatalf("the previous fill's direct recompute owed %d roots, want 4", n)
	}
	if n := pmDrain(t, db); n != 0 {
		t.Fatalf("a previous fill's already-correct copies needed %d rewrites", n)
	}
	pmEqual(t, db)
}

func pmReadFinished(t *testing.T, db *store.Store, want bool) {
	t.Helper()
	done, err := db.PriorityMemberProjectsFillDone(t.Context())
	if err != nil || done != want {
		t.Fatalf("priority copy progress done=%t err=%v, want %t", done, err, want)
	}
}

func pmFixedSnapshotBehindBatch(t *testing.T, drain bool) {
	head := pmOpen(t)
	pmDue(t, head, "GAMMA-1")
	base := store.OpenBeforePriorityMemberProjectsForTest(t)
	pmSeed(t, base)
	for _, db := range []*store.Store{base, head} {
		tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		var own bool
		if err := tx.QueryRow(t.Context(), `select own from priority_members where issue_key='GAMMA-1'`).Scan(&own); err != nil {
			t.Fatal(err)
		}
		if db == base {
			pmExec(t, db.Pool, `select priority_members_recompute(array['GAMMA-1'])`)
		} else if _, _, _, err := pmBatch(t, db, drain); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(t.Context(), `update priority_members set own=true where issue_key='GAMMA-1'`)
		_ = tx.Rollback(t.Context())
		if !isPGCode(err, "40001") {
			t.Fatalf("fixed-snapshot write behind upkeep=%v, want the base's 40001", err)
		}
	}
}
