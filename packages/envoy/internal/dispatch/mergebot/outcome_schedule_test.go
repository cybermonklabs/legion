package mergebot_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTwoBotsClaimOneOutcomeStepPerIntervalUsingDatabaseTime(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	now := &clock{now: botPassAt}
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Minute), group("g", 1, 1))
	newBot := func() *mergebot.Bot {
		return &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: now.Now}
	}
	a, b := newBot(), newBot()
	evaluate(t, pool, a)
	evaluate(t, pool, b)
	for n := range 5 {
		now.set(botPassAt.Add(time.Duration(n) * 5 * time.Second))
		for _, bot := range []*mergebot.Bot{a, b} {
			bot.OnPass(t.Context(), botRepo)
			bot.Step(t.Context())
		}
	}
	count := func() int {
		n := 0
		for _, read := range gh.reads() {
			if read == "runs g" {
				n++
			}
		}
		return n
	}
	if got := count(); got != 1 {
		t.Fatalf("two pods repeated the outcome read within one interval: %d; want 1", got)
	}
	// A pod clock far ahead cannot expire the database's claim.
	now.set(botPassAt.Add(48 * time.Hour))
	for _, bot := range []*mergebot.Bot{b, a} {
		bot.OnPass(t.Context(), botRepo)
		bot.Step(t.Context())
	}
	if got := count(); got != 1 {
		t.Fatalf("pod clocks expired the database claim: %d reads; want 1", got)
	}
	// Age the claim in the database, then let a clock-behind pod take the next step.
	expireOutcomeClaim(t, pool)
	now.set(botPassAt.Add(-48 * time.Hour))
	for _, bot := range []*mergebot.Bot{b, a} {
		bot.OnPass(t.Context(), botRepo)
		bot.Step(t.Context())
	}
	if got := count(); got != 2 {
		t.Fatalf("the expired claim made %d total outcome reads; want 2", got)
	}
}

func TestIssueResultReadsCarryTheMergeBotCaller(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	caller := "not called"
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: newFakeReads(t), Now: func() time.Time { return botPassAt }, Results: func(ctx context.Context, _, _, _, _ string, _ int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
		caller = githubrate.CallerOf(ctx)
		return mergebot.IssueResults{Read: true}, nil
	}}
	input := botInput([]mergewindow.PullRequest{readyPull(1, 1)}, 4)
	deliverEvaluation(t, pool, bot, botRepo, input.Snapshot, input.Evaluation)
	bot.Step(t.Context())
	group, held, err := s.LastGroup(t.Context(), botRepo)
	if err != nil || !held || !slices.Equal(botMembers(group), []int{1}) {
		t.Fatalf("control did not read and admit the issue: %+v, %t, %v", group, held, err)
	}
	if caller != "merge_bot" {
		t.Fatalf("issue-result reads were attributed to %q; want merge_bot", caller)
	}
}

// expireOutcomeClaim models an elapsed interval without sleeping or bypassing
// the production claim. The next step must still acquire it using database time.
func expireOutcomeClaim(t *testing.T, pool *store.Pool) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update merge_bot_outcome_claims
		set claimed_at = now() - $2::bigint * interval '1 microsecond' where repo = $1`,
		botRepo, mergebot.OutcomeInterval.Microseconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the observed outcome claim: rows=%d error=%v", tag.RowsAffected(), err)
	}
}
