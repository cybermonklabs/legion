//go:build natslive

package router_test

import (
	"log/slog"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheRouterKeepsCandidatesWhenTopicTextIsUnavailable(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, w.rig)
	sid, healthy := w.sessionIn(t, "ses_unavailable", 0), w.sessionIn(t, "ses_available", 1)
	w.register(t, healthy, ctxN(1), alpha)
	github := contracts.GithubSubject("acme", "widgets", "pr")
	key := fanouttest.TopicKey(t, sid, contextOf(t, sid, ctxN(1)), alpha)
	var logs logtest.Recorder
	var observed decisions
	cfg := w.config("replica-a")
	cfg.Logger = slog.New(&logs)
	cfg.Authority.CipherURL = startCipher(t, "acme/widgets").url
	cfg.OnDecided = observed.take
	_, arm := w.startArm(t, 0, cfg)
	missing := fanouttest.NoMessageForKey(t, arm.proxy, key, testnats.UntilReleased)
	w.register(t, sid, ctxN(1), alpha, contracts.GithubRepositoryPrefix("acme", "widgets")+".>")
	held := w.topic(t, alpha)
	event := w.publish(t, &natsgo.Msg{Subject: github, Data: fanouttest.GitHubEvent(t, github, fanouttest.RepositoryPayload("acme/widgets"))})
	alerts := testwait.Until(t, "the unavailable topic text to be reported", func() ([]map[string]slog.Value, bool) {
		got := fanouttest.KeyUnavailable(logs.Records(), key)
		return got, len(got) >= 2
	})
	for _, alert := range alerts {
		if alert["stream"].String() != store.ContextRecordsStream || alert["revision"].Kind() != slog.KindUint64 {
			t.Fatalf("unavailable-key alert lost its stream or revision: %+v", alert)
		}
	}
	w.awaitCopies(t, "healthy session continues while topic text is unreadable", healthy, ctxN(1), held)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, event)
	for _, seq := range []uint64{held, event} {
		found := false
		for _, decision := range observed.of(seq) {
			found = found || decision.Partition == 0
		}
		if !found {
			t.Fatalf("uncertain routing omitted candidate partition 0 for source %d", seq)
		}
	}
	w.requireCopies(t, "unreadable context grants no authority", sid, ctxN(1))
	if got := w.markers(t, sid, ctxN(1)); len(got) != 0 {
		t.Fatalf("unresolved registration stored markers %v", got)
	}
	missing.Release()
	w.awaitMarker(t, sid, ctxN(1))
	w.awaitCopies(t, "the conservative candidate kept its owed sources", sid, ctxN(1), held, event)
}
