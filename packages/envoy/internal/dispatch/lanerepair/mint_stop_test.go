package lanerepair

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A mint GitHub refuses with a rate limit is the read's error, and the pass's stop, before the
// read asks the hub for the stream's boundary: a hub that cannot answer then does not hide the
// App's refusal behind its own error, and no object is claimed.
func TestARefusedMintStopsTheReadBeforeTheStreamBoundary(t *testing.T) {
	rig := newRepairRig(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	unanswering, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	bustest.Close(t, unanswering)
	rig.publisher.Bus = unanswering
	ctx, stops := githubreads.WithStops(t.Context())
	o := Object{Repo: repairRepo, HeadSHA: repairSHA, Kind: contracts.GithubCheckRun, ID: 1}
	claimed := false
	_, sent, err := rig.publisher.ReadInEpoch(ctx, o, "ci_repair", 0, func(uint64) (bool, error) {
		claimed = true
		return true, nil
	})
	if _, limited := githubapp.AsRateLimit(err); !limited {
		t.Fatalf("a read whose mint GitHub refused answered %v; want the mint's rate limit, not the hub's error", err)
	}
	if sent || claimed {
		t.Fatalf("a read whose mint GitHub refused: sent %t, claimed %t; want neither", sent, claimed)
	}
	if stop, ok := stops.PassStop(); !ok || stop.Key != githubreads.AppKey || stop.Reason != githubreads.ReasonRateLimited {
		t.Fatalf("the register's refusals are %+v; want a pass stop under key 0, rate_limited", stops.Refusals())
	}
}
