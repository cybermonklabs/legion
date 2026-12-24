//go:build natslive

package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const lossFollowTopic = "notifications.team.beta"

var lossUnknown = listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnknown, Row: 5}

func lossResolvedAt(t *testing.T, src protocol.Source) *listenerwire.CatchupResolutionResult {
	t.Helper()
	stream, err := native.RegistrationStream(src.StreamID)
	if err != nil {
		t.Fatal(err)
	}
	return &listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionPair, Row: 3, Pair: &native.ContextRetirementPair{Seq: src.Seq, Stream: stream}}
}

func lossCoreAt(t *testing.T, state protocol.State) *protocol.Partition {
	t.Helper()
	p, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits, Visibility: privateProjects{}}, state)
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return p
}

func lossOf(t *testing.T, writes []protocol.Write, contexts []string, lost string) string {
	t.Helper()
	if len(writes) != len(contexts) {
		t.Fatalf("the loss owes %d writes, want one context_unknown marker in each of the %d mailboxes: %+v", len(writes), len(contexts), writes)
	}
	loss := writes[0].GapLoss
	if !native.ValidGapLossHeader(loss) {
		t.Fatalf("the loss identity %q is not 64 lowercase hexadecimal characters", loss)
	}
	for i, write := range writes {
		if write.Kind != protocol.WriteMarker || write.Marker != native.GapKindContextUnknown || write.Mailbox != mailboxOf(t, sid(0), contexts[i]) ||
			write.GapContext != lost || write.GapLoss != loss {
			t.Fatalf("the loss's write %d is %+v, want a context_unknown marker into %s naming the context %s and the loss %s", i, write, contexts[i], lost, loss)
		}
	}
	return loss
}

func (w *world) lossesIn(t *testing.T, mailbox string) []string {
	t.Helper()
	var losses []string
	for _, msg := range w.mailboxItems(t, mailbox) {
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderGapKind) == native.GapKindContextUnknown {
			losses = append(losses, header.Get(native.HeaderGapLoss))
		}
	}
	return losses
}

// One loss of a context stores one context_unknown marker in each mailbox of its session, and a
// later loss one more. Three contexts of a session are registered; a head of the second whose
// registration the resolver gives unknown makes it lost, and owes a context_unknown marker in each
// of the three mailboxes, in ascending order of context, each naming the second context and one
// loss identity. The acknowledgement of the first marker is lost, so its store fails, and an owner
// that decides the same head again from the state before it owes the same markers, whose store
// leaves each mailbox one marker of the loss. While the context is lost, a later head of it that
// resolves unknown owes nothing, and direct mail goes to the other two contexts alone. A
// registration then replaces the context, and a later head of it that resolves unknown is a later
// loss, under another identity, which leaves each mailbox a second marker.
func TestAnUnknownContextStoresOneContextUnknownMarkerInEachMailboxForEachLoss(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	session, lost := sid(0), ctxN(2)
	contexts := []string{ctxN(1), lost, ctxN(3)}
	p := coreOf(t)
	registered := map[string]protocol.ContextRecord{}
	for _, ctx := range contexts {
		src := w.contextRecord(t, session, ctx, registrationOf(backfillTopic))
		src.Context.Resolution = lossResolvedAt(t, src)
		storeAll(t, cw, src, mailboxWrites(t, p, src))
		registered[ctx] = *src.Context
	}
	unresolved := func(rec protocol.ContextRecord) protocol.Source {
		src := w.contextRecord(t, session, lost, followOf(rec, lossFollowTopic))
		resolution := lossUnknown
		src.Context.Resolution = &resolution
		return src
	}

	before := p.State()
	head := unresolved(registered[lost])
	first := mailboxWrites(t, p, head)
	loss := lossOf(t, first, contexts, lost)
	answer := proxy.LoseAnswers(first[0].Mailbox, "", 1, 0)
	attempt, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	_, err := cw.Store(attempt, first[0], head)
	cancel()
	if err == nil {
		t.Fatal("the store of the first marker settled, though its acknowledgement was lost")
	}
	fanouttest.RequireLost(t, "the first context_unknown marker's acknowledgement", answer)

	again := lossCoreAt(t, before)
	second := mailboxWrites(t, again, head)
	if retried := lossOf(t, second, contexts, lost); retried != loss {
		t.Fatalf("the head decided again owes the loss %s, want the same loss %s", retried, loss)
	}
	storeAll(t, cw, head, second)
	for _, ctx := range contexts {
		if got := w.lossesIn(t, mailboxOf(t, session, ctx)); !slices.Equal(got, []string{loss}) {
			t.Fatalf("the mailbox of %s holds the context_unknown markers %q, want one of the loss %s", ctx, got, loss)
		}
	}

	if writes := mailboxWrites(t, again, unresolved(registered[lost])); len(writes) != 0 {
		t.Fatalf("a later head of the lost context owes %+v, want nothing", writes)
	}
	mail := w.storedSource(t, w.source(t, 0))
	var copied []string
	for _, write := range mailboxWrites(t, again, mail) {
		if write.Kind == protocol.WriteCopy {
			copied = append(copied, write.Context)
		}
	}
	if want := []string{ctxN(1), ctxN(3)}; !slices.Equal(copied, want) {
		t.Fatalf("direct mail after the loss is copied to %q, want %q", copied, want)
	}

	replacing := w.contextRecord(t, session, lost, registrationOf(backfillTopic))
	replacing.Context.Resolution = lossResolvedAt(t, replacing)
	storeAll(t, cw, replacing, mailboxWrites(t, again, replacing))
	laterHead := unresolved(*replacing.Context)
	laterWrites := mailboxWrites(t, again, laterHead)
	later := lossOf(t, laterWrites, contexts, lost)
	if later == loss {
		t.Fatalf("the later loss carries the first loss's identity %s", loss)
	}
	storeAll(t, cw, laterHead, laterWrites)
	for _, ctx := range contexts {
		if got := w.lossesIn(t, mailboxOf(t, session, ctx)); !slices.Equal(got, []string{loss, later}) {
			t.Fatalf("the mailbox of %s holds the context_unknown markers %q, want one of each loss, %s then %s", ctx, got, loss, later)
		}
	}
}
