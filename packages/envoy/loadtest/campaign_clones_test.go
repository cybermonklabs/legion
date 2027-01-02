package main

import (
	"testing"
	"time"
)

func TestCampaignClonesOneRunOfACopyAtATime(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.cloneTakes = 5 * time.Minute
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	if tc.cluster.peak < 2 {
		t.Errorf("at most %d runs were under way at once; want the runs beside each other once each is cloned", tc.cluster.peak)
	}
}
