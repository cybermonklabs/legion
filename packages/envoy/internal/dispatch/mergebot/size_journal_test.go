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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// GitHub's maximum is not a bot input. This read exists only in the fixture so a
// negative control can plant a forbidden read at the Bot.recordGroup boundary.
type maximumEntriesReads struct {
	*fakeReads
	maximum int
}

func (r maximumEntriesReads) MaximumEntries() int { return r.maximum }

// recordQueueSettings records repo's merge_queue rule as the merge window's complete read of its
// rules records it (delivery.WindowReconcile), each setting 0 for one that read did not record.
func recordQueueSettings(t *testing.T, pool *store.Pool, repo string, settings mergebot.QueueSettings) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, max_entries_to_build, max_entries_to_merge)
		values ($1, 'main', 'base', '{}', now(), nullif($2::int, 0), nullif($3::int, 0))
		on conflict (repo) do update set max_entries_to_build = excluded.max_entries_to_build, max_entries_to_merge = excluded.max_entries_to_merge`,
		repo, settings.Build, settings.Merge); err != nil {
		t.Fatal(err)
	}
}

// With N = 8, eleven ready heads make a group of 8, before and after a journal of 100 failed
// heads, while GitHub's maximum is 4 or 50 and the window recorded 50 entries to build and 50 to
// merge; at 5 to build and 10 to merge, as the window recorded them, the same heads make a group
// of 5; with no merge_queue rule recorded, none. A size read from GitHub's maximum, a size of 4 or
// 10, a size that follows the failure rate, and a bot that reads no queue setting of the window's
// each fail a case.
func TestMergeBotGroupSizeStaysEightAcrossJournalFailuresAndGitHubCapacity(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name     string
		maximum  int
		settings mergebot.QueueSettings
		room     int
	}{
		{"GitHub maximum 4 at 50 and 50", 4, botQueueSettings, 8},
		{"GitHub maximum 50 at 50 and 50", 50, botQueueSettings, 8},
		{"GitHub maximum 50 at 5 and 10", 50, mergebot.QueueSettings{Build: 5, Merge: 10}, 5},
		{"GitHub maximum 50 with no merge_queue rule", 50, mergebot.QueueSettings{}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			now := &clock{now: botPassAt}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 8}, Store: s,
				GitHub: maximumEntriesReads{fakeReads: newFakeReads(t), maximum: row.maximum}, Now: now.Now,
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			recordQueueSettings(t, pool, botRepo, row.settings)
			prs := readyPulls(11)
			in := botInput(prs, 8)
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
						if _, err := s.RecordGroup(t.Context(), mergebot.Group{Repo: botRepo, ID: uuid.Must(uuid.NewV7()), Judgement: storetest.Judgement(t, pool, botPassAt.Add(-time.Hour)), PassAt: botPassAt.Add(-time.Hour), BaseSHA: "failed-base", Size: 8, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1000, Head: botHead(1000)}}}); err != nil {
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
					want := make([]int, row.room)
					for i := range want {
						want[i] = i + 1
					}
					if g.Size != 8 || g.BaseSHA != in.Snapshot.BaseSHA || !slices.Equal(botMembers(g), want) {
						t.Fatalf("group size=%d base=%s members=%v; want N=8 on %s and %v", g.Size, g.BaseSHA, botMembers(g), in.Snapshot.BaseSHA, want)
					}
					rows := leftOutPast(prs, row.room, mergebot.LeftOutBeyondSize, "")
					if row.room == 0 {
						rows = leftOutPast(prs, 0, mergebot.LeftOutFactNotRead, mergebot.LeftOutFactQueueSettings)
					}
					if !leftOutEqual(g.LeftOut, rows) {
						t.Fatalf("left out:\n%s\nwant:\n%s", leftOutText(g.LeftOut), leftOutText(rows))
					}
				})
			}
		})
	}
}
