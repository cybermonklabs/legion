//go:build natslive

package store_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A transfer reaches the executor through the encoded activation head the bucket's source
// stores, not a protocol value supplied by the test. Both accepted topics are resolved from
// their text keys, and their interleaved sources arrive before the marker and later copies.
func TestASourcedTransferHeadBackfillsItsAcceptedTopics(t *testing.T) {
	for _, floorUnknown := range []bool{false, true} {
		t.Run(fmt.Sprintf("floor_unknown=%t", floorUnknown), func(t *testing.T) {
			w := startWorld(t)
			heads := fanouttest.ContextHeads(t, w.ops)
			owner, _, _ := w.acquire(t, 0, config(0, holderA))
			cw := writerOf(t, owner, 0)
			notifications := w.streamID(t, bus.Stream)
			start := w.publish(t, backfillTopic, bus.Stream)
			beta := w.publish(t, otherTopic, bus.Stream)
			w.publish(t, "notifications.team.unaccepted", bus.Stream)
			alpha := w.publish(t, backfillTopic, bus.Stream)
			betaAgain := w.publish(t, otherTopic, bus.Stream)
			transfer := listenerwire.CatchupHeadTransfer{ID: "0123456789abcdef0123456789abcdef", Start: start, FloorUnknown: floorUnknown}
			context := heads.Context(sid(0), testScope.Scope, testScope.ReadOnly, testScope.Projects...)
			activation := w.storedSource(t, context.RegisterTransfer(transfer, backfillTopic, otherTopic))
			adapter := store.NewHeadRecords(store.LeaderBucket{Client: w.ops.Leader(store.ContextRecordsStream)}, 1)
			record, err := adapter.Record(testnats.Context(t), activation, nil)
			if err != nil || record == nil || record.Head == nil {
				t.Fatalf("decode the sourced activation head at %d: %+v, %v", activation.Seq, record, err)
			}
			if got := record.Head.Registration.Transfer; got == nil || *got != transfer {
				t.Fatalf("the adapter kept transfer %+v, want all members of %+v", got, transfer)
			}
			if got := record.Head.Registration.Accepted; !slices.Equal(got, digestsOf(backfillTopic, otherTopic)) {
				t.Fatalf("the adapter kept accepted topics %v, want both topic digests", got)
			}
			for _, topic := range []string{backfillTopic, otherTopic} {
				if got := record.Texts[topicDigest(topic)]; got != topic {
					t.Fatalf("the adapter resolved %s to %q, want its topic-key text %q", topicDigest(topic), got, topic)
				}
			}
			activation.Context = record
			core := coreOf(t)
			backfill(t, owner, core, cw, activation)

			// Later heads keep the registration's accepted set even when the current follows
			// have changed. The adapter must still resolve the accepted-only topic's text.
			unfollow := w.storedSource(t, context.Unfollow(otherTopic))
			known, ok := core.Context(protocol.ContextKey{Session: context.SID, Context: context.Ctx})
			if !ok {
				t.Fatal("the backfill applied no context")
			}
			unfollow.Context, err = adapter.Record(testnats.Context(t), unfollow, &known)
			if err != nil || unfollow.Context == nil || unfollow.Context.Head == nil {
				t.Fatalf("decode the sourced unfollow head: %+v, %v", unfollow.Context, err)
			}
			if slices.Contains(unfollow.Context.Head.Follows, topicDigest(otherTopic)) || unfollow.Context.Texts[topicDigest(otherTopic)] != otherTopic {
				t.Fatalf("the accepted-only topic lost its text: head %+v, texts %v", unfollow.Context.Head, unfollow.Context.Texts)
			}
			later(t, core, cw, unfollow)
			laterAlpha := w.storedSource(t, w.publish(t, backfillTopic, bus.Stream))
			later(t, core, cw, laterAlpha)
			later(t, core, cw, w.storedSource(t, w.publish(t, otherTopic, bus.Stream)))
			want := []string{}
			if floorUnknown {
				want = append(want, copyAt(notifications, start))
			}
			want = append(want, copyAt(notifications, beta), copyAt(notifications, alpha), copyAt(notifications, betaAgain), native.MarkerRegistration, copyAt(notifications, laterAlpha.Seq))
			mailbox := mailboxOf(t, context.SID, context.Ctx)
			w.requireBackfillLog(t, mailbox, want...)
			t.Logf("transfer %+v; copied sources and markers in order: %q", transfer, (&restoreRig{world: w}).mailboxLog(t, mailbox))
		})
	}
}

