//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAPostsEndAndItsCommentShareOneCommitTime(t *testing.T) {
	t.Parallel()
	rig := newPostRig(t)
	post := rig.Seed(t, listenerwire.DispatchPostComment)
	rig.endKept(t, post, false)
	delivery := apitest.TickingDelivery()
	api.ServerDepsForTest(rig.server).Events.TimeDeliveries(delivery)
	requireRelayed(t, rig.server, post.ID)
	if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 1 {
		t.Fatalf("the relay left the undelivered comments %q, want one", comments)
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	distinct := map[time.Time]bool{}
	for _, at := range times {
		distinct[at] = true
	}
	if len(times) < 2 || len(distinct) != 1 {
		t.Errorf("the attempt's receipt and the comment of one commit are timed %v, want at least two events at one time", times)
	}
}
