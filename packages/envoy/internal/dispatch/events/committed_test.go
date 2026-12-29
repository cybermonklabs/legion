package events

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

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

// A type Dispatch writes is counted under its own label when the broker is handed an event of it,
// and a type Dispatch does not write under other, so no type can add a series of its own that no
// release names. Whether each writer hands its committed events to the broker is the writers' own
// tests' (api's TestCommittedEventCountsMatchTheEventsTable, delivery's
// TestGitHubAuthorityEventDuplicateAndLateEventsOnlyInvalidate).
func TestACommittedEventCountsUnderItsTypeOrOther(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, eventType, label string
	}{
		{"a type Dispatch writes", "issue.created", "issue.created"},
		{"a stored target reconciliation", "workflow.task.dependency_changed", "workflow.task.dependency_changed"},
		{"a type Dispatch does not write", "issue.renamed_by_a_later_release", otherEventType},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			broker := NewBroker()
			broker.Count(registry)
			broker.Committed(model.Event{ID: 1, Type: row.eventType})
			if counts := committedCounts(t, registry); counts[row.label] != 1 || len(counts) != 1 {
				t.Fatalf("one committed %s counted %v, want 1 under %q alone", row.eventType, counts, row.label)
			}
		})
	}
}
