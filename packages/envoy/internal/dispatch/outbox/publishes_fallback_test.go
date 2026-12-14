package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOrphanFallbackReportsItsUnresolvedOutcomeWithoutAnotherLogicalPublish(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	_, uri := testnats.Start(t)
	subject := contracts.LegacyAgentSubject("s1")
	relay := testnats.StartReplyHoldRelay(t, uri, subject)
	client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	rig := newRoleRigOn(t, uri, client, testnats.Connect(t, uri))
	met := metrics.New()
	deps := rig.deps()
	deps.Publishes = bus.NewPublishes(met)
	ctx := store.WithTransactionTracking(context.Background())
	commentID := seedHeldFallbackCopy(ctx, t, deps)
	requireOutboxPublishes(t, met, "jetstream", 1, 2, 0)
	copies := map[string]uint64{
		contracts.LegacyDispatchIssueSubject("T-1", "comment.created"): 1,
		contracts.DispatchIssueSubject("TT", "T-1", "comment.created"): 1,
		subject: 0,
	}
	requireOutboxStoredCopies(t, client, copies)
	o := holding(t, deps)
	pass := func() <-chan struct{} {
		done := make(chan struct{})
		go func() { defer close(done); o.publishFallbackCopies(ctx, unfenced{}) }()
		return done
	}
	done := pass()
	awaitOutboxReply(t, relay)
	relay.Drop()
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the orphan fallback pass whose reply was lost", done)
	requireOutboxPublishes(t, met, "jetstream", 1, 2, 0)
	testwait.Until(t, "the fallback publisher reconnected", func() (bool, bool) { connected := client.Connected(); return connected, connected })
	copies[subject] = 1
	requireOutboxStoredCopies(t, client, copies)
	stored, err := client.NextStoredMessage(testwait.Context(t), subject, 1)
	if err != nil || stored.MsgID == "" {
		t.Fatalf("orphan fallback native stored message = %+v (%v)", stored, err)
	}
	requireOutboxUnresolved(t, &logs, subject, stored.MsgID, 1)
	if _, err := rig.database.Pool.Exec(ctx, `update comment_fallback_copies set next_attempt_at = null where comment_id = $1`, commentID); err != nil {
		t.Fatal(err)
	}
	done = pass()
	awaitOutboxReply(t, relay)
	if err := relay.Release(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the orphan fallback pass with native Duplicate", done)
	requireOutboxPublishes(t, met, "jetstream", 1, 2, 1)
	requireOutboxStoredCopies(t, client, copies)
	requireOutboxUnresolved(t, &logs, subject, stored.MsgID, 1)
	o.deps.publications.endHold()
	requireOutboxUnresolved(t, &logs, subject, stored.MsgID, 1)
}
