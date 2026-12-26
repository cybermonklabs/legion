//go:build natslive

package router_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/listenerwire"
)

// After a restart whose checkpoint is below ENVOY_NOTIFICATIONS' first sequence, the router reads
// every head key and sets its view of each context at the first retained source, as each owner sets
// its state, so a context whose registration left the stream is routed its topic's sources. Replica
// A's arm routes and copies while the session has no context, and crashes. Context 1 registers
// following alpha, an alpha source is stored, and age takes every record before it. Replica B's arm
// routes that source and the alpha source stored after it to context 1's partition, whose owner
// copies them.
func TestARestartBelowTheFirstSequenceRoutesByEachContextsHeadKey(t *testing.T) {
	t.Parallel()
	const partition = 1
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_routed", partition)
	_, a := w.startArm(t, 0, w.config("replica-a"))
	s0 := w.directMail(t, sid)
	w.awaitCheckpoint(t, partition, s0)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, s0)
	a.crash(t)

	w.register(t, sid, ctxN(1), alpha)
	fanouttest.AwaitAgeGap(t, w.ops)
	t1 := w.topic(t, alpha)
	fanouttest.AgeOutControl(t, w.ops, t1)
	fanouttest.AgeOut(t, w.ops, t1)

	w.startArm(t, 1, w.config("replica-b"))
	t2 := w.topic(t, alpha)
	w.awaitCopies(t, "context 1, registered before the first retained source", sid, ctxN(1), t1, t2)
}