// A registered head with an unavailable accepted topic cannot yield a smaller backfill. This
// includes an accepted-only topic absent from the newest head's follows. Restoring its text lets
// the same activation source copy both topics in order, with nothing stored before the retry.
func TestASourcedTransferHeadWaitsForEveryAcceptedTopicText(t *testing.T) {
	w := startWorld(t)
	heads := fanouttest.ContextHeads(t, w.ops)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, backfillTopic, bus.Stream)
	alpha := w.publish(t, backfillTopic, bus.Stream)
	beta := w.publish(t, otherTopic, bus.Stream)
	alphaAgain := w.publish(t, backfillTopic, bus.Stream)
	transfer := listenerwire.CatchupHeadTransfer{ID: "fedcba9876543210fedcba9876543210", Start: start}
	context := heads.Context(sid(0), testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	activation := w.storedSource(t, context.RegisterTransfer(transfer, backfillTopic, otherTopic))
	unfollow := w.storedSource(t, context.Unfollow(otherTopic))
	if slices.Contains(context.Head().Follows, topicDigest(otherTopic)) {
		t.Fatal("the missing accepted topic is still in the newest head's follows")
	}
	key, err := native.ContextTopicKey(context.SID, context.Ctx, topicDigest(otherTopic))
	if err != nil {
		t.Fatalf("build the accepted topic's key: %v", err)
	}
	bucket := w.bucket(t, native.ContextRecordsBucket)
	if err := bucket.Delete(testnats.Context(t), key); err != nil {
		t.Fatalf("remove the accepted topic's text: %v", err)
	}
	adapter := store.NewHeadRecords(store.LeaderBucket{Client: w.ops.Leader(store.ContextRecordsStream)}, 1)
	for _, source := range []protocol.Source{activation, unfollow} {
		record, err := adapter.Record(testnats.Context(t), source, nil)
		if err == nil || errors.Is(err, store.ErrHeadRefused) || record != nil || !strings.Contains(err.Error(), topicDigest(otherTopic)) {
			t.Fatalf("the head at %d with no accepted topic text returned %+v, %v; want no partial record and a retryable read naming %s", source.Seq, record, err, topicDigest(otherTopic))
		}
		t.Logf("the head at %d waits without a partial record: %v", source.Seq, err)
	}
	core := coreOf(t)
	if _, err := owner.Backfill(core); err == nil {
		t.Fatal("the executor accepted a backfill without an adapted activation")
	}
	mailbox := mailboxOf(t, context.SID, context.Ctx)
	w.requireBackfillLog(t, mailbox)
	text, err := listenerwire.EncodeCatchupTopicText(otherTopic)
	if err != nil {
		t.Fatalf("encode the accepted topic's text: %v", err)
	}
	if _, err := bucket.Put(testnats.Context(t), key, text); err != nil {
		t.Fatalf("restore the accepted topic's text: %v", err)
	}
	activation.Context, err = adapter.Record(testnats.Context(t), activation, nil)
	if err != nil || activation.Context == nil {
		t.Fatalf("retry the same activation after its text returns: %+v, %v", activation.Context, err)
	}
	backfill(t, owner, core, cw, activation)
	w.requireBackfillLog(t, mailbox, copyAt(notifications, alpha), copyAt(notifications, beta), copyAt(notifications, alphaAgain), native.MarkerRegistration)
	t.Logf("after the text returned, copied sources and markers in order: %q", (&restoreRig{world: w}).mailboxLog(t, mailbox))
}
