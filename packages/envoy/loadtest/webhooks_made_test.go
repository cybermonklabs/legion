package main

import (
	"math"
	"strings"
	"testing"
)

func TestAMadeLoadSendsEachLaneAtItsOwnRate(t *testing.T) {
	t.Parallel()
	rates, err := readWebhookRates("")
	if err != nil {
		t.Fatal(err)
	}
	plan, replicas, err := madeWebhooks{heads: 3, ci: 108, other: 2}.load(rates, "day")
	if err != nil {
		t.Fatal(err)
	}
	if len(replicas) != 1 || len(replicas[0]) != 3 {
		t.Errorf("the load names %d replicas, want one of 3 heads", len(replicas))
	}
	sums := map[bool]float64{}
	for _, s := range plan.sent {
		sums[webhookCILane[s.event]] += s.perSecond
	}
	if math.Abs(sums[true]-108) > 1e-6 || math.Abs(sums[false]-2) > 1e-6 || math.Abs(plan.total-110) > 1e-6 {
		t.Errorf("the lanes send %v of %g a second, want 108 for CI and 2 beside it", sums, plan.total)
	}
	if only, _, err := (madeWebhooks{heads: 3, ci: 5}).load(rates, "day"); err != nil || len(only.sent) == 0 || math.Abs(only.total-5) > 1e-6 {
		t.Errorf("a load of the CI lane alone gave %d kinds at %g a second and %v", len(only.sent), only.total, err)
	}
}

func TestAMadeLoadTakesNothingOfACopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		made  madeWebhooks
		given map[string]bool
		names string
	}{
		{madeWebhooks{heads: 3, ci: 1}, nil, ""},
		{madeWebhooks{heads: 3, ci: 1}, map[string]bool{"-mix": true, "-copy": false}, "-mix"},
		{madeWebhooks{heads: 3}, nil, "-ci-rate"},
		{madeWebhooks{ci: 1}, nil, "-made-heads"},
		{madeWebhooks{heads: 3, ci: math.NaN()}, nil, "-ci-rate"},
	} {
		err := tc.made.check(tc.given)
		if (err != nil) != (tc.names != "") || (err != nil && !strings.Contains(err.Error(), tc.names)) {
			t.Errorf("%+v beside %v gave %v, want an error that names %q", tc.made, tc.given, err, tc.names)
		}
	}
}
