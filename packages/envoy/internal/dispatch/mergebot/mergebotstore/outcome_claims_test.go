package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOutcomeClaimsUseDatabaseTimeAndExpire(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	interval := time.Minute
	if claimed, err := s.ClaimOutcomeStep(t.Context(), repo, interval); err != nil || !claimed {
		t.Fatalf("initial claim=%t error=%v", claimed, err)
	}
	if claimed, err := s.ClaimOutcomeStep(t.Context(), repo, interval); err != nil || claimed {
		t.Fatalf("unexpired claim=%t error=%v", claimed, err)
	}
	if claimed, err := s.ClaimOutcomeStep(t.Context(), "acme/other", interval); err != nil || !claimed {
		t.Fatalf("another repository claim=%t error=%v", claimed, err)
	}
	var databaseClock bool
	if err := pool.QueryRow(t.Context(), `select claimed_at <= now() and claimed_at > now() - interval '1 minute' from merge_bot_marks where repo = $1 and kind = 'outcome_claim'`, repo).Scan(&databaseClock); err != nil || !databaseClock {
		t.Fatalf("claim does not use the database clock: %t, %v", databaseClock, err)
	}
	var copied bool
	if err := pool.QueryRow(t.Context(), `select m.claimed_at = c.claimed_at from merge_bot_marks m join merge_bot_outcome_claims c using (repo) where m.repo = $1 and m.kind = 'outcome_claim'`, repo).Scan(&copied); err != nil || !copied {
		t.Fatalf("merge_bot_outcome_claims, which the release before reads, does not hold the claim: %t, %v", copied, err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_marks set claimed_at = now() - interval '1 minute' where repo = $1 and kind = 'outcome_claim'`, repo); err != nil {
		t.Fatal(err)
	}
	type result struct {
		claimed bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			claimed, err := s.ClaimOutcomeStep(t.Context(), repo, interval)
			results <- result{claimed, err}
		}()
	}
	close(start)
	winners := 0
	for range 2 {
		r := testwait.Receive(t, "expired claim contender", results)
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.claimed {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("expired claim admitted %d pods; want exactly one", winners)
	}
}
