package mergebotstore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAGroupWaitsForAnEarlierBuildsMarkerOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := mergebotstore.New(database.Pool)
	g := group(t, database.Pool, "acme/widgets", day)
	record(t, s, g)
	g.ID, g.Judgement, g.PassAt, g.BaseSHA = newID(t), g.Judgement+1, day.Add(time.Minute), "later"
	storetest.RowWait(t, database, "%merge_bot_judgements%",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from merge_bot_judgements where repo = $1 for update`, g.Repo)
			return err
		},
		func(ctx context.Context) error {
			_, err := s.RecordGroup(ctx, g)
			return err
		})
	last, found, err := s.LastGroup(t.Context(), g.Repo)
	if err != nil || !found || last.Judgement != g.Judgement || last.BaseSHA != "later" {
		t.Fatalf("last group %+v, found %t, error %v; want judgement %d", last, found, err, g.Judgement)
	}
}

// The interleaved judgements of TestRecordGroupSerializesInterleavedJudgements, with the marker held
// past several tries of each waiter's wait: the record that queued first is still recorded first.
func TestInterleavedJudgementsKeepTheirOrderBehindAMarkerHeldPastSeveralTries(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	initial := group(t, pool, "acme/widgets", day)
	initial.Judgement = 1
	record(t, s, initial)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `select 1 from merge_bot_judgements where repo = $1 for update`, initial.Repo); err != nil {
		t.Fatal(err)
	}
	type result struct {
		judgement int64
		inserted  bool
		err       error
	}
	results := make(chan result, 2)
	newest, stale := initial, initial
	newest.ID, newest.Judgement, newest.PassAt, newest.BaseSHA = newID(t), 3, day.Add(-time.Hour), "newest"
	stale.ID, stale.Judgement, stale.PassAt, stale.BaseSHA = newID(t), 2, day.Add(time.Hour), "stale"
	waiting := func(want int) {
		testwait.Until(t, "judgement writers waiting", func() (int, bool) {
			var count int
			if err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database()
				and query like '%merge_bot_judgements%' and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			return count, count == want
		})
	}
	go func() { inserted, err := s.RecordGroup(t.Context(), newest); results <- result{3, inserted, err} }()
	waiting(1)
	go func() { inserted, err := s.RecordGroup(t.Context(), stale); results <- result{2, inserted, err} }()
	waiting(2)
	testwait.Quiet(t, "a judgement writer's answer while the row is held", results, storetest.HeldWaitSpan,
		"the row is held this long, past a transaction's bound, while both writers wait; an answer is the one sign one stopped waiting, and nothing reports a wait that goes on")
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r := testwait.Receive(t, "judgement writer", results)
		if r.err != nil || r.inserted != (r.judgement == 3) {
			t.Fatalf("judgement %d inserted=%t error=%v", r.judgement, r.inserted, r.err)
		}
	}
	if latest, err := s.LatestJudgement(t.Context(), initial.Repo); err != nil || latest != 3 {
		t.Fatalf("marker = %d, %v; want 3", latest, err)
	}
	if last, found, err := s.LastGroup(t.Context(), initial.Repo); err != nil || !found || last.BaseSHA != "newest" {
		t.Fatalf("last group %+v, %t, %v; want newest", last, found, err)
	}
}

func TestAnOutcomeClaimWaitsForAnEarlierBuildsClaimOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := mergebotstore.New(database.Pool)
	const repo = "acme/widgets"
	if claimed, err := s.ClaimOutcomeStep(t.Context(), repo, 0); err != nil || !claimed {
		t.Fatalf("first claim %t, %v", claimed, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update merge_bot_outcome_claims set claimed_at = now() - interval '1 hour' where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	var claimed bool
	storetest.RowWait(t, database, "%merge_bot_outcome_claims%",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update merge_bot_outcome_claims set claimed_at = now() - interval '1 hour' where repo = $1`, repo)
			return err
		},
		func(ctx context.Context) error {
			var err error
			claimed, err = s.ClaimOutcomeStep(ctx, repo, time.Minute)
			return err
		})
	if !claimed {
		t.Fatal("the claim behind a rolled-back renewal was refused")
	}
}

func TestARunCauseWaitsForAnEarlierBuildsInsertOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := mergebotstore.New(database.Pool)
	c := mergebot.RunCause{Repo: "acme/widgets", Run: 41, Attempt: 1, GroupSHA: "group-a", At: day, Verdict: "lands"}
	var inserted bool
	storetest.RowWait(t, database, "%merge_bot_run_causes%",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
				values ($1, $2, $3, 'held', $4, 'unknown', '{}', '{}', false)`, c.Repo, c.Run, c.Attempt, c.At)
			return err
		},
		func(ctx context.Context) error {
			var err error
			inserted, err = s.RecordRunCause(ctx, c)
			return err
		})
	if !inserted {
		t.Fatal("the cause behind a rolled-back insert was not recorded")
	}
}

func TestOutcomesWaitForAnEarlierBuildsInsertOutsideTheirTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := mergebotstore.New(database.Pool)
	o := mergebot.Outcome{Repo: "acme/widgets", Number: 7, Head: "head-7", Kind: "landed", At: day}
	storetest.RowWait(t, database, "%merge_bot_outcomes%",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into merge_bot_outcomes (repo, number, head, kind, ended_at) values ($1, $2, $3, 'left_other', $4)`,
				o.Repo, o.Number, o.Head, o.At)
			return err
		},
		func(ctx context.Context) error { return s.RecordOutcomes(ctx, []mergebot.Outcome{o}) })
	got, err := s.OutcomesBetween(t.Context(), o.Repo, day, day.Add(time.Second))
	if err != nil || len(got) != 1 || got[0].Kind != "landed" {
		t.Fatalf("outcomes %+v, %v; want the landed outcome", got, err)
	}
}
