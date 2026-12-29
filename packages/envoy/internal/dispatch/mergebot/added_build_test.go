package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMergeBotReadsAnAddedBuildFileAsAddedForTheCause(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	g, client := newRecordingGitHub(t)
	queueRead(t, pool, botRepo, botPassAt.Add(-30*time.Minute), group("g2", 1, 2, 3))
	queueRead(t, pool, botRepo, botPassAt.Add(-20*time.Minute))
	g.pull(2, time.Time{}, "b/b.go")
	g.pull(3, time.Time{})
	const added = "a/testdata/BUILD.bazel"
	g.files[3] = []map[string]any{{"filename": added, "status": "added"}}
	g.pulls[3]["changed_files"] = 1
	g.run("g2", 21, "failure", "go (leg 1)")
	g.failedCheckRemoval(2, "g2")
	g.failedCheckRemoval(3, "g2")
	g.targets[21] = zipOf(t, mergebot.FailedTargetsName, failedTargets(t, true, aTest))
	reads := mergebotgithub.New(client)

	change, err := reads.Changes(t.Context(), botRepo, 3, botHead(3))
	if err != nil || !slices.Equal(change.Added, []string{added}) || !slices.Equal(change.Files, []string{added}) || change.Truncated {
		t.Fatalf("the change read of #3 is %+v, %v; want %s in Files and in Added, and the list whole", change, err, added)
	}

	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: reads, Now: func() time.Time { return botPassAt },
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true}, nil
		}}
	evaluate(t, pool, bot)
	bot.Step(t.Context())

	want := []string{
		outcomeText(mergebot.Outcome{Number: 2, Kind: mergebot.OutcomeLeftOther, At: botPassAt.Add(-22 * time.Minute), GroupSHA: "g2", Run: 21}),
		outcomeText(mergebot.Outcome{Number: 3, Kind: mergebot.OutcomeLeftOwnFailure, At: botPassAt.Add(-22 * time.Minute), GroupSHA: "g2", Run: 21, Test: "//a:a_test"}),
	}
	if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
		t.Fatalf("the bot recorded\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if _, writes := g.requests(); len(writes) != 0 {
		t.Fatalf("the bot wrote to GitHub: %v", writes)
	}
}
