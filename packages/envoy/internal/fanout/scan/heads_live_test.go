//go:build natslive

package scan_test

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A restore of envoy_context_records into the Store account, under the next epoch of its source,
// keeps every head a record of its own epoch. In epoch 1 the bucket sits beside
// ENVOY_NOTIFICATIONS, whose source stores a registration of session "before" in the one-account
// form. The bucket is restored from a snapshot into the Store account, and ENVOY_NOTIFICATIONS
// sources it from there through the external API prefix and envoy_context_heads_2, while the heads
// of epoch 1 stay retained in ENVOY_NOTIFICATIONS. Then session "after" registers and follows.
// Fan-out's head-record adapter of epoch 2 takes each retained head of epoch 1 as a record of epoch
// 1, each head of epoch 2 as a record of epoch 2, and a head whose first field carries another
// prefix's hash as no record; the arm copies each followed source to its context.
func TestEveryHeadOfARestoreIntoTheStoreAccountIsARecordOfItsEpoch(t *testing.T) {
	const alpha, bravo, charlie = "notifications.team.alpha", "notifications.team.bravo", "notifications.team.charlie"
	w := startWorldOf(t, 1, fanouttest.Options{}, nativeaccounts.Placement{store.ContextRecordsStream: nativeaccounts.StoreAccount},
		func(t testing.TB, ops fanouttest.Operators) *fanouttest.Heads {
			return fanouttest.ContextHeadsOf(t, ops, 1, nativeaccounts.NotificationsAccount)
		})
	before := w.sessionIn(t, "ses_before", 0)
	w.register(t, before, ctxN(1), alpha)

	ctx := testnats.Context(t)
	snap, err := testnats.SnapshotStream(ctx, w.ops.AccountConn(nativeaccounts.NotificationsAccount), store.ContextRecordsStream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", store.ContextRecordsStream, err)
	}
	if err := w.ops.AccountJetStream(nativeaccounts.NotificationsAccount).DeleteStream(ctx, store.ContextRecordsStream); err != nil {
		t.Fatalf("delete %s beside %s: %v", store.ContextRecordsStream, bus.Stream, err)
	}
	storeConn := w.ops.AccountConn(nativeaccounts.StoreAccount)
	if err := testnats.RestoreStream(ctx, storeConn, store.ContextRecordsStream, snap); err != nil {
		t.Fatalf("restore %s into %s: %v", store.ContextRecordsStream, nativeaccounts.StoreAccount, err)
	}
	legacy, err := storeConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, store.ContextRecordsStream, 3)
	after := w.sessionIn(t, "ses_after", 0)
	next := fanouttest.ContextHeadsOf(t, w.ops, 2, nativeaccounts.StoreAccount).
		Context(after, native.ProjectScopePerson, false, contextProjects(t, ctxN(1))...)
	next.Register(bravo)
	next.Follow(charlie)

	conn, _ := w.rig.ConnectFanout(t, 0)
	adapter := store.NewHeadRecords(store.LeaderBucket{Client: &bus.Client{Conn: conn}}, 2)
	var newest protocol.Source
	for _, row := range []struct {
		sid   string
		epoch uint64
	}{{before, 1}, {after, 2}} {
		subject, err := native.ContextSubject(row.sid, contextOf(t, row.sid, ctxN(1)))
		if err != nil {
			t.Fatalf("the head subject of %s: %v", row.sid, err)
		}
		held := w.messagesOn(t, bus.Stream, subject)
		if len(held) == 0 {
			t.Fatalf("%s holds no head of %s", bus.Stream, row.sid)
		}
		for _, msg := range held {
			src := protocol.Source{StreamID: w.notifications, Seq: msg.Sequence, Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: msg.Time}
			rec, err := adapter.Record(ctx, src, nil)
			if err != nil || rec == nil || rec.Epoch != row.epoch {
				t.Fatalf("the head at %d of %s, %q, reads as %+v, %v; want a record of epoch %d",
					msg.Sequence, row.sid, natsgo.Header(msg.Header).Get("Nats-Stream-Source"), rec, err, row.epoch)
			}
			newest = src
		}
	}
	value := natsgo.Header(newest.Header).Get("Nats-Stream-Source")
	prefixed := store.ContextRecordsStream + ":" + contextstate.SourceHash(nativeaccounts.ContextSourceAPIPrefix) + ":"
	if !strings.HasPrefix(value, prefixed) {
		t.Fatalf("the newest head of %s names its source as %q, want the cross-account form %s…", after, value, prefixed)
	}
	other := newest
	other.Header = map[string][]string{"Nats-Stream-Source": {strings.Replace(value,
		contextstate.SourceHash(nativeaccounts.ContextSourceAPIPrefix), contextstate.SourceHash("JS.other.API"), 1)}}
	if rec, err := adapter.Record(ctx, other, nil); err != nil || rec != nil {
		t.Fatalf("a head whose first field carries another prefix's hash reads as %+v, %v; want no record", rec, err)
	}

	cfg := w.config("replica-a", unbounded)
	cfg.ContextEpoch = 2
	w.startArm(t, 0, cfg)
	sA, sB, sC := w.topic(t, alpha), w.topic(t, bravo), w.topic(t, charlie)
	w.awaitCopies(t, "the registration of epoch 1", before, ctxN(1), sA)
	w.awaitCopies(t, "the registration and the follow of epoch 2", after, ctxN(1), sB, sC)
}
