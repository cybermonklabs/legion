package goingagent

import (
	"context"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestTheAgentClaimsNoNewRunNearItsMemoryLimit(t *testing.T) {
	t.Parallel()
	held := read(totalMemory)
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
				t.Errorf("with %d bytes held under a limit of %d, the agent claimed %d times, want claims %t", read(totalMemory), tc.limit, claims.Load(), tc.claims)
			}
			if health := agent.health(); health.MemoryLimitBytes != tc.limit {
				t.Errorf("the agent's renewal says its limit is %d, want %d", health.MemoryLimitBytes, tc.limit)
			}
		})
	}
}

//nolint:paralleltest // it gives the process's free heap back to the system, which the tests beside it measure
func TestHeapThatGoGaveBackDoesNotStopTheAgentsClaims(t *testing.T) {
	func() {
		ballast := make([]byte, 256<<20)
		runtime.KeepAlive(ballast)
	}()
	runtime.GC()
	debug.FreeOSMemory()
	samples := []metrics.Sample{{Name: totalMemory}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(samples)
	total, released := samples[0].Value.Uint64(), samples[1].Value.Uint64()
	if released < 128<<20 || released > total {
		t.Fatalf("UNKNOWN: Go gave back %d of the %d bytes it holds, too few to tell memory in use from memory held", released, total)
	}
	limit := (total - released/2) * 100 / claimMemory
	if (&Agent{MemoryLimit: limit}).pressed() {
		t.Errorf("with %d bytes held, %d of them given back to the system, the agent claims no new run under a limit of %d; want it to count the %d bytes in use", total, released, limit, total-released)
	}
}
