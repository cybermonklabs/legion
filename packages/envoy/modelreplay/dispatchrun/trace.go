// Package dispatchrun decodes the bounded Quint scenarios replayed by the Dispatch API and client tests.
package dispatchrun

import (
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

type Step struct {
	Op, Phase             string
	Pod, Arg, Root, Bound int
	Turn, Terminals       int
	Lease                 int
	PendingEnd, Allowed   bool
}

func Trace(t testing.TB, late bool, apply func(Step) error) {
	t.Helper()
	module, count := "dispatchrunReplay", 21
	if late {
		module, count = "dispatchrunLateReplay", 10
	}
	q := modelreplay.Quint(t)
	traces := q.Run(t, modelreplay.RunOptions{Main: "tests/models/dispatchrun/replay.qnt", Module: module,
		Seed: "0x9156", Traces: 1, Samples: 1, Steps: count + 1, Invariant: "allSafe"})
	if len(traces) != 1 || len(traces[0].States) != count+1 {
		t.Fatalf("%s replay did not reach the concluding sweep: got %d traces, want one with %d states", module, len(traces), count+1)
	}
	modelreplay.Replay(t, traces[0], func(state modelreplay.State) error {
		var record modelreplay.Record
		for name, value := range state.Vars {
			if name == "s" || strings.HasSuffix(name, "::s") {
				if record != nil {
					return fmt.Errorf("more than one dispatch run state in trace")
				}
				record, _ = value.(modelreplay.Record)
			}
		}
		if record == nil {
			return fmt.Errorf("trace has no dispatch run state")
		}
		x := Step{}
		var ok bool
		if x.Op, ok = record["op"].(string); !ok {
			return fmt.Errorf("missing action")
		}
		if x.Phase, ok = record["phase"].(string); !ok {
			return fmt.Errorf("missing session phase")
		}
		if x.PendingEnd, ok = record["pendingEnd"].(bool); !ok {
			return fmt.Errorf("missing pending-end flag")
		}
		if x.Allowed, ok = record["allowed"].(bool); !ok {
			return fmt.Errorf("missing grant decision")
		}
		for _, f := range []struct {
			name string
			out  *int
		}{
			{"pod", &x.Pod}, {"arg", &x.Arg}, {"root", &x.Root}, {"bound", &x.Bound}, {"turn", &x.Turn}, {"terminals", &x.Terminals},
		} {
			n, ok := record[f.name].(*big.Int)
			if !ok || !n.IsInt64() || n.Int64() < 0 || n.Int64() > 2 {
				return fmt.Errorf("invalid bounded field %s: %v", f.name, record[f.name])
			}
			*f.out = int(n.Int64())
		}
		leases, ok := record["leases"].(modelreplay.Set)
		if !ok || len(leases) > 1 {
			return fmt.Errorf("invalid live starter set %v", record["leases"])
		}
		if len(leases) != 0 {
			p, ok := leases[0].(*big.Int)
			if !ok || !p.IsInt64() || p.Int64() < 1 || p.Int64() > 2 {
				return fmt.Errorf("invalid live starter: %v", leases)
			}
			x.Lease = int(p.Int64())
		}
		if err := apply(x); err != nil {
			return fmt.Errorf("%s pod=%d argument=%d: %w", x.Op, x.Pod, x.Arg, err)
		}
		return nil
	})
}
