//go:build natslive

package router_test

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A head whose key its stream lists but does not hand over stops the router at that head, and
// nothing is decided on it: every read of a registration's followed topic's text answers no message
// while envoy_context_records' information filtered to the key counts a message of it. The router
// logs the key unavailable (store.ErrKeyUnavailable) as an error naming the stream, the key and the
// head's revision, again at its read after each retry interval, and routes neither the head nor the
// source after it, so no marker and no copy is stored. Once the key answers, the router follows the
// registration and routes both, and the owner copies the source.
func TestTheRouterHoldsAHeadWhoseKeyItsStreamListsButDoesNotHandOver(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unavailable", 0)
	key := fanouttest.TopicKey(t, sid, contextOf(t, sid, ctxN(1)), alpha)
	var logs logtest.Recorder
	cfg := w.config("replica-a", unbounded)
	cfg.Logger = slog.New(&logs)
	_, arm := w.startArm(t, 0, cfg)
	missing := fanouttest.NoMessageForKey(t, arm.proxy, key, testnats.UntilReleased)
	cut := w.register(t, sid, ctxN(1), alpha)
	held := w.topic(t, alpha)
	commit, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, cut)
	if err != nil {
		t.Fatalf("read the registration's head at %d: %v", cut, err)
	}
	revision := fanouttest.SourcedRevision(t, commit.Header)

	alerts := testwait.Until(t, "the router to report "+key+" unavailable at two reads", func() ([]map[string]slog.Value, bool) {
		got := fanouttest.KeyUnavailable(logs.Records(), key)
		return got, len(got) >= 2
	})
	for _, alert := range alerts {
		if got := alert["stream"].String(); got != store.ContextRecordsStream || alert["revision"].Kind() != slog.KindUint64 || alert["revision"].Uint64() != revision {
			t.Fatalf("the alert for %s names the stream %s and the revision %v, want %s and the registration's %d", key, got, alert["revision"], store.ContextRecordsStream, revision)
		}
		if got := alert["router"].String(); got != cfg.Holder {
			t.Fatalf("the alert for %s came from the router %q, want the router %s, which reads a head before it routes it", key, got, cfg.Holder)
		}
	}
	w.requireCopies(t, "while "+key+" is unavailable", sid, ctxN(1))
	if got := w.markers(t, sid, ctxN(1)); len(got) != 0 {
		t.Fatalf("the mailbox holds the markers %v while %s is unavailable, want none", got, key)
	}
	t.Logf("the router reported %s unavailable %d times and nothing was copied", key, len(alerts))
	missing.Release()
	w.awaitMarker(t, sid, ctxN(1))
	w.awaitCopies(t, "once "+key+" answers", sid, ctxN(1), held)
}
