package mergebot_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// The window judged the group's conflicts with the main its repository row held then. A push of
// main that commits after the window recorded the group and before the bot starts it leaves the
// group unstarted; with the row back on the judged main, the same group starts, the control that
// shows the push alone kept it back.
func TestAStagingStartsOnlyOnTheMainItsGroupWasJudgedAt(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModeStage)
	builder := &stagingBuilder{runs: &stagingPushRuns{}}
	reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
	w.bot.Stagings, w.bot.StagingGitHub = w.store, reads
	w.bot.Builder, w.bot.Tokens = builder, &stagingTokens{}
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store}
	// Each step claims the staging step again: the control's step is the next one.
	w.bot.Intervals.Staging = time.Microsecond
	judged := w.h.Origin.SHA("main")
	moved := w.h.Commit(judged, "a sibling's squash merge", map[string]string{"q.txt": "q\n"})
	w.h.Pass()

	// The bot's step records the window's group, then starts it: main moves in between.
	w.h.Exec(`update merge_window_repositories set base_sha = $2 where repo = $1`, mergewindowtest.Repo, moved)
	w.bot.Step(t.Context())
	if staged, _, active, err := w.store.InFlightStaging(t.Context(), mergewindowtest.Repo); err != nil || active {
		t.Fatalf("a group judged at main %.12s started after main moved to %.12s: %+v, active=%t err=%v", judged, moved, staged, active, err)
	}
	if groups := w.groups(t); len(groups) != 1 || groups[0].BaseSHA != judged {
		t.Fatalf("the bot recorded groups %+v; want one of main %.12s", groups, judged)
	}

	w.h.Exec(`update merge_window_repositories set base_sha = $2 where repo = $1`, mergewindowtest.Repo, judged)
	w.bot.Step(t.Context())
	staged, _, active, err := w.store.InFlightStaging(t.Context(), mergewindowtest.Repo)
	if err != nil || !active || staged.BaseSHA != judged || len(staged.Members) != 1 || staged.Members[0].Head != w.head {
		t.Fatalf("the group did not start on the main it was judged at: %+v, active=%t err=%v", staged, active, err)
	}
}
