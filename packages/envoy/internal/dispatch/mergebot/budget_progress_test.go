package mergebot_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A judgement of six ready pull requests needs six results reads, and the bot's GitHub budget lets
// two through at each step. Each held step keeps the reads it made, so the third step records the
// group of all six, after six reads in all: no read is made twice, and no group is recorded on
// reads the budget held.
func TestAStepTheBudgetHoldsKeepsItsReadsAndTheNextOneRecordsTheGroup(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	var mu sync.Mutex
	left, reads := 0, map[int]int{}
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 8}, Store: s,
		GitHub: newFakeReads(t), Now: (&clock{now: botPassAt}).Now,
		Results: func(_ context.Context, _, _, _, _ string, number int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
			mu.Lock()
			defer mu.Unlock()
			if left == 0 {
				return mergebot.IssueResults{}, &githubapp.CallerBudgetError{Caller: mergebot.GitHubCaller, Scope: "installation:1"}
			}
			left--
			reads[number]++
			return mergebot.IssueResults{Read: true}, nil
		}}
	var prs []mergewindow.PullRequest
	for number := 1; number <= 6; number++ {
		prs = append(prs, readyPull(number, 1))
	}
	input := botInput(prs, 8)
	deliverEvaluation(t, pool, bot, botRepo, input.Snapshot, input.Evaluation)
	steps := 0
	for steps < 6 {
		mu.Lock()
		left = 2
		mu.Unlock()
		bot.OnPass(t.Context(), botRepo)
		bot.Step(t.Context())
		steps++
		if _, held, err := s.LastGroup(t.Context(), botRepo); err != nil || held {
			break
		}
	}
	group, held, err := s.LastGroup(t.Context(), botRepo)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || !held || !slices.Equal(botMembers(group), []int{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("after %d steps the recorded group is %+v (recorded: %t, %v); want all six members", steps, botMembers(group), held, err)
	}
	for number := 1; number <= 6; number++ {
		if reads[number] != 1 {
			t.Fatalf("after %d steps the results of #%d were read %d times; want once each, %v", steps, number, reads[number], reads)
		}
	}
	if steps != 3 {
		t.Fatalf("the group was recorded at step %d; want the third, at two reads a step", steps)
	}
}
