package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The bot's own Intervals set each start grace: under FastIntervals a push run that no listing
// shows 11 seconds after its send is a start that ended, as the deployment's is after 10 minutes.
// A grace read from the package's constant waits the deployment's 10 minutes, so these fail.

// A push whose run was never listed.
func TestStagingUnlistedRunGraceIsTheBotsInterval(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Intervals = mergebot.FastIntervals()
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 0 {
		t.Fatalf("the push was not sent unbound: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 seconds' where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := r.first(t); got.Cancels["start"] != 1 || len(got.Pushes) != 2 {
		t.Fatalf("a run never listed past the bot's fast grace was not restarted: %+v", got)
	}
}

// A push whose bound run a later listing no longer shows.
func TestStagingMissingBoundRunGraceIsTheBotsInterval(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Intervals = mergebot.FastIntervals()
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("the push did not bind its run: %+v", s)
	}
	r.g.noRuns = true
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 seconds' where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := r.first(t); got.Cancels["start"] != 1 || len(got.Pushes) != 2 {
		t.Fatalf("a bound run missing past the bot's fast grace was not restarted: %+v", got)
	}
}

// The tree check pushes its merge group's head again on its next branch after the bot's own
// grace: under FastIntervals, 11 seconds without a run.
func TestTreeCheckPushGraceIsTheBotsInterval(t *testing.T) {
	h := newTreeHarness(t)
	h.bot.Intervals = mergebot.FastIntervals()
	h.w.visible = false
	h.group(treeQueue())
	h.step()
	h.exec(`update merge_bot_tree_checks set sending_at=sending_at-interval '11 seconds' where state='ci_sending'`)
	h.step()
	if len(h.w.pushes) != 2 {
		t.Fatalf("pushes=%v after the bot's fast grace, want a second push", h.w.pushes)
	}
}
