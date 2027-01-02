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
	if claim, err := s.ClaimStagingStep(ctx, repo, time.Hour); err != nil || !claim.Won {
		t.Fatalf("independent staging claim: %+v, %v", claim, err)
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

// A claim of the staging step answers the claim that stood before it: the one that it replaced, or the
// one that refused it. The bot compares that claim with the one it wrote last, to learn whether another
// process held the staging step since (mergebot.Bot.keepStagingClaim).
func TestAStagingClaimAnswersTheClaimThatStoodBeforeIt(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	first, err := s.ClaimStagingStep(ctx, repo, time.Hour)
	if err != nil || !first.Won || first.At.IsZero() || !first.Prior.IsZero() {
		t.Fatalf("the first claim = %+v, %v; want it won, with no claim before it", first, err)
	}
	refused, err := s.ClaimStagingStep(ctx, repo, time.Hour)
	if err != nil || refused.Won || !refused.At.IsZero() || !refused.Prior.Equal(first.At) {
		t.Fatalf("a claim within the interval = %+v, %v; want it refused by the claim at %s", refused, err, first.At)
	}
	var other time.Time
	if err := pool.QueryRow(ctx, `update merge_bot_marks set claimed_at=now()-interval '2 hours' where repo=$1 and kind='staging' returning claimed_at`, repo).Scan(&other); err != nil {
		t.Fatal(err)
	}
	next, err := s.ClaimStagingStep(ctx, repo, time.Hour)
	if err != nil || !next.Won || !next.Prior.Equal(other) || !next.At.After(other) {
		t.Fatalf("a claim after another old one = %+v, %v; want it won over the claim at %s", next, err, other)
	}
	if again, err := s.ClaimStagingStep(ctx, repo, time.Hour); err != nil || again.Won || !again.Prior.Equal(next.At) {
		t.Fatalf("a claim within the interval of the last = %+v, %v; want it refused by the claim at %s", again, err, next.At)
	}
}
