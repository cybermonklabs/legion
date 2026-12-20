//go:build natslive

package scan_test

import (
	"log/slog"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An owner whose context's session has had no presence for protocol.AbsenceLimit of the owner's
// stream-time clock requests that context's retirement on notifications.envoy.retire.<partition>,
// under its copy fence, naming its term and the revision of the context's head it applied. It
// writes no retirement commit: the head key still holds the registration, which catch-up retires.
func TestAnOwnerRequestsTheRetirementOfAContextAbsentPastTheLimit(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_absent", 0)
	ctx := contextOf(t, sid, ctxN(1))
	w.register(t, sid, ctxN(1), alpha)
	fake := clocktest.New(time.Now())
	cfg := w.config("replica-a", unbounded)
	cfg.Clock = fake
	// The owner checks absence once each checkpoint interval of the fake clock, and a pull waits at
	// most that interval on the wall clock, so the owner checks soon after each move of the clock.
	cfg.CheckpointEvery = 100 * time.Millisecond
	p := w.startPartition(t, 0, cfg, 0)
	w.awaitMarker(t, sid, ctxN(1))

	subject := native.RetirementRequestSubject(0)
	request := testwait.Until(t, "the owner's request of the absent context's retirement", func() (*bus.SubjectMessage, bool) {
		fake.Advance(time.Hour)
		msgs := w.messagesOn(t, bus.Stream, subject)
		if len(msgs) == 0 {
			return nil, false
		}
		return &msgs[0], true
	})
	got, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](request.Data)
	if err != nil {
		t.Fatalf("decode the retirement request: %v", err)
	}
	headSubject, err := native.ContextHeadKeySubject(sid, ctx)
	if err != nil {
		t.Fatal(err)
	}
	head, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, headSubject)
	if err != nil {
		t.Fatalf("read the context's head key at the leader: %v", err)
	}
	want := listenerwire.CatchupOwnerRetirementRequest{SessionID: sid, ContextID: ctx, Term: p.Term(), Revision: head.Sequence}
	if got != want {
		t.Fatalf("the owner requested %+v, want %+v", got, want)
	}
	fence, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.CopyFenceSubject(0))
	if err != nil {
		t.Fatalf("read the copy fence at the leader: %v", err)
	}
	header := natsgo.Header(request.Header)
	if header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != native.CopyFenceSubject(0) ||
		header.Get(jetstream.ExpectedLastSubjSeqHeader) != strconv.FormatUint(fence.Sequence, 10) {
		t.Fatalf("the request is conditional on %s at %s, want the copy fence %s at %d",
			header.Get(jetstream.ExpectedLastSubjSeqSubjHeader), header.Get(jetstream.ExpectedLastSubjSeqHeader), native.CopyFenceSubject(0), fence.Sequence)
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](head.Data)
	if err != nil {
		t.Fatalf("decode the context's head: %v", err)
	}
	if value.Status != listenerwire.CatchupStatusRegistered {
		t.Fatalf("the head key holds status %q after the request, want the registration catch-up retires", value.Status)
	}
	if err := p.Err(); err != nil {
		t.Fatalf("the owner stopped: %v", err)
	}
	t.Run("a refused request stays owed until capacity returns", refusedRetirementRequest)
}

// Past ENVOY_NOTIFICATIONS' soft limit the admission refuses the owner's retirement request, an
// ordinary write, and the core owes a request once for each revision of the context's head, so only
// the request the owner kept can reach the stream. Once capacity returns, the owner's next check
// stores it, once, naming the revision of the head it applied.
func refusedRetirementRequest(t *testing.T) {
	fake := clocktest.New(time.Now())
	logs := &logtest.Buffer{}
	w, p := startHeld(t, hardLimit, func(_ *world, cfg *scan.Config) {
		cfg.Clock = fake
		cfg.CheckpointEvery = 100 * time.Millisecond
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	})
	sid := w.sessionIn(t, "ses_absent_held", 0)
	ctx := contextOf(t, sid, ctxN(1))
	w.register(t, sid, ctxN(1), alpha)
	w.awaitMarker(t, sid, ctxN(1))

	w.fill(t, bus.Stream, 96<<10)
	awaitAlert(t, bus.Stream, notificationsFill(p))
	fake.Advance(protocol.AbsenceLimit + time.Hour)
	logtest.AwaitLogged(t, logs, "the owner's refused retirement request", "could not store a retirement request", sid)
	subject := native.RetirementRequestSubject(0)
	if msgs := w.messagesOn(t, bus.Stream, subject); len(msgs) != 0 {
		t.Fatalf("%d retirement requests are stored past the soft limit, want none", len(msgs))
	}

	w.purgeFiller(t, bus.Stream)
	testwait.Until(t, "the kept retirement request to be stored once capacity returned", func() (int, bool) {
		fake.Advance(time.Minute)
		n := len(w.messagesOn(t, bus.Stream, subject))
		return n, n > 0
	})
	for range 5 {
		fake.Advance(time.Minute)
		time.Sleep(200 * time.Millisecond)
	}
	msgs := w.messagesOn(t, bus.Stream, subject)
	if len(msgs) != 1 {
		t.Fatalf("%d retirement requests are stored, want the kept one once", len(msgs))
	}
	got, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msgs[0].Data)
	if err != nil {
		t.Fatalf("decode the retirement request: %v", err)
	}
	headSubject, err := native.ContextHeadKeySubject(sid, ctx)
	if err != nil {
		t.Fatal(err)
	}
	head, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, headSubject)
	if err != nil {
		t.Fatalf("read the context's head key at the leader: %v", err)
	}
	if want := (listenerwire.CatchupOwnerRetirementRequest{SessionID: sid, ContextID: ctx, Term: p.Term(), Revision: head.Sequence}); got != want {
		t.Fatalf("the owner requested %+v, want %+v", got, want)
	}
	if err := p.Err(); err != nil {
		t.Fatalf("the owner stopped: %v", err)
	}
}
