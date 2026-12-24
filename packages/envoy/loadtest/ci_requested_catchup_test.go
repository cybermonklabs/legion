package main

import (
	"bufio"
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
	o, err := startCrStreamObserver(ctx, js, stream, stream, filter, out,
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
	got := crCatchUp(time.Now().UTC(), []*crStreamObserver{o}, 2*time.Second)
	if len(got) != 1 {
		t.Fatalf("%d warm observer records, want 1", len(got))
	}
	w := got[0]
	if w.TargetSeq != lastMatch || !w.CaughtUp || w.Missed || w.Error != "" || w.Filter != filter || w.CaughtUpAt.IsZero() {
		t.Fatalf("warm catch-up %+v; want target %d (the filter's last match, not the stream's last sequence %d), caught up, not missed", w, lastMatch, tail)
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
	got := crCatchUp(time.Now().UTC(), []*crStreamObserver{o}, 300*time.Millisecond)[0]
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
	go func() { done <- crCatchUp(at, []*crStreamObserver{o}, wait)[0] }()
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
	at, wait := time.Now().UTC(), 2*time.Second
	got := crCatchUp(at, []*crStreamObserver{held, free}, wait)
	if !got[0].Missed || got[0].Error == "" {
		t.Fatalf("the observer whose target read gets no answer: %+v; want a missed catch-up", got[0])
	}
	if !got[1].CaughtUp || got[1].TargetSeq != freeSeq || got[1].CaughtUpAt.After(at.Add(wait)) {
		t.Fatalf("the other observer: %+v; want caught up to %d within %s of %s, not after the first observer's bound", got[1], freeSeq, wait, at)
	}
}

type crHeldRow struct {
	w       io.Writer
	row     []byte
	release <-chan struct{}
	err     error
}

func (h crHeldRow) Write(p []byte) (int, error) {
	if bytes.Contains(p, h.row) {
		<-h.release
		if h.err != nil {
			return 0, h.err
		}
	}
	return h.w.Write(p)
}

var crNoSpace = errors.New("no space left on device")

func crObserveHeldRow(t *testing.T, ctx context.Context, js jetstream.JetStream, row string, failure error) (*crStreamObserver, func()) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "notifications.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	out := &crJSONL{path: file.Name(), f: file, w: bufio.NewWriter(crHeldRow{w: file, row: []byte(row), release: release, err: failure})}
	t.Cleanup(func() { _ = out.close() })
	o, err := startCrStreamObserver(ctx, js, crTestNotes, crTestNotes, "notes.fixture.*.checks", out,
		func(seq uint64, at time.Time, subject string, header nats.Header, b []byte) any {
			return crDecodeNotification(seq, at, subject, header, b)
		})
	if err != nil {
		t.Fatalf("attach the observer: %v", err)
	}
	t.Cleanup(o.stop)
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	return o, free
}

func TestAWarmCatchUpDuringWhichAWriteFailsIsUncoveredAtTheLastWrittenRow(t *testing.T) {
	t.Parallel()
	js, ctx := crNotificationStream(t)
	o, fail := crObserveHeldRow(t, ctx, js, "notes.fixture.pr2.checks", crNoSpace)
	written := crPublish(t, ctx, js, "notes.fixture.pr1.checks")
	crWritten(t, o, written)
	failed := crPublish(t, ctx, js, "notes.fixture.pr2.checks")
	target := crPublish(t, ctx, js, "notes.fixture.pr3.checks")
	at := time.Now().UTC()
	done := make(chan crBoundaryObserver, 1)
	go func() { done <- crCatchUp(at, []*crStreamObserver{o}, 500*time.Millisecond)[0] }()
	fail()
	got := <-done
	if got.TargetSeq != target || got.WrittenSeq != written || got.cut() != written {
		t.Fatalf("catch-up %+v; want target %d cut at sequence %d, the last row the output wrote before it failed on sequence %d", got, target, written, failed)
	}
	if got.covered() || got.FailedSeq != failed || got.WriteError == "" {
		t.Fatalf("catch-up %+v; want an uncovered observer whose record names the failed write of sequence %d", got, failed)
	}
}

func TestAWarmCatchUpIsUncoveredByAFailedWriteOnlyUpToItsTarget(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	for _, row := range []struct {
		name     string
		observer crBoundaryObserver
		covered  bool
		cut      uint64
	}{
		{"a failed write after the target", crBoundaryObserver{TargetSeq: 5, WrittenSeq: 5, CaughtUp: true, CaughtUpAt: at.Add(time.Second), FailedSeq: 6, WriteError: "no space left on device"}, true, 5},
		{"a failed write of the target", crBoundaryObserver{TargetSeq: 5, WrittenSeq: 4, Missed: true, FailedSeq: 5, WriteError: "no space left on device"}, false, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			o := row.observer
			o.Stream, o.Filter = crKVStream, crKVSubjectPrefix+">"
			if o.covered() != row.covered || o.cut() != row.cut || (len(o.problems(at)) == 0) != row.covered {
				t.Errorf("observer %+v: covered %t, cut %d, problems %q; want covered %t, cut %d", o, o.covered(), o.cut(), o.problems(at), row.covered, row.cut)
			}
		})
	}
}

