package mergewindow_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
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
			s := capped(0, inQueue(1), append(queuedPulls(1), pull(10, issueAt("ACME", 25)), pull(11, issueAt("ACME", 35)), pull(12, issueAt("ACME", 45)))...)
			s.Repo = repo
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

// The configured cap applies only while the required checks name the window's own check.
// Each pass reuses the previous snapshot, so dropping that requirement must also clear its cap.
func TestQueueCapRequiresTheWindowCheck(t *testing.T) {
	t.Parallel()
	s := window()
	s.QueueCap = 3
	e := &mergewindow.Evaluator{QueueCaps: mergewindow.QueueCaps{s.Repo: 3}, Load: func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
		return s, nil
	}}
	for _, row := range []struct {
		name     string
		required []string
		queued   []int
		cap      int
		kind     mergewindow.VerdictKind
	}{
		{name: "no required checks at the boundary", queued: []int{1, 2, 3}, kind: mergewindow.Free},
		{name: "an unrelated required check", required: []string{"ci-ok"}, queued: []int{1, 2, 3}, kind: mergewindow.Free},
		{name: "similar names are not the window check", required: []string{"Merge-window", "merge-window-extra"}, queued: []int{1, 2, 3}, kind: mergewindow.Free},
		{name: "the exact check among other requirements holds the fourth PR", required: []string{"ci-ok", checknames.MergeWindowCheck, "pr-title"}, queued: []int{1, 2, 3}, cap: 3, kind: mergewindow.WaitsForCap},
		{name: "removing the requirement clears the previous cap", required: []string{"ci-ok"}, queued: []int{1, 2, 3}, kind: mergewindow.Free},
		{name: "requiring it again restores the cap", required: []string{"ci-ok", checknames.MergeWindowCheck}, queued: []int{1, 2, 3}, cap: 3, kind: mergewindow.WaitsForCap},
		{name: "without the check an over-cap queue frees every ready PR", queued: []int{1, 2, 3, 6}, kind: mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			s.RequiredChecks, s.Queue = row.required, inQueue(row.queued...)
			s.PullRequests = queuedPulls(row.queued...)
			s.Producer = mergewindow.AdmissionProducer{App: 1, Check: checknames.MergeWindowCheck}
			for i := range s.PullRequests {
				s.PullRequests[i].GitHubReadiness.Rules.Required = row.required
			}
			for _, n := range []int{4, 5} {
				s.PullRequests = append(s.PullRequests, pull(n, issueAt("ACME", 40), func(p *mergewindow.PullRequest) {
					o := p.GitHubReadiness
					o.Rules.Required = row.required
					o.Rules.Checks.CheckApps[checknames.MergeWindowCheck] = []int64{s.Producer.App}
					for i, name := range []string{"pr-title", "Merge-window", "merge-window-extra"} {
						o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
							Name: name, App: 9, Run: int64(i + 2), State: "COMPLETED", Conclusion: "SUCCESS",
						})
					}
				}))
			}
			var err error
			s, err = e.PassSnapshot(t.Context(), s.Repo, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			verdicts := evaluate(s).Heads
			for _, n := range []int{4, 5} {
				requireKind(t, verdicts, n, row.kind, "")
			}
			if s.QueueCap != row.cap {
				t.Fatalf("the pass has cap %d, want %d", s.QueueCap, row.cap)
			}
		})
	}
}

// Disabling the cap changes no other rule: a higher-ranked ready head still holds a conflicting
// head, and a pull request whose checks are unread gets no success.
func TestQueueCapWithoutRequiredCheckKeepsOtherHolds(t *testing.T) {
	t.Parallel()
	s := window(append(queuedPulls(1, 2, 3, 4),
		pull(50, issueAt("ACME", 50)), pull(51, issueAt("ACME", 41)),
		pull(52, noIssue, unreadChecks))...)
	s.Queue = inQueue(1, 2, 3, 4)
	e := &mergewindow.Evaluator{QueueCaps: mergewindow.QueueCaps{s.Repo: 3}, Load: func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
		return s, nil
	}}
	s, err := e.PassSnapshot(t.Context(), s.Repo, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	verdicts := evaluate(s, edge{headOf(50), headOf(51)}).Heads
	requireKind(t, verdicts, 50, mergewindow.Held, "Held by #51", 51)
	requireKind(t, verdicts, 51, mergewindow.Free, freeTitle(51))
	requireKind(t, verdicts, 52, mergewindow.NotJudged, "Not judged: #52 waits for its required checks")
}
