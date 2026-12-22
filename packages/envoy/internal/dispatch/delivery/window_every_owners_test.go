package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// everyVerdict is #n's verdict in the snapshot a repository whose merge bot is on judges
// (LoadEveryWindowSnapshot), under the bot's head rule.
func everyVerdict(t *testing.T, r *WindowReconcile, n int) mergewindow.PullRequestVerdict {
	t.Helper()
	s, err := windowAttributor().LoadEveryWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.BotHeadChecks = true
	for _, head := range mergewindow.Evaluate(s, nil).Heads {
		for _, p := range head.PullRequests {
			if p.Number == n {
				return p
			}
		}
	}
	t.Fatalf("no verdict for #%d", n)
	return mergewindow.PullRequestVerdict{}
}

// A pull request that lands on a trunk other than the default branch holds no pull request that
// lands on the default branch, so its unread code owners leave such a pull request judged. #7 lands
// on main, approved, its files read. #8 targets release outside a stack, so a complete pass never
// reads its files: only the every-pull-request snapshot sees it, through unapproved #9, whose stack
// says it lands on main through branch-8. Fails where an unread pull request holds others whatever
// its trunk: #7 is Not judged on the code owners of #8.
func TestAnUnreadPullRequestOnAnotherTrunkHoldsNothingOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 9, 0)
	r.ci = windowPerHeadCI{clock: r.clock.(*clocktest.Fake)}
	g.files[7] = []any{file("README.md", "")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`update pull_request_heads set checked_at = clock_timestamp() where number = 7`,
		`update pull_request_heads set base_ref = case number when 8 then 'release' else 'branch-8' end where number in (8, 9)`,
		`update pull_request_window_facts set stack_head = 'head-8', stack_base = 'release', stack_number = null, stack_base_ref = null where number = 8`,
		`update pull_request_window_facts set stack_head = 'head-9', stack_base = 'branch-8', stack_number = 33, stack_base_ref = 'main' where number = 9`,
		`delete from pull_request_reviews where number = 9`,
		`delete from pull_request_window_files where number in (8, 9)`,
	} {
		if _, err := r.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, picked, err := r.passFileHeads(t.Context(), "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(picked, func(h PullRequestHead) bool { return h.Number == 8 }) {
		t.Fatalf("a complete pass would read #8's files (%v); the case needs a layer only the every-pull-request snapshot sees", picked)
	}
	v := everyVerdict(t, r, 7)
	if v.Kind == mergewindow.NotJudged && slices.Contains(v.Unread, "the code owners of #8") {
		t.Fatalf("#7, its files read, is Not judged on %v: #8 lands on release and holds nothing on main", v.Unread)
	}
}