func TestCIRequestedAColdCheckpointHoldsTheWrittenPositionAtItsTick(t *testing.T) {
	t.Parallel()
	js, ctx := crNotificationStream(t)
	o, free := crObserveHeldRow(t, ctx, js, "notes.fixture.pr3.checks", nil)
	crPublish(t, ctx, js, "notes.fixture.pr1.checks")
	written := crPublish(t, ctx, js, "notes.fixture.pr2.checks")
	crWritten(t, o, written)
	later := crPublish(t, ctx, js, "notes.fixture.pr3.checks")
	path := filepath.Join(t.TempDir(), "run.json")
	record := crRunRecord{Version: crEvidenceVersion}
	save := func() error { return crWriteJSON(path, &record) }
	onDisk := func(t *testing.T, tick time.Time, want uint64) {
		t.Helper()
		var saved crRunRecord
		if err := readJSONFile(path, &saved); err != nil {
			t.Fatal(err)
		}
		c := saved.ColdCheckpoint
		if !c.At.Equal(tick) || len(c.Observers) != 1 {
			t.Fatalf("run.json holds checkpoint %+v; want one observer at the tick %s", c, tick)
		}
		if got := c.Observers[0]; got.Stream != crTestNotes || got.TargetSeq != want || got.WrittenSeq != want || !got.CaughtUp || !got.CaughtUpAt.Equal(tick) || !got.covered() {
			t.Fatalf("checkpoint observer %+v; want sequence %d, the position written at the tick %s, as target and written position", got, want, tick)
		}
	}
	tick := time.Now().UTC()
	if err := crColdCheckpoint(&record, tick, []*crStreamObserver{o}, save); err != nil {
		t.Fatal(err)
	}
	onDisk(t, tick, written)
	free()
	crWritten(t, o, later)
	next := time.Now().UTC()
	if err := crColdCheckpoint(&record, next, []*crStreamObserver{o}, save); err != nil {
		t.Fatal(err)
	}
	onDisk(t, next, later)
}

func TestCIRequestedAnObserverFaultCountsAtTheTimeTheObserverDetectedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		detectedAfterO bool
		errors, after  int
	}{
		{"a fault detected before O and received after it", false, 2, 0},
		{"a fault detected after O", true, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			js, ctx := crNotificationStream(t)
			o := crStartNoteObserver(t, ctx, js, "notes.fixture.*.checks")
			t.Cleanup(o.stop)
			var end time.Time
			if row.detectedAfterO {
				end = time.Now().UTC()
			}
			o.cc.Stop()
			testwait.Until(t, "the observer to detect that its consumer stopped", func() (int, bool) {
				n := len(o.failed)
				return n, n == 1
			})
			if !row.detectedAfterO {
				end = time.Now().UTC()
			}
			record := crRunRecord{ObservationEnd: end, Errors: []string{"a fault before O"}}
			crForward(context.Background(), o.failed, func(f crFault) { crRecordFault(&record, f) })
			if len(record.Errors) != row.errors || record.Errors[0] != "a fault before O" || len(record.ErrorsAfterEnd) != row.after {
				t.Errorf("O %s: errors %q, after O %q; want %d errors, the first unchanged, and %d after O", end, record.Errors, record.ErrorsAfterEnd, row.errors, row.after)
			}
		})
	}
}
