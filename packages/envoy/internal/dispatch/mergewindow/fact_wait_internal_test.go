package mergewindow

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

func TestAHeadWaitsOnlyWhileEveryFactItLacksIsYoung(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0).UTC()
	lacks := func(facts ...string) PullRequestVerdict { return PullRequestVerdict{Kind: NotJudged, Unread: facts} }
	head := func(conclusion string, prs ...PullRequestVerdict) HeadVerdict {
		return HeadVerdict{Head: "h", Conclusion: conclusion, PullRequests: prs}
	}
	const old, young = "the checks of #1", "the reviews of #2"
	for _, row := range []struct {
		name     string
		head     HeadVerdict
		required []string
		waitsFor []string
		wake     time.Duration
	}{
		{name: "a fact missing for a minute", head: head("failure", lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a fact missing for the bound", head: head("failure", lacks(old))},
		{name: "one of two facts missing for the bound", head: head("failure", lacks(young, old))},
		{name: "one fact named by two pull requests of the head", head: head("failure", lacks(young), lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a hold beside a missing fact", head: head("failure", PullRequestVerdict{Kind: Held}, lacks(young))},
		{name: "a wait for a queue place beside a missing fact", head: head("failure", PullRequestVerdict{Kind: WaitsForCap}, lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a pass beside a missing fact", head: head("failure", PullRequestVerdict{Kind: Free}, lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a queued pull request at the head", head: head("success", PullRequestVerdict{Kind: Queued}, lacks(young))},
		{name: "no fact named", head: head("failure", lacks())},
		{name: "the window's check required", head: head("failure", lacks(young)), required: []string{"ci-ok", checknames.MergeWindowCheck}},
		{name: "the old name of the window's check required", head: head("failure", lacks(young)), required: []string{checknames.MergeOrderCheck}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := &Evaluator{}
			s := Snapshot{Repo: "o/r", RequiredChecks: row.required}
			e.waitForFacts(s, Evaluation{Heads: []HeadVerdict{head("failure", lacks(old))}}, start)
			now := start.Add(GitHubReadBound)
			v := Evaluation{Heads: []HeadVerdict{{Head: "other", Conclusion: "failure", PullRequests: []PullRequestVerdict{lacks(old)}}, row.head}}
			wake := e.waitForFacts(s, v, now)
			var want time.Time
			if row.wake > 0 {
				want = now.Add(row.wake)
			}
			if got := v.Heads[1].waitsFor; !slices.Equal(got, row.waitsFor) || !wake.Equal(want) {
				t.Errorf("the head waits for %q until %s, want %q until %s", got, wake, row.waitsFor, want)
			}
		})
	}

	t.Run("a fact read in between counts afresh, and each repository counts alone", func(t *testing.T) {
		t.Parallel()
		e := &Evaluator{}
		waits := func(repo string, at time.Duration, facts ...string) bool {
			v := Evaluation{Heads: []HeadVerdict{head("failure", lacks(facts...))}}
			e.waitForFacts(Snapshot{Repo: repo}, v, start.Add(at))
			return len(v.Heads[0].waitsFor) > 0
		}
		waits("o/r", 0, old)
		if !waits("o/other", 15*time.Minute, old) {
			t.Error("a fact missing in one repository aged the same fact of another")
		}
		waits("o/r", 10*time.Minute, young)
		if !waits("o/r", 16*time.Minute, old) {
			t.Error("a fact that was read at 10 minutes and missing again at 16 counts from the first time")
		}
		if waits("o/r", 31*time.Minute, old) {
			t.Error("a fact missing from 16 to 31 minutes still waits")
		}
	})
}
