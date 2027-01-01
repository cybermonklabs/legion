package mergebot_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Probe, not for merge. At the largest check wait a deployment may set (14 minutes, under
// StagingStallAfter/2), an unbound push whose run listing stays unreadable gets no result (spec
// R21) at the start grace plus both waits, 38 minutes after its send, and the bot tests the same
// commit again. It must not stall before that.
func TestProbeUnboundPushAtALongCheckWaitHasNoResultBeforeItStalls(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.CheckWait = 14 * time.Minute
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 0 {
		t.Fatalf("the push was not sent unbound: %+v", s)
	}
	r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: errors.New("listing unavailable")}
	for _, row := range []struct {
		age      string
		noResult bool
	}{{"31 minutes", false}, {"37 minutes", false}, {"39 minutes", true}} {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$2::interval where staging=$1`, s.ID, row.age); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		got := r.first(t)
		if row.noResult && (got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel) {
			t.Fatalf("%s after the send: want no result and the same commit tested again, got verdict %q, %d pushes: %+v", row.age, got.Verdict, len(got.Pushes), got)
		}
		if !row.noResult && (got.Verdict != "" || len(got.Cancels) != 0 || len(got.Pushes) != 1) {
			t.Fatalf("%s after the send, before the grace and both 14-minute waits end: want the push still waiting, got verdict %q, %d pushes: %+v", row.age, got.Verdict, len(got.Pushes), got)
		}
	}
}
