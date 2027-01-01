package goingagent

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestTheAgentClaimsNoNewRunNearItsMemoryLimit(t *testing.T) {
	t.Parallel()
	held := agentwire.RuntimeHealth().TotalBytes
	if held == 0 {
		t.Fatal("the Go runtime reports no memory held, so no limit can be near it")
	}
	for _, tc := range []struct {
		name   string
		limit  uint64
		claims bool
	}{
		{"memory at four fifths of the limit", held * 5 / 4, false},
		{"memory far under the limit, whatever the tests beside it hold", held * 256, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var claims atomic.Int32
			wire := &fakeWire{claim: func(context.Context) (agentwire.ClaimAnswer, error) {
				claims.Add(1)
				return agentwire.ClaimAnswer{}, nil
			}}
			agent := &Agent{Wire: wire, MemoryLimit: tc.limit}
			ctx, cancel := context.WithTimeout(t.Context(), claimPause+claimPause/2)
			defer cancel()
			if err := agent.Run(ctx); err != nil {
				t.Fatalf("Run = %v", err)
			}
			if claimed := claims.Load() != 0; claimed != tc.claims {
				t.Errorf("with %d bytes held under a limit of %d, the agent claimed %d times, want claims %t", agentwire.RuntimeHealth().TotalBytes, tc.limit, claims.Load(), tc.claims)
			}
			if health := agent.health(); health.MemoryLimitBytes != tc.limit {
				t.Errorf("the agent's renewal says its limit is %d, want %d", health.MemoryLimitBytes, tc.limit)
			}
		})
	}
}
