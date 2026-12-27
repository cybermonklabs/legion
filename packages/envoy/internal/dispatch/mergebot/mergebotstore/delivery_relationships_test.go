package mergebotstore_test

import (
	"testing"
	"time"
)

func TestMergeBotMarksKeepEachClaimApart(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	if claimed, err := s.ClaimOutcomeStep(ctx, repo, time.Hour); err != nil || !claimed {
		t.Fatalf("claim outcome: %t, %v", claimed, err)
	}
	if claimed, err := s.ClaimStagingStep(ctx, repo, time.Hour); err != nil || !claimed {
		t.Fatalf("independent staging claim: %t, %v", claimed, err)
	}
	var kinds int
	if err := pool.QueryRow(ctx, `select count(*) from merge_bot_marks where repo=$1 and kind in ('outcome','staging')`, repo).Scan(&kinds); err != nil || kinds != 2 {
		t.Fatalf("mark kinds = %d, %v; want independent outcome and staging rows", kinds, err)
	}
	if _, err := pool.Exec(ctx, `update merge_bot_marks set claimed_at=now()-interval '2 hours' where repo=$1 and kind='outcome'`, repo); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimOutcomeStep(ctx, repo, time.Hour); err != nil || !claimed {
		t.Fatalf("claim outcome after its claim expired: %t, %v", claimed, err)
	}
	if claimed, err := s.ClaimStagingStep(ctx, repo, time.Hour); err != nil || claimed {
		t.Fatalf("staging claim beside the expired outcome claim: %t, %v; want it still held", claimed, err)
	}
}
