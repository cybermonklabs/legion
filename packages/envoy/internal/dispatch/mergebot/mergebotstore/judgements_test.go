package mergebotstore_test

import (
	"testing"
	"time"
)

func TestNewerUnchangedJudgementRefusesAStaleChangedGroup(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	first := group(t, pool, "acme/widgets", day)
	first.Judgement = 1
	record(t, s, first)
	unchanged := first
	unchanged.ID = newID(t)
	unchanged.Judgement = 2
	unchanged.PassAt = day.Add(-time.Hour)
	if inserted, err := s.RecordGroup(t.Context(), unchanged); err != nil || inserted {
		t.Fatalf("unchanged newer judgement inserted=%t error=%v", inserted, err)
	}
	stale := first
	stale.ID = newID(t)
	stale.PassAt = day.Add(time.Hour)
	stale.BaseSHA = "stale changed base"
	if inserted, err := s.RecordGroup(t.Context(), stale); err != nil || inserted {
		t.Fatalf("stale judgement overwrote unchanged newer judgement: inserted=%t error=%v", inserted, err)
	}
	if latest, err := s.LatestJudgement(t.Context(), first.Repo); err != nil || latest != 2 {
		t.Fatalf("latest judgement=%d error=%v", latest, err)
	}
	current := unchanged
	current.ID = newID(t)
	current.BaseSHA = "current changed base"
	if inserted, err := s.RecordGroup(t.Context(), current); err != nil || !inserted {
		t.Fatalf("current judgement recheck inserted=%t error=%v", inserted, err)
	}
	got, held, err := s.LastGroup(t.Context(), first.Repo)
	if err != nil || !held || got.Judgement != 2 || got.BaseSHA != current.BaseSHA {
		t.Fatalf("clock-skewed latest group=%+v held=%t error=%v", got, held, err)
	}
}

func TestStagingWindowInputPrefersPendingThenCompleted(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "" {
		t.Fatalf("an unread window invented an input: %q %v", input, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_window_passes(repo,completed,pending) values($1,'old-input','new-input')`, repo); err != nil {
		t.Fatal(err)
	}
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "new-input" {
		t.Fatalf("pending input did not supersede completed input: %q %v", input, err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_window_passes set completed='new-input',pending='' where repo=$1`, repo); err != nil {
		t.Fatal(err)
	}
	if input, err := s.StagingWindowInput(t.Context(), repo); err != nil || input != "new-input" {
		t.Fatalf("completed input disappeared after publication: %q %v", input, err)
	}
}
