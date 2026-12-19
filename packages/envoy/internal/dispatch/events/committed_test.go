package events

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// committedCounts reads CommittedMetric off registry's exposition text, by type label.
func committedCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for line := range strings.SplitSeq(string(registry.Text(CommittedMetric)), "\n") {
		label, rest, found := strings.Cut(line, CommittedMetric+`{type="`)
		if !found || label != "" {
			continue
		}
		eventType, value, found := strings.Cut(rest, `"} `)
		if !found {
			t.Fatalf("the line %q", line)
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the line %q: %v", line, err)
		}
		counts[eventType] = count
	}
	return counts
}

// Each event type Dispatch writes - every type its contracts publish and the group change it writes
// for no reader outside the server - is counted under its own label when the broker is handed an
// event of it, and a type Dispatch does not write under other, so no type can add a series of its
// own that no release names. The rows come from the list the broker labels from (committedTypes),
// so this proves the label of a type the broker is handed, not that any writer hands it that type:
// that rests on each writer handing its committed events to the broker, which the writers' own
// tests read (api's TestCommittedEventCountsMatchTheEventsTable, delivery's
// TestGitHubAuthorityEventDuplicateAndLateEventsOnlyInvalidate).
func TestEveryEventTypeHasItsOwnLabel(t *testing.T) {
	t.Parallel()
	internal := []string{"access_group.changed"}
	for _, eventType := range append(append([]string{}, contracts.DispatchEventTypes...), internal...) {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			broker := NewBroker()
			broker.Count(registry)
			broker.Publish(time.Now(), model.Event{ID: 1, Type: eventType})
			if counts := committedCounts(t, registry); counts[eventType] != 1 || len(counts) != 1 {
				t.Fatalf("one committed %s counted %v, want 1 under its own type and nothing else", eventType, counts)
			}
		})
	}
	t.Run("a type Dispatch does not write", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		broker := NewBroker()
		broker.Count(registry)
		broker.Committed(time.Now(), model.Event{ID: 1, Type: "issue.renamed_by_a_later_release"})
		if counts := committedCounts(t, registry); counts[otherEventType] != 1 || len(counts) != 1 {
			t.Fatalf("one committed event of an unknown type counted %v, want 1 under %q alone", counts, otherEventType)
		}
	})
}
