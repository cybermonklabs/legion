package mergebotstore_test

import (
	"testing"
	"time"
)

func TestMergeBotMarksKeepEachClaimAndEarlierWriter(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	if claimed, err := s.ClaimOutcomeStep(ctx, repo, time.Hour); err != nil || !claimed {
		t.Fatalf("claim outcome: %t, %v", claimed, err)
	}
	if _, claimed, err := s.ClaimStagingStep(ctx, repo, time.Hour); err != nil || !claimed {
		t.Fatalf("independent staging claim: %t, %v", claimed, err)
	}
	var kinds int
	if err := pool.QueryRow(ctx, `select count(*) from merge_bot_marks where repo=$1 and kind in ('outcome','staging')`, repo).Scan(&kinds); err != nil || kinds != 2 {
		t.Fatalf("mark kinds = %d, %v; want independent outcome and staging rows", kinds, err)
	}
	if _, err := pool.Exec(ctx, `update merge_bot_outcome_claims set claimed_at=now()-interval '2 hours' where repo=$1`, repo); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimOutcomeStep(ctx, repo, time.Hour); err != nil || !claimed {
		t.Fatalf("claim after earlier writer expires it: %t, %v", claimed, err)
	}
	var oldReadable bool
	if err := pool.QueryRow(ctx, `select claimed_at > now()-interval '1 minute' from merge_bot_outcome_claims where repo=$1`, repo).Scan(&oldReadable); err != nil || !oldReadable {
		t.Fatalf("earlier reader sees latest claim: %t, %v", oldReadable, err)
	}
	if _, err := pool.Exec(ctx, `insert into merge_bot_judgements(repo,judgement) values($1,42)`, repo); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LatestJudgement(ctx, repo); err != nil || got != 42 {
		t.Fatalf("earlier judgement writer = %d, %v; want 42", got, err)
	}
}
