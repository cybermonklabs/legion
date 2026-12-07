package mergebot_test

import (
	"math"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Check c-size of dispatch://INFRA-7964/artifact/verification-md. N is the largest group size at
// which a group passes at least half the time, N = floor(ln 0.5 / ln(1 - p)) from 2 to 50
// (R4, dispatch://INFRA-7964/spec, "Group size"): 50 at p = 0, 22 at 3%, 13 at 5% and 2 at 60%.
func TestMergeBotGroupSizeFollowsTheFailureRate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rate float64
		want int
	}{
		{"no group removed a pull request for its own failure", 0, 50},
		{"3% of grouped pull requests failed on their own", 0.03, 22},
		{"5% of grouped pull requests failed on their own", 0.05, 13},
		{"60% of grouped pull requests failed on their own", 0.6, 2},
		{"every grouped pull request failed on its own", 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := mergebot.GroupSize(row.rate, mergebot.RateSample); got != row.want {
				t.Fatalf("GroupSize(%v, %d) = %d, want %d", row.rate, mergebot.RateSample, got, row.want)
			}
		})
	}
}

// p is the share of left_own_failure among the last 100 pull-request heads that ended, and the
// size is 10 until 100 are measured (R4). The journal of ended heads is the bot's own record
// (Store.LastOutcomes), and a head that merged, or that left the queue for a failure that was
// not its own, counts in the hundred and not in p.
func TestMergeBotGroupSizeReadsTheLastHundredEndedHeads(t *testing.T) {
	t.Parallel()
	ninetyFive := landedOutcomes(95)
	for _, row := range []struct {
		name       string
		outcomes   []mergebot.Outcome
		wantRate   float64
		wantSample int
		wantSize   int
	}{
		{"the journal holds 5 own failures in 100", slices.Concat(ninetyFive,
			ownFailureOutcome(201, 1), ownFailureOutcome(202, 1), ownFailureOutcome(203, 1),
			ownFailureOutcome(204, 1), ownFailureOutcome(205, 1)), 0.05, 100, 13},
		{"the journal holds 99 ended heads", landedOutcomes(99), 0, 99, 10},
		{"the journal holds none", nil, 0, 0, 10},
		{"a head that left for another pull request's failure is no own failure", slices.Concat(landedOutcomes(99),
			[]mergebot.Outcome{{Repo: botRepo, Number: 300, Head: botHead(300), Kind: mergebot.OutcomeLeftOther, At: botPassAt}}),
			0, 100, 50},
		// One pull request held in 5 cumulative merge groups is one ended head, counted once:
		// counted five times, its three own failures in a hundred would read as seven and the
		// size would be 9 rather than 22.
		{"a head held in 5 cumulative merge groups counts once", slices.Concat(
			ownFailureOutcome(301, 5), ownFailureOutcome(302, 1), ownFailureOutcome(303, 1), landedOutcomes(97)),
			0.03, 100, 22},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rate, sample := mergebot.FailureRate(row.outcomes)
			if math.Abs(rate-row.wantRate) > 1e-9 || sample != row.wantSample {
				t.Fatalf("FailureRate = %v over %d heads, want %v over %d", rate, sample, row.wantRate, row.wantSample)
			}
			if got := mergebot.GroupSize(rate, sample); got != row.wantSize {
				t.Fatalf("GroupSize(%v, %d) = %d, want %d", rate, sample, got, row.wantSize)
			}
		})
	}
}

// The group the bot records holds the size rule's answer, the failure rate it read and how many
// ended heads it read it over, and it holds no more members than that size. Each ready pull
// request past it has a row of its own, beyond the group's size, beside its rank, and a pull
// request past it that is not ready keeps the code of the fact that keeps it out: the size leaves
// out only what readiness would have taken (check c-size's control of a group that drops a ready
// pull request past N with no row).
func TestMergeBotGroupSizeRecordsEachReadyPullRequestBeyondIt(t *testing.T) {
	t.Parallel()
	var prs []mergewindow.PullRequest
	for number := 1; number <= 12; number++ {
		prs = append(prs, readyPull(number, 1))
	}
	draft := readyPull(13, 1)
	draft.Draft = true
	in := botInput(append(prs, draft), landedOutcomes(50))
	g := mergebot.Build(in)
	if g.Size != 10 || g.Sample != 50 || g.FailureRate != 0 {
		t.Fatalf("the group records size %d, rate %v over %d heads, want 10 over 50 at rate 0", g.Size, g.FailureRate, g.Sample)
	}
	if want := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}; !slices.Equal(botMembers(g), want) {
		t.Fatalf("the group applies %v, want %v", botMembers(g), want)
	}
	want := []mergebot.LeftOut{
		{Number: 11, Rank: in.Snapshot.PullRequests[10].Rank, Reason: mergebot.LeftOutBeyondSize},
		{Number: 12, Rank: in.Snapshot.PullRequests[11].Rank, Reason: mergebot.LeftOutBeyondSize},
		{Number: 13, Rank: in.Snapshot.PullRequests[12].Rank, Reason: mergebot.LeftOutDraft},
	}
	if !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
	}
}
