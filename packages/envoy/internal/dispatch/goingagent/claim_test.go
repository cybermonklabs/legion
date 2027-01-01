package goingagent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestAClaimTheServerHeldWithNoRunIsFollowedAtOnceAndOtherClaimsWaitThePause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		held            time.Duration
		fails           bool
		soonest, latest time.Duration
	}{
		{"a claim the server held for longer than the pause", claimPause + claimPause/4, false, 0, claimPause / 4},
		{"a claim the server answered at once", 0, false, claimPause * 3 / 4, 2 * claimPause},
		{"a claim that failed after a long wait", claimPause + claimPause/4, true, claimPause * 3 / 4, 2 * claimPause},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), tc.held+4*claimPause)
			defer cancel()
			var mu sync.Mutex
			var asked, answered []time.Time
			wire := &fakeWire{claim: func(ctx context.Context) (agentwire.ClaimAnswer, error) {
				mu.Lock()
				asked = append(asked, time.Now())
				first := len(asked) == 1
				mu.Unlock()
				if !first {
					cancel()
					return agentwire.ClaimAnswer{}, nil
				}
				select {
				case <-time.After(tc.held):
				case <-ctx.Done():
				}
				mu.Lock()
				answered = append(answered, time.Now())
				mu.Unlock()
				if tc.fails {
					return agentwire.ClaimAnswer{}, errors.New("the server could not claim")
				}
				return agentwire.ClaimAnswer{}, nil
			}}
			if err := (&Agent{Wire: wire}).Run(ctx); err != nil {
				t.Fatalf("Run = %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) < 2 || len(answered) < 1 {
				t.Fatalf("the agent claimed %d times, want a second claim after the first", len(asked))
			}
			if gap := asked[1].Sub(answered[0]); gap < tc.soonest || gap > tc.latest {
				t.Errorf("the second claim came %s after the first was answered, want between %s and %s", gap, tc.soonest, tc.latest)
			}
		})
	}
}
