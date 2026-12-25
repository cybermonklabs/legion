package delivery

import (
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

const relayedCompletionsSeries = "envoy_dispatch_delivery_relayed_completions_total"

func relayedCompletionsCounted(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counted := map[string]int64{}
	for line := range strings.Lines(string(registry.Text(relayedCompletionsSeries))) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, value, ok := strings.Cut(line, " ")
		labels, named := strings.CutPrefix(series, relayedCompletionsSeries)
		count, err := strconv.ParseInt(value, 10, 64)
		if !ok || !named || err != nil {
			t.Fatalf("the registry wrote %q under %s, want one series and its count", line, relayedCompletionsSeries)
		}
		counted[labels] = count
	}
	return counted
}

// TestDeliveryRelayedCompletionAcceptedCountsOne (R3): the counter
// envoy_dispatch_delivery_relayed_completions_total, created from the process registry
// (NewRelayedCompletionsCounter) and given to the intake (WithRelayedCompletions) and to the
// reconcile (Reconcile.WithRelayedCompletions), counts 1 in its one series, with no label (the
// process serves its registry to callers with no Dispatch identity, so no repository is named there),
// for each step of acceptedRelaySteps whose own ordered run write stores a completion: attempt 2's
// completed envelope on the live intake and the owed completed envelope on the reconcile's replay.
// Each control step of R1 counts 0: attempt 2's in_progress envelope, a second handling of attempt
// 2's completed delivery after its run write committed, attempt 2's completion again in a new
// delivery, which the order refuses as equal to the ordered row, a stale completion of attempt 1, an
// earlier completion of attempt 2, a completed run of the deploy workflow and a second replay of run
// 9963's delivery, owed again after its run write committed.
func TestDeliveryRelayedCompletionAcceptedCountsOne(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	registry := metrics.New()
	counter := NewRelayedCompletionsCounter(registry)
	WithRelayedCompletions(counter)(tuningFor(t))
	rig.reconcile.WithRelayedCompletions(counter)
	const series = ""
	before := relayedCompletionsCounted(t, registry)
	rig.acceptedRelaySteps(func(step string, accepted *acceptedRelay) {
		t.Helper()
		after := relayedCompletionsCounted(t, registry)
		want := maps.Clone(before)
		if accepted != nil {
			want[series]++
		}
		if !maps.Equal(after, want) {
			t.Fatalf("after %s the series of %s are %v, want %v", step, relayedCompletionsSeries, after, want)
		}
		before = after
	})
	if total := before[series]; total != 2 {
		t.Fatalf("%s%s = %d after every step, want 2: the live completion and the replayed one", relayedCompletionsSeries, series, total)
	}
}
