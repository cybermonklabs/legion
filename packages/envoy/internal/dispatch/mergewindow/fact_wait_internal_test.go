package mergewindow

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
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
		{name: "a fact missing for a minute", head: head("action_required", lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a fact missing for the bound", head: head("action_required", lacks(old))},
		{name: "one of two facts missing for the bound", head: head("action_required", lacks(young, old))},
		{name: "one fact named by two pull requests of the head", head: head("action_required", lacks(young), lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a hold beside a missing fact", head: head("failure", PullRequestVerdict{Kind: Held}, lacks(young))},
		{name: "a hold known beside an unanswered question", head: head("failure", PullRequestVerdict{Kind: NotJudged, Unread: []string{young}, confirmed: []Holder{{Number: 3}}})},
		{name: "a wait for a queue place beside a missing fact", head: head("failure", PullRequestVerdict{Kind: WaitsForCap}, lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a pass beside a missing fact", head: head("action_required", PullRequestVerdict{Kind: Free}, lacks(young)), waitsFor: []string{young}, wake: 15 * time.Minute},
		{name: "a queued pull request at the head", head: head("success", PullRequestVerdict{Kind: Queued}, lacks(young))},
		{name: "no fact named", head: head("action_required", lacks())},
		{name: "the window's check required", head: head("action_required", lacks(young)), required: []string{"ci-ok", checknames.MergeWindowCheck}},
		{name: "the old name of the window's check required", head: head("action_required", lacks(young)), required: []string{checknames.MergeOrderCheck}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := Snapshot{Repo: "o/r", RequiredChecks: row.required}
			now := start.Add(GitHubReadBound)
			v := Evaluation{Heads: []HeadVerdict{{Head: "other", Conclusion: "action_required", PullRequests: []PullRequestVerdict{lacks(old)}}, row.head}}
			wake := v.waitForFacts(s, missingSince(s, v, map[string]time.Time{old: start}, now), now, GitHubReadBound)
			var want time.Time
			if row.wake > 0 {
				want = now.Add(row.wake)
			}
			if got := v.Heads[1].waitsFor; !slices.Equal(got, row.waitsFor) || !wake.Equal(want) {
				t.Errorf("the head waits for %q until %s, want %q until %s", got, wake, row.waitsFor, want)
			}
		})
	}
}

func TestAFactIsMissingFromTheFirstJudgementOfAnUnbrokenRun(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0).UTC()
	const checks, reviews, owners, bot = "the checks of #1", "the reviews of #2", "changed files or CODEOWNERS data for #3", "the merge bot's groups"
	lacking := func(facts ...string) Evaluation {
		return Evaluation{Heads: []HeadVerdict{{Head: "h", Conclusion: "action_required", PullRequests: []PullRequestVerdict{{Kind: NotJudged, Unread: facts}}}}}
	}
	at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
	prior := map[string]time.Time{checks: at(0), reviews: at(4)}
	for _, row := range []struct {
		name string
		s    Snapshot
		v    Evaluation
		want map[string]time.Time
	}{
		{"still missing", Snapshot{}, lacking(checks, reviews), prior},
		{"one read since", Snapshot{}, lacking(checks), map[string]time.Time{checks: at(0)}},
		{"one new", Snapshot{}, lacking(checks, bot), map[string]time.Time{checks: at(0), bot: at(10)}},
		{"every fact read", Snapshot{}, lacking(), map[string]time.Time{}},
		{"the bot's facts unread, which hides the others", Snapshot{Bot: &BotFacts{Unread: bot}}, lacking(bot), map[string]time.Time{checks: at(0), reviews: at(4), bot: at(10)}},
		{"the repository unread, which hides the others", Snapshot{Unread: bot}, lacking(bot), map[string]time.Time{checks: at(0), reviews: at(4), bot: at(10)}},
		{"the bot's facts unread, beside facts a verdict still names", Snapshot{Bot: &BotFacts{Unread: bot}}, lacking(checks, owners),
			map[string]time.Time{checks: at(0), reviews: at(4), bot: at(10), owners: at(10)}},
		{"the repository given way, with the bot's facts unread too", Snapshot{Unread: "GitHub", GiveWay: true, Bot: &BotFacts{Unread: bot}}, lacking("GitHub", owners),
			map[string]time.Time{checks: at(0), reviews: at(4), "GitHub": at(10), bot: at(10)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := missingSince(row.s, row.v, prior, at(10)); !maps.EqualFunc(got, row.want, time.Time.Equal) {
				t.Errorf("missing since %v, want %v", got, row.want)
			}
		})
	}
}
