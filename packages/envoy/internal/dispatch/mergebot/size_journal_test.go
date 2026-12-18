package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// GitHub's maximum is not a bot input. This read exists only in the fixture so a
// negative control can plant a forbidden read at the Bot.recordGroup boundary.
type maximumEntriesReads struct {
	*fakeReads
	maximum int
}

func (r maximumEntriesReads) MaximumEntries() int { return r.maximum }

func TestMergeBotGroupSizeStaysFourAcrossJournalFailuresAndGitHubCapacity(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, maximum := range []int{4, 50} {
		t.Run(fmt.Sprintf("GitHub_maximum_%d", maximum), func(t *testing.T) {
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			now := &clock{now: botPassAt}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s,
				GitHub: maximumEntriesReads{fakeReads: newFakeReads(t), maximum: maximum}, Now: now.Now,
				Results: func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			var prs []mergewindow.PullRequest
			for number := 1; number <= 7; number++ {
				prs = append(prs, readyPull(number, 1))
			}
			in := botInput(prs, 4)
			for _, failed := range []bool{false, true} {
				t.Run(fmt.Sprintf("failed_history_%t", failed), func(t *testing.T) {
					if failed {
						outcomes := make([]mergebot.Outcome, 100)
						for i := range outcomes {
							outcomes[i] = mergebot.Outcome{Repo: botRepo, Number: 1000 + i, Head: botHead(1000 + i), Kind: mergebot.OutcomeLeftOwnFailure, At: botPassAt.Add(-time.Hour), Test: "//pkg:test"}
						}
						if err := s.RecordOutcomes(t.Context(), outcomes); err != nil {
							t.Fatal(err)
						}
						if _, err := s.RecordGroup(t.Context(), mergebot.Group{Repo: botRepo, ID: uuid.Must(uuid.NewV7()), Judgement: storetest.Judgement(t, pool, botPassAt.Add(-time.Hour)), PassAt: botPassAt.Add(-time.Hour), BaseSHA: "failed-base", Size: 4, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1000, Head: botHead(1000)}}}); err != nil {
							t.Fatal(err)
						}
						if got, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-2*time.Hour), botPassAt); err != nil || len(got) != 100 {
							t.Fatalf("failed journal = %d outcomes, %v; want 100", len(got), err)
						}
						now.set(botPassAt.Add(time.Second))
						in.Snapshot.BaseSHA = "next-base"
					}
					deliverEvaluation(t, pool, bot, botRepo, in.Snapshot, in.Evaluation)
					bot.Step(t.Context())
					g, held, err := s.LastGroup(t.Context(), botRepo)
					if err != nil || !held {
						t.Fatalf("recorded group = %t, %v", held, err)
					}
					if g.Size != 4 || !slices.Equal(botMembers(g), []int{1, 2, 3, 4}) {
						t.Fatalf("group size=%d members=%v; want N=4 and [1 2 3 4]", g.Size, botMembers(g))
					}
					want := []mergebot.LeftOut{{Number: 5, Head: prs[4].Head, Rank: prs[4].Rank, Reason: mergebot.LeftOutBeyondSize}, {Number: 6, Head: prs[5].Head, Rank: prs[5].Rank, Reason: mergebot.LeftOutBeyondSize}, {Number: 7, Head: prs[6].Head, Rank: prs[6].Rank, Reason: mergebot.LeftOutBeyondSize}}
					if !leftOutEqual(g.LeftOut, want) {
						t.Fatalf("left out:\n%s\nwant:\n%s", leftOutText(g.LeftOut), leftOutText(want))
					}
				})
			}
		})
	}
}
