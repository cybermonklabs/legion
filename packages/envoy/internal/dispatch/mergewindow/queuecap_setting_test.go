package mergewindow_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// The cap is a setting: a change of DISPATCH_MERGE_WINDOW_QUEUE_CAPS's value changes the verdicts
// at the next evaluation, with no change of code, and each repository keeps its own cap. Each
// evaluation takes its cap from the setting's own parsed value (ParseQueueCaps), through the
// evaluator's own step that loads a repository's snapshot and gives it its cap (PassSnapshot), never
// from a value handed to the snapshot.
func TestQueueCapSetting(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/gadgets"}
	// freed is the numbers of the ready pull requests the window frees in repo, its queue holding
	// one entry and three ready pull requests waiting, under the setting's value.
	freed := func(t *testing.T, value, repo string) []int {
		t.Helper()
		caps, err := mergewindow.ParseQueueCaps(value, repos)
		if err != nil {
			t.Fatalf("ParseQueueCaps(%q): %v", value, err)
		}
		e := &mergewindow.Evaluator{QueueCaps: caps, Load: func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
			s := window(append(queuedPulls(1), pull(10, issueRank(1, "ACME", "M")), pull(11, issueRank(2, "ACME", "M")), pull(12, issueRank(3, "ACME", "M")))...)
			s.Repo, s.Queue = repo, inQueue(1)
			return s, nil
		}}
		s, err := e.PassSnapshot(t.Context(), repo, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var numbers []int
		for _, a := range evaluate(s).Admissions {
			if a.Kind == mergewindow.Free {
				numbers = append(numbers, a.Number)
			}
		}
		return numbers
	}
	for _, step := range []struct {
		value            string
		widgets, gadgets []int
	}{
		{"acme/widgets=2,acme/gadgets=3", []int{10}, []int{10, 11}},
		{"acme/widgets=3,acme/gadgets=3", []int{10, 11}, []int{10, 11}},
		{" Acme/Widgets = 2 ", []int{10}, []int{10, 11, 12}},
		{"", []int{10, 11, 12}, []int{10, 11, 12}},
	} {
		if got := freed(t, step.value, "acme/widgets"); !slices.Equal(got, step.widgets) {
			t.Fatalf("under %q acme/widgets frees %v, want %v", step.value, got, step.widgets)
		}
		if got := freed(t, step.value, "acme/gadgets"); !slices.Equal(got, step.gadgets) {
			t.Fatalf("under %q acme/gadgets frees %v, want %v", step.value, got, step.gadgets)
		}
	}
}

// The setting's rules: comma-separated owner/name=<n>, each repository one the window serves,
// named once, as the repository list names it (trimmed and lowercased), and n a whole number of
// at least 1. Anything else is refused, naming the entry.
func TestParseQueueCaps(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/gadgets"}
	for _, row := range []struct {
		name, value string
		want        mergewindow.QueueCaps
		refusal     string
	}{
		{name: "unset", want: nil},
		{name: "blank", value: "  ", want: nil},
		{name: "one", value: "acme/widgets=6", want: mergewindow.QueueCaps{"acme/widgets": 6}},
		{name: "two, trimmed and lowercased", value: " Acme/Widgets = 6 , acme/gadgets=10", want: mergewindow.QueueCaps{"acme/widgets": 6, "acme/gadgets": 10}},
		{name: "a repository the window does not serve", value: "acme/other=6", refusal: `entry "acme/other=6": acme/other is not one of the merge window's repositories`},
		{name: "a repository named twice", value: "acme/widgets=6,ACME/widgets=7", refusal: `entry "ACME/widgets=7": acme/widgets is named twice`},
		{name: "a cap of zero", value: "acme/widgets=0", refusal: `entry "acme/widgets=0": the cap must be a whole number of at least 1`},
		{name: "a negative cap", value: "acme/widgets=-1", refusal: `entry "acme/widgets=-1": the cap must be a whole number of at least 1`},
		{name: "a cap that is no number", value: "acme/widgets=six", refusal: `entry "acme/widgets=six": the cap must be a whole number of at least 1`},
		{name: "no cap", value: "acme/widgets", refusal: `entry "acme/widgets": want owner/name=<cap>`},
		{name: "an empty entry", value: "acme/widgets=6,", refusal: `entry "": want owner/name=<cap>`},
		{name: "two caps", value: "acme/widgets=6=7", refusal: `entry "acme/widgets=6=7": the cap must be a whole number of at least 1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := mergewindow.ParseQueueCaps(row.value, repos)
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("ParseQueueCaps(%q) = %v, %v; want the refusal %q", row.value, got, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(got, row.want) {
				t.Fatalf("ParseQueueCaps(%q) = %v, %v; want %v", row.value, got, err, row.want)
			}
		})
	}
}
