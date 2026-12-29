package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// maximumEntriesReads is GitHub with a merge_queue rule whose maximum entries to merge is
// maximum. It counts each read of that parameter, which the bot never makes (spec R4).
type maximumEntriesReads struct {
	*fakeReads
	maximum int
	reads   *atomic.Int64
}

func (r maximumEntriesReads) MaximumEntries() int {
	r.reads.Add(1)
	return r.maximum
}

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
			queue := maximumEntriesReads{fakeReads: newFakeReads(t), maximum: row.maximum, reads: &atomic.Int64{}}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: row.n}, Store: s,
				GitHub: queue, Now: now.Now,
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			prs := readyPulls(row.heads)
			in := botInput(prs, row.n)
			in.Snapshot.Rules = mergewindow.BranchRules{Read: true, MergeQueue: true}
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
					if reads := queue.reads.Load(); reads != 0 {
						t.Fatalf("the bot read the merge_queue rule's maximum entries to merge %d times; want no read of a queue parameter", reads)
					}
				})
			}
		})
	}
}
