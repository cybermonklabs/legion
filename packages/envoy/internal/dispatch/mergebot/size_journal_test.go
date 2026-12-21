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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// GitHub's maximum is not a bot input. This read exists only in the fixture so a
// negative control can plant a forbidden read at the Bot.recordGroup boundary.
type maximumEntriesReads struct {
	*fakeReads
	maximum int
}

func (r maximumEntriesReads) MaximumEntries() int { return r.maximum }

// Through the store and the bot, a group holds the first N ready heads before and after a journal
// of 100 failed heads, while GitHub's maximum is 4 or 50: with N = 8, eleven ready heads make a
// group of 8; with N = 12, thirteen make a group of 12. A size read from GitHub's maximum, a size
// fixed at 4 or 10, and a size that follows the failure rate each fail a case.
func TestMergeBotGroupSizeStaysNAcrossJournalFailuresAndGitHubCapacity(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		n, heads, maximum int
	}{
		{8, 11, 4},
		{8, 11, 50},
		{12, 13, 50},
	} {
		t.Run(fmt.Sprintf("N_%d_GitHub_maximum_%d", row.n, row.maximum), func(t *testing.T) {
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			now := &clock{now: botPassAt}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: row.n}, Store: s,
				GitHub: maximumEntriesReads{fakeReads: newFakeReads(t), maximum: row.maximum}, Now: now.Now,
				Results: func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			prs := readyPulls(row.heads)
			in := botInput(prs, row.n)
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
						if _, err := s.RecordGroup(t.Context(), mergebot.Group{Repo: botRepo, ID: uuid.Must(uuid.NewV7()), Judgement: storetest.Judgement(t, pool, botPassAt.Add(-time.Hour)), PassAt: botPassAt.Add(-time.Hour), BaseSHA: "failed-base", Size: row.n, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1000, Head: botHead(1000)}}}); err != nil {
							t.Fatal(err)
						}
						if got, err := s.OutcomesBetween(t.Context(), botRepo, botPassAt.Add(-2*time.Hour), botPassAt); err != nil || len(got) != 100 {
							t.Fatalf("failed journal = %d outcomes, %v; want 100", len(got), err)
						}
						now.set(botPassAt.Add(time.Second))
						in.Snapshot.BaseSHA = "next-base"
						for i := range in.Snapshot.PullRequests {
							in.Snapshot.PullRequests[i].GitHubReadiness.Base = in.Snapshot.BaseSHA
						}
					}
					deliverEvaluation(t, pool, bot, botRepo, in.Snapshot, in.Evaluation)
					bot.Step(t.Context())
					g, held, err := s.LastGroup(t.Context(), botRepo)
					if err != nil || !held {
						t.Fatalf("recorded group = %t, %v", held, err)
					}
					want := make([]int, row.n)
					for i := range want {
						want[i] = i + 1
					}
					if g.Size != row.n || g.BaseSHA != in.Snapshot.BaseSHA || !slices.Equal(botMembers(g), want) {
						t.Fatalf("group size=%d base=%s members=%v; want N=%d on %s and %v", g.Size, g.BaseSHA, botMembers(g), row.n, in.Snapshot.BaseSHA, want)
					}
					if rows := beyondSize(prs, row.n); !leftOutEqual(g.LeftOut, rows) {
						t.Fatalf("left out:\n%s\nwant:\n%s", leftOutText(g.LeftOut), leftOutText(rows))
					}
				})
			}
		})
	}
}
