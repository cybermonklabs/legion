package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// An added BUILD file reaches the cause reader as Added. GitHub lists #3's change as one added
// file, a/testdata/BUILD.bazel, which makes a package below a, and g2's one failed test reads a's
// BUILD file: the new package takes a/testdata's files out of a's globs, so the cause names #3
// alone. The change the bot reads of #3 through the App (mergebotgithub) holds the file in Files
// and in Added, and the bot records #3 left_own_failure with that test and #2, whose change is
// b/b.go, left_other. A read of GitHub's files that puts an added file in Files alone fails on the
// change it reads of #3.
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
	g.targets[21] = zipOf(t, cievidence.FailedTargetsName, failedTargets(t, true, aTest))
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
