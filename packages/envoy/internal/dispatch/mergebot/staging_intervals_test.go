//go:build testhooks

package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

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

// A bound run that the read answers without, with no stamped good read and no stored completion,
// is lost as the work "start" after the bot's own StagingRunGrace.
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
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 seconds', build_read_at=null where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := r.first(t); got.Cancels["start"] != 1 || len(got.Pushes) != 2 {
		t.Fatalf("a bound run missing past the bot's fast grace was not restarted: %+v", got)
	}
}
