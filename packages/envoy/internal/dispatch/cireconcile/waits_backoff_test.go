package cireconcile

import (
	"slices"
	"testing"
	"time"
)

func TestTheVerifyAndUnrecordedRetriesKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		waits   func(attempt int) time.Duration
		want    []time.Duration
		meaning string
	}{
		{
			name:    "a failed verify read",
			waits:   verifyBackoff.Ceiling,
			want:    []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 8 * time.Minute},
			meaning: "the verify loop's waits after failed answers in a row",
		},
		{
			name:  "a read that left no record",
			waits: unrecordedBackoff.Ceiling,
			want: []time.Duration{
				10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute,
				320 * time.Minute, 6 * time.Hour, 6 * time.Hour,
			},
			meaning: "the pass's waits after reads in a row that left no record carrying the head",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got []time.Duration
			for attempt := 1; len(got) < len(row.want); attempt++ {
				got = append(got, row.waits(attempt))
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("%s = %v, want %v", row.meaning, got, row.want)
			}
		})
	}
}

func TestWorkflowListingFailuresKeepTheirGrowingWaitBesideEitherListener(t *testing.T) {
	t.Parallel()
	head := unreadHead{repo: "Acme/Widgets", number: 7, sha: headSHA}
	for _, marks := range []bool{false, true} {
		r := &Reconciler{}
		now := harnessStart
		for attempt, delay := range []time.Duration{
			10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute,
			160 * time.Minute, 320 * time.Minute, 6 * time.Hour, 6 * time.Hour,
		} {
			r.headWorkflowFailed(head, now)
			if held := r.waitingHeads(now.Add(delay-time.Second), marks); len(held.waitSHAs) != 1 {
				t.Fatalf("marks=%t attempt %d admits a retry before %s: %+v", marks, attempt+1, delay, held)
			}
			now = now.Add(delay + time.Second)
			if held := r.waitingHeads(now, marks); len(held.waitSHAs) != 0 {
				t.Fatalf("marks=%t attempt %d holds a retry past %s: %+v", marks, attempt+1, delay, held)
			}
			if r.headWaits[head.key()].workflowFailures != attempt+1 {
				t.Fatalf("marks=%t attempt %d forgot the failure history at its retry deadline", marks, attempt+1)
			}
		}
	}
}
