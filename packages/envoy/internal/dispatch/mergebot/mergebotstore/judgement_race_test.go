package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestRecordGroupSerializesInterleavedJudgements(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	initial := group(t, pool, "acme/widgets", day)
	initial.Judgement = 1
	record(t, s, initial)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	var held int64
	if err := tx.QueryRow(t.Context(), `select number from merge_bot_marks where repo = $1 and kind = 'judgement' for update`, initial.Repo).Scan(&held); err != nil {
		t.Fatal(err)
	}
	type result struct {
		judgement int64
		inserted  bool
		err       error
	}
	results := make(chan result, 2)
	newest := initial
	newest.ID = newID(t)
	newest.Judgement = 3
	newest.PassAt = day.Add(-time.Hour)
	newest.BaseSHA = "newest"
	stale := initial
	stale.ID = newID(t)
	stale.Judgement = 2
	stale.PassAt = day.Add(time.Hour)
	stale.BaseSHA = "stale"
	go func() { inserted, err := s.RecordGroup(t.Context(), newest); results <- result{3, inserted, err} }()
	waitForBlocked := func(want int) {
		testwait.Until(t, "judgement writers waiting on the locked marker", func() (int, bool) {
			var count int
			err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database()
				and `+lockwaittest.Waiting+` and query like '%merge_bot_marks%'`).Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			return count, count == want
		})
	}
	waitForBlocked(1)
	go func() { inserted, err := s.RecordGroup(t.Context(), stale); results <- result{2, inserted, err} }()
	waitForBlocked(2)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r := testwait.Receive(t, "completed judgement writer", results)
		if r.err != nil || r.inserted != (r.judgement == 3) {
			t.Fatalf("judgement %d inserted=%t error=%v", r.judgement, r.inserted, r.err)
		}
	}
	if latest, err := s.LatestJudgement(t.Context(), initial.Repo); err != nil || latest != 3 {
		t.Fatalf("interleaved writes regressed marker: %d, %v", latest, err)
	}
	var kept int64
	if err := pool.QueryRow(t.Context(), `select judgement from merge_bot_judgements where repo = $1`, initial.Repo).Scan(&kept); err != nil || kept != 3 {
		t.Fatalf("merge_bot_judgements, which the release before reads, holds %d, %v; want 3, the marker", kept, err)
	}
	last, found, err := s.LastGroup(t.Context(), initial.Repo)
	if err != nil || !found || last.Judgement != 3 || last.BaseSHA != "newest" {
		t.Fatalf("interleaved writes regressed group: %+v, %t, %v", last, found, err)
	}
}
