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
			if held := r.waitingHeads(now.Add(delay-time.Second), marks, nil); len(held.waitSHAs) != 1 {
				t.Fatalf("marks=%t attempt %d admits a retry before %s: %+v", marks, attempt+1, delay, held)
			}
			now = now.Add(delay + time.Second)
			if held := r.waitingHeads(now, marks, nil); len(held.waitSHAs) != 0 {
				t.Fatalf("marks=%t attempt %d holds a retry past %s: %+v", marks, attempt+1, delay, held)
			}
			if r.headWaits[head.key()].workflowFailures != attempt+1 {
				t.Fatalf("marks=%t attempt %d forgot the failure history at its retry deadline", marks, attempt+1)
			}
		}
	}
}

func TestAWorkflowListingFailureOutlivesARoundLongerThanAnHourBesideTheOlderListener(t *testing.T) {
	t.Parallel()
	head := unreadHead{repo: "Acme/Widgets", number: 7, sha: headSHA}
	r := &Reconciler{}
	r.headWorkflowFailed(head, harnessStart)
	turn := harnessStart.Add(75 * time.Minute)
	if turns := r.waitingHeads(turn, false, nil); len(turns.readTimes) != 1 || !turns.readTimes[0].Equal(harnessStart) {
		t.Fatalf("a head whose workflow listing failed 75 minutes ago lost its place in the older listener's round: %+v", turns)
	}
	r.headWorkflowFailed(head, turn)
	if held := r.waitingHeads(turn.Add(20*time.Minute-time.Second), false, nil); len(held.waitSHAs) != 1 {
		t.Fatalf("the second failed listing, 75 minutes after the first, waits less than 20 minutes: %+v", held)
	}
	if turns := r.waitingHeads(turn.Add(UnrecordedRetryMax), false, nil); len(turns.readTimes) != 1 || r.headWaits[head.key()].workflowFailures != 2 {
		t.Fatalf("a short workflow wait lost its history at the 6-hour round floor: %+v %+v", turns, r.headWaits)
	}
	if stale := r.waitingHeads(turn.Add(UnrecordedRetryMax+time.Second), false, nil); len(stale.readTimes) != 0 || len(r.headWaits) != 0 {
		t.Fatalf("a head past both the 6-hour round floor and verifyForget was not forgotten: %+v %+v", stale, r.headWaits)
	}

	capped := &Reconciler{}
	now := harnessStart
	for range 7 {
		capped.headWorkflowFailed(head, now)
		now = now.Add(time.Minute)
	}
	lastFail := now.Add(-time.Minute)
	if turns := capped.waitingHeads(lastFail.Add(UnrecordedRetryMax+30*time.Minute), false, nil); len(turns.readTimes) != 1 || capped.headWaits[head.key()].workflowFailures != 7 {
		t.Fatalf("a capped 6-hour workflow wait lost its history within verifyForget after due: %+v %+v", turns, capped.headWaits)
	}
	if stale := capped.waitingHeads(lastFail.Add(UnrecordedRetryMax+verifyForget+time.Second), false, nil); len(stale.readTimes) != 0 || len(capped.headWaits) != 0 {
		t.Fatalf("a capped 6-hour workflow wait was not forgotten past due+verifyForget: %+v %+v", stale, capped.headWaits)
	}
}
