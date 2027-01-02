package modelreplay

import (
	"math/big"
	"testing"
)

func TestQuintRunReturnsInvariantCounterexample(t *testing.T) {
	// Both runs use the same cache and otherwise identical options. The first
	// is the control: without the invariant the counter takes all four steps.
	t.Setenv(TraceCacheEnv, t.TempDir())
	q := Quint(t)
	opts := RunOptions{
		Main: "packages/envoy/modelreplay/testdata/counter.qnt",
		Seed: "0x1234", Traces: 1, Samples: 1, Steps: 4,
	}
	control := q.Run(t, opts)
	if len(control) != 1 || len(control[0].States) != 5 {
		t.Fatalf("unconstrained counter: want one trace with init and four steps, got %+v", control)
	}
	opts.Invariant = "count == 0"
	witness := q.Run(t, opts)
	if len(witness) != 1 || len(witness[0].States) != 2 {
		t.Fatalf("count == 0: want the two-state counterexample, got %+v", witness)
	}
	last := witness[0].States[1]
	if count, ok := last.Vars["count"].(*big.Int); last.Action != "step" || !ok || count.Sign() <= 0 {
		t.Fatalf("counterexample did not violate count == 0: %+v", last)
	}
}
