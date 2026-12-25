package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	crTestNotes = "CIREQUESTEDNOTES"
	crTestOther = "CIREQUESTEDOTHER"
)

func crNotificationStream(t *testing.T) (jetstream.JetStream, context.Context) {
	t.Helper()
	_, uri := testnats.Start(t)
	return crStreamsAt(t, uri, crTestNotes)
}

func crStreamsAt(t *testing.T, uri string, streams ...string) (jetstream.JetStream, context.Context) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	ctx := testnats.Context(t)
	for _, name := range streams {
		subject := "notes.>"
		if name != crTestNotes {
			subject = "other.>"
		}
		if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: name, Subjects: []string{subject}, Storage: jetstream.FileStorage}); err != nil {
			t.Fatalf("stream %s: %v", name, err)
		}
	}
	return js, ctx
}

func crPublish(t *testing.T, ctx context.Context, js jetstream.JetStream, subject string) uint64 {
	t.Helper()
	ack, err := js.Publish(ctx, subject, []byte(`{"dedupe_key":"`+subject+`"}`))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func crStartNoteObserver(t *testing.T, ctx context.Context, js jetstream.JetStream, filter string) *crStreamObserver {
	t.Helper()
	return crObserveStream(t, ctx, js, crTestNotes, filter)
}

func crObserveStream(t *testing.T, ctx context.Context, js jetstream.JetStream, stream, filter string) *crStreamObserver {
	t.Helper()
	out, err := crCreateJSONL(filepath.Join(t.TempDir(), "notifications.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.close() })
	o, err := startCrStreamObserver(ctx, js, stream, stream, filter, out, nil,
		func(seq uint64, at time.Time, subject string, header nats.Header, b []byte) any {
			return crDecodeNotification(seq, at, subject, header, b)
		})
	if err != nil {
		t.Fatalf("attach the observer: %v", err)
	}
	return o
}

func crWritten(t *testing.T, o *crStreamObserver, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the observer %s to write sequence %d", o.name, seq), func() (uint64, bool) {
		at := o.last()
		return at, at >= seq
	})
}

func TestTheWarmCatchUpOfAFilterThatSelectsNothingAfterItsLastMatchSucceeds(t *testing.T) {
	t.Parallel()
	js, ctx := crNotificationStream(t)
	const filter = "notes.fixture.*.checks"
	var lastMatch uint64
	for i := range 3 {
		lastMatch = crPublish(t, ctx, js, fmt.Sprintf("notes.fixture.pr%d.checks", i))
	}
	var tail uint64
	for i := range 5 {
		tail = crPublish(t, ctx, js, fmt.Sprintf("notes.other.pr%d.comments", i))
	}
	o := crStartNoteObserver(t, ctx, js, filter)
	t.Cleanup(o.stop)
	testwait.Until(t, fmt.Sprintf("the observer to write sequence %d, its filter's last match", lastMatch), func() (uint64, bool) {
		at := o.last()
		return at, at >= lastMatch
	})
	_, got := crCatchUp([]*crStreamObserver{o}, 2*time.Second, crNow)
	if len(got) != 1 {
		t.Fatalf("%d warm observer records, want 1", len(got))
	}
	w := got[0]
	if w.TargetSeq != lastMatch || !w.CaughtUp || w.Missed || w.Error != "" || w.Filter != filter || w.CaughtUpAt.IsZero() {
		t.Fatalf("warm catch-up %+v; want target %d (the filter's last match, not the stream's last sequence %d), caught up, not missed", w, lastMatch, tail)
	}
}

func crNow() time.Time { return time.Now().UTC() }

func TestACatchUpTargetIsReadBeforeItsBoundary(t *testing.T) {
	t.Parallel()
	js, ctx := crNotificationStream(t)
	const filter = "notes.fixture.*.checks"
	before := crPublish(t, ctx, js, "notes.fixture.pr1.checks")
	o := crStartNoteObserver(t, ctx, js, filter)
	t.Cleanup(o.stop)
	crWritten(t, o, before)
	var after uint64
	_, got := crCatchUp([]*crStreamObserver{o}, 2*time.Second, func() time.Time {
		at := crNow()
		after = crPublish(t, ctx, js, "notes.fixture.pr2.checks")
		return at
	})
	if got[0].TargetSeq != before || !got[0].CaughtUp {
		t.Fatalf("catch-up %+v; want target %d, the last match before the boundary, not %d, published after it", got[0], before, after)
	}
}

func TestAWarmCatchUpThatDoesNotFinishWithinItsBoundIsMissed(t *testing.T) {
	t.Parallel()
	js, ctx := crNotificationStream(t)
	const filter = "notes.fixture.*.checks"
	first := crPublish(t, ctx, js, "notes.fixture.pr1.checks")
	o := crStartNoteObserver(t, ctx, js, filter)
	testwait.Until(t, "the observer to write the first match", func() (uint64, bool) {
		at := o.last()
		return at, at >= first
	})
	o.stop()
	unwritten := crPublish(t, ctx, js, "notes.fixture.pr2.checks")
	_, caught := crCatchUp([]*crStreamObserver{o}, 300*time.Millisecond, crNow)
	got := caught[0]
	if got.TargetSeq != unwritten || got.CaughtUp || !got.Missed || !got.CaughtUpAt.IsZero() {
		t.Fatalf("warm catch-up %+v; want target %d, missed, since the observer wrote only %d", got, unwritten, o.last())
	}
}

func TestAWarmCatchUpWhoseTargetReadGetsNoAnswerEndsAtItsBoundAtItsWrittenPosition(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	hold := testnats.StartReplyHold(t, uri)
	js, ctx := crStreamsAt(t, hold.URL(), crTestNotes)
	written := crPublish(t, ctx, js, "notes.fixture.pr1.checks")
	o := crStartNoteObserver(t, ctx, js, "notes.fixture.*.checks")
	t.Cleanup(o.stop)
	crWritten(t, o, written)
	hold.Hold("$JS.API.STREAM.MSG.GET." + crTestNotes)
	at, wait := time.Now().UTC(), 300*time.Millisecond
	done := make(chan crBoundaryObserver, 1)
	go func() {
		_, got := crCatchUp([]*crStreamObserver{o}, wait, func() time.Time { return at })
		done <- got[0]
	}()
	var got crBoundaryObserver
	select {
	case got = <-done:
	case <-time.After(wait + 10*time.Second):
		t.Fatalf("a catch-up whose target read gets no answer did not end within its %s bound", wait)
	}
	if got.Error == "" || !got.Missed || got.CaughtUp || got.WrittenSeq != written || got.cut() != written {
		t.Fatalf("catch-up %+v; want a missed catch-up with the read's error, cut at sequence %d, the observer's own written position", got, written)
	}
}

func TestAWarmCatchUpDoesNotHoldOneObserverBehindAnother(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	hold := testnats.StartReplyHold(t, uri)
	js, ctx := crStreamsAt(t, hold.URL(), crTestNotes, crTestOther)
	heldSeq := crPublish(t, ctx, js, "notes.fixture.pr1.checks")
	freeSeq := crPublish(t, ctx, js, "other.fixture.pr1.checks")
	held := crObserveStream(t, ctx, js, crTestNotes, "notes.fixture.*.checks")
	t.Cleanup(held.stop)
	free := crObserveStream(t, ctx, js, crTestOther, "other.fixture.*.checks")
	t.Cleanup(free.stop)
	crWritten(t, held, heldSeq)
	crWritten(t, free, freeSeq)
	hold.Hold("$JS.API.STREAM.MSG.GET." + crTestNotes)
	wait := 2 * time.Second
	at, got := crCatchUp([]*crStreamObserver{held, free}, wait, crNow)
	if !got[0].Missed || got[0].Error == "" {
		t.Fatalf("the observer whose target read gets no answer: %+v; want a missed catch-up", got[0])
	}
	if !got[1].CaughtUp || got[1].TargetSeq != freeSeq || got[1].CaughtUpAt.After(at.Add(wait)) {
		t.Fatalf("the other observer: %+v; want caught up to %d within %s of %s, not after the first observer's bound", got[1], freeSeq, wait, at)
	}
}

type crFailingRow struct {
	w       io.Writer
	row     []byte
	release <-chan struct{}
}

func (f crFailingRow) Write(p []byte) (int, error) {
	if bytes.Contains(p, f.row) {
		<-f.release
		return 0, errors.New("no space left on device")
	}
	return f.w.Write(p)
}

func TestAWarmCatchUpDuringWhichAWriteFailsIsUncoveredAtTheLastWrittenRow(t *testing.T) {
	t.Parallel()
	js, ctx := crNotificationStream(t)
	file, err := os.Create(filepath.Join(t.TempDir(), "notifications.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	out := newCrJSONL(file.Name(), file, crFailingRow{w: file, row: []byte("notes.fixture.pr2.checks"), release: release})
	t.Cleanup(func() { _ = out.close() })
	o, err := startCrStreamObserver(ctx, js, crTestNotes, crTestNotes, "notes.fixture.*.checks", out, nil,
		func(seq uint64, at time.Time, subject string, header nats.Header, b []byte) any {
			return crDecodeNotification(seq, at, subject, header, b)
		})
	if err != nil {
		t.Fatalf("attach the observer: %v", err)
	}
	t.Cleanup(o.stop)
	fail := sync.OnceFunc(func() { close(release) })
	t.Cleanup(fail)
	written := crPublish(t, ctx, js, "notes.fixture.pr1.checks")
	crWritten(t, o, written)
	failed := crPublish(t, ctx, js, "notes.fixture.pr2.checks")
	target := crPublish(t, ctx, js, "notes.fixture.pr3.checks")
	at := time.Now().UTC()
	done := make(chan crBoundaryObserver, 1)
	go func() {
		_, got := crCatchUp([]*crStreamObserver{o}, 500*time.Millisecond, func() time.Time { return at })
		done <- got[0]
	}()
	fail()
	got := <-done
	if got.TargetSeq != target || got.WrittenSeq != written || got.cut() != written {
		t.Fatalf("catch-up %+v; want target %d cut at sequence %d, the last row the output wrote before it failed on sequence %d", got, target, written, failed)
	}
	if got.covered() {
		t.Fatalf("catch-up %+v; want an uncovered observer", got)
	}
	if sealed := out.sealed(crFileNotifications, time.Now().Add(time.Second)); sealed.Error == "" || sealed.Failed.IsZero() || sealed.Lines != 1 {
		t.Fatalf("the output's seal entry %+v; want its failed write and time, and only the row written before it", sealed)
	}
}
