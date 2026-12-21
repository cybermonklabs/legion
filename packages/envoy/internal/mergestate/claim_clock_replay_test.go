package mergestate

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
)

// Three production chunks match the model's two earlier queries and final read.
// Each earlier query consumes twenty seconds, within the query's 25-second budget.
func TestMergeStateClaimClockAgreesWithTheModel(t *testing.T) {
	traces := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main:   "tests/models/stall-notice-envoy/stall_notice_envoy_checks.qnt",
		Module: "stall_notice_envoy_claim_clock_replay", Seed: "0x51a7", Traces: 1, Samples: 1, Steps: 6,
	})
	if len(traces) != 1 || len(traces[0].States) != 7 {
		t.Fatalf("claim-clock replay did not execute all six transitions: %+v", traces)
	}
	b := newMemBucket()
	for n := 1; n <= 11; n++ {
		_, _, err := update(b, PullRequest{Owner: "o", Repo: "r", Number: fmt.Sprint(n)}, true, func(r *Record) error { r.Owe("main"); return nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	g := &claimClockReplay{t: t, b: b, states: traces[0].States, epoch: time.Unix(100, 0), now: time.Unix(100, 0)}
	reader := Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: g, Now: func() time.Time { return g.now }}
	reader.Pass(context.Background())
	if g.calls != 3 {
		t.Fatalf("claim-clock replay read %d chunks, want 3", g.calls)
	}
	t.Log("seven model states replayed through Reader.Pass: three chunks, two bounded earlier queries, final competing claim refused")
}

type claimClockReplay struct {
	t      *testing.T
	b      *memBucket
	states []modelreplay.State
	epoch  time.Time
	now    time.Time
	calls  int
}

func (g *claimClockReplay) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.calls++
	state := g.states[2*g.calls-1]
	clock := record(record(varOf(state.Vars, "env"))["clock"])
	at := g.epoch.Add(time.Duration(toInt(clock["now"])) * 10 * time.Second)
	if !g.now.Equal(at) {
		g.t.Fatalf("step claim-clock-%d: production clock %v, model %v", g.calls, g.now, at)
	}
	slot := "A"
	if g.calls == 3 {
		slot = "B"
	}
	until := g.epoch.Add(time.Duration(toInt(mapGet(clock["until"], slot))) * 10 * time.Second)
	out := map[string]Answer{}
	for _, n := range numbers {
		p := PullRequest{Owner: owner, Repo: repo, Number: n}
		data, _, err := g.b.Get(Key(p))
		if err != nil {
			return nil, err
		}
		var r Record
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, err
		}
		if r.Claim == nil || r.Claim.Until != ms(until) {
			g.t.Fatalf("step claim-clock-%d: %s claim %+v, model deadline %v", g.calls, n, r.Claim, until)
		}
		if g.calls == 3 {
			final := record(record(varOf(g.states[6].Vars, "env"))["clock"])
			if toInt(mapGet(final["owner"], "B")) != 1 {
				g.t.Fatal("model let the competitor steal the final chunk")
			}
			if _, taken, err := take(g.b, p, g.now); err != nil || taken {
				g.t.Fatalf("step competing-final-chunk: production claim taken=%t err=%v, model refuses it", taken, err)
			}
		}
		out[n] = Answer{PullRequest: p, State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable}
	}
	after := record(record(varOf(g.states[2*g.calls].Vars, "env"))["clock"])
	g.now = g.epoch.Add(time.Duration(toInt(after["now"])) * 10 * time.Second)
	return out, nil
}
