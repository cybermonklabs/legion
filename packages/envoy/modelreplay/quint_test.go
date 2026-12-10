package modelreplay

import (
	"fmt"
	"math/big"
	"testing"
)

func TestQuintRunReplaysCounter(t *testing.T) {
	t.Parallel()
	traces := Quint(t).Run(t, RunOptions{
		Main: "packages/envoy/modelreplay/testdata/counter.qnt",
		Seed: "0x1234", Traces: 2, Samples: 2, Steps: 4,
	})
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			if len(trace.States) < 2 {
				t.Fatal("trace did not exercise a counter step")
			}
			var count int64
			Replay(t, trace, func(state State) error {
				switch state.Action {
				case "init":
					count = 0
				case "step":
					pick, _ := state.NondetPicks["delta"].(Variant)
					delta, ok := pick.Value.(*big.Int)
					if pick.Tag != "Some" || !ok || !delta.IsInt64() {
						return fmt.Errorf("expected an integer delta pick, got %v", state.NondetPicks["delta"])
					}
					count += delta.Int64()
				default:
					return fmt.Errorf("unexpected action %q", state.Action)
				}
				want, ok := state.Vars["count"].(*big.Int)
				if !ok || !want.IsInt64() || count != want.Int64() {
					return fmt.Errorf("Go counter = %d, Quint counter = %v", count, state.Vars["count"])
				}
				return nil
			})
		})
	}
}
