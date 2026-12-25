package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	seal, err := crTestSealer(t, 2*time.Second).boundary(crSealKindWarm, []*crStreamObserver{o}, func(time.Time) {}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := seal.Observers
	if len(got) != 1 {
		t.Fatalf("%d warm observer records, want 1", len(got))
	}
	w := got[0]
	if w.TargetSeq != lastMatch || !w.CaughtUp || w.Missed || w.Error != "" || w.Filter != filter {
		t.Fatalf("warm catch-up %+v; want target %d (the filter's last match, not the stream's last sequence %d), caught up, not missed", w, lastMatch, tail)
	}
}

func crTestSealer(t *testing.T, bound time.Duration) *crSealer {
	t.Helper()
	s, err := newCrSealer(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.bound = bound
	return s
}

func TestABoundaryTargetHoldsEveryRevisionStoredByItsMoment(t *testing.T) {
	t.Parallel()
	js, ctx := crNotificationStream(t)
	o := crStartNoteObserver(t, ctx, js, "notes.fixture.*.checks")
	t.Cleanup(o.stop)
	crWritten(t, o, crPublish(t, ctx, js, "notes.fixture.pr1.checks"))
	s := crTestSealer(t, 2*time.Second)
	var stored uint64
	s.now = sync.OnceValue(func() time.Time {
		stored = crPublish(t, ctx, js, "notes.fixture.pr2.checks")
		return time.Now().UTC()
	})
	seal, err := s.boundary(crSealKindWarm, []*crStreamObserver{o}, func(time.Time) {}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := seal.Observers[0]; got.cut() < stored || !got.covers(seal.At) {
		t.Fatalf("boundary %+v; want sequence %d, stored before the seal's moment, inside its cut and written", got, stored)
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
	seal, err := crTestSealer(t, 300*time.Millisecond).boundary(crSealKindWarm, []*crStreamObserver{o}, func(time.Time) {}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := seal.Observers[0]
	if got.TargetSeq != unwritten || got.CaughtUp || !got.Missed {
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
	s := crTestSealer(t, wait)
	s.now = func() time.Time { return at }
	done := make(chan crBoundaryObserver, 1)
	go func() {
		seal, _ := s.boundary(crSealKindWarm, []*crStreamObserver{o}, func(time.Time) {}, "")
		done <- seal.Observers[0]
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
	seal, err := crTestSealer(t, wait).boundary(crSealKindWarm, []*crStreamObserver{held, free}, func(time.Time) {}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := seal.Observers
	if !got[0].Missed || got[0].Error == "" {
		t.Fatalf("the observer whose target read gets no answer: %+v; want a missed catch-up", got[0])
	}
	if !got[1].CaughtUp || got[1].TargetSeq != freeSeq || !got[1].covers(seal.At) {
		t.Fatalf("the other observer: %+v; want caught up to %d and covering %s, whatever the first observer's target read did", got[1], freeSeq, crTimeText(seal.At))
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
	s := crTestSealer(t, 500*time.Millisecond)
	s.now = func() time.Time { return at }
	done := make(chan crBoundaryObserver, 1)
	go func() {
		seal, _ := s.boundary(crSealKindWarm, []*crStreamObserver{o}, func(time.Time) {}, "")
		done <- seal.Observers[0]
	}()
	fail()
	got := <-done
	if got.TargetSeq != target || got.WrittenSeq != written || got.cut() != written {
		t.Fatalf("catch-up %+v; want target %d cut at sequence %d, the last row the output wrote before it failed on sequence %d", got, target, written, failed)
	}
	if got.covers(at) {
		t.Fatalf("catch-up %+v; want an uncovered observer", got)
	}
	if sealed := out.sealed(time.Now().UTC(), time.Now().Add(time.Second), time.Now).source(crFileNotifications); sealed.Error == "" || sealed.Failed.IsZero() || sealed.Lines != 1 {
		t.Fatalf("the output's seal entry %+v; want its failed write and time, and only the row written before it", sealed)
	}
}

func TestCIRequestedAStalledWriteOfTheFirstRevisionAfterWLeavesTheWarmFailuresFinal(t *testing.T) {
	t.Parallel()
	const stood, open, after = 1_000_069, 1_000_070, 1_000_071
	e := crPreflightEvidence("fixed")
	w := e.run.WarmEnd
	e.kv = slices.DeleteFunc(e.kv, func(x crKVEntry) bool { return x.T.After(w) })
	e.rev = uint64(len(e.kv))
	if slices.ContainsFunc(e.kv, func(x crKVEntry) bool { return x.Rev > e.rev }) {
		t.Fatal("the revisions stored by W are not the stream's first ones, so the observer would see a gap")
	}
	e.request(stood, w.Add(-12*time.Minute))
	e.request(open, w.Add(-3*time.Minute))
	e.record(after, w.Add(5*time.Second))
	dir := e.write(t)
	out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), crFixtureKey(after))
	t.Cleanup(func() { _ = out.close() })
	kv, _ := e.sorted()
	o := crKVFed(t, e.rev, out, nil, kv)
	t.Cleanup(release)
	<-entered
	observed := o.snapshot(w, time.Now().Add(500*time.Millisecond), true)
	e.appendRecord(func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }, e.recordRows(), w, w.Add(crCatchUpBound))
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
	if err != nil {
		t.Fatal(err)
	}
	seal, err := crSealAt(sealer, crSealKindWarm, w, append([]crBoundaryObserver{observed}, e.catchUp(dir, e.warmObservers[1:], w)...), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crSealWarm(dir, seal); err != nil {
		t.Fatal(err)
	}
	view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(view.Warm.Invalid, func(r string) bool { return strings.Contains(r, "observer "+crKVStream) }) {
		t.Errorf("frozen warm reasons %q; the KV observer %+v wrote every revision stored by W, so its stalled write of a later one makes nothing INVALID", view.Warm.Invalid, observed)
	}
	crRequirePhase(t, view.Warm, "FAIL")
	if entry := crEntryOf(t, view.Warm, crKeyVerify, stood); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
		t.Errorf("frozen warm entry %+v; unanswered through its ten minutes before W, which the KV observer wrote whole, it stands", entry)
	}
	if entry := crEntryOf(t, view.Warm, crKeyVerify, open); entry.Outcome != "open_at_end" || !entry.Final {
		t.Errorf("frozen warm entry %+v; open at W in a valid warm phase, its failure is final", entry)
	}
}

func TestCIRequestedAKVRowStoredAfterWAndWrittenBeforeTheCaptureCoversW(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stalled bool
	}{
		{"the next revision, also stored after W, stalls in its write", true},
		{"the next revision, also stored after W, has not reached the observer", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const stood, open, first, second = 1_000_072, 1_000_073, 1_000_074, 1_000_075
			e := crPreflightEvidence("fixed")
			w := e.run.WarmEnd
			e.kv = slices.DeleteFunc(e.kv, func(x crKVEntry) bool { return x.T.After(w) })
			e.rev = uint64(len(e.kv))
			if slices.ContainsFunc(e.kv, func(x crKVEntry) bool { return x.Rev > e.rev }) {
				t.Fatal("the revisions stored by W are not the stream's first ones, so the observer would see a gap")
			}
			e.request(stood, w.Add(-12*time.Minute))
			e.request(open, w.Add(-3*time.Minute))
			e.record(first, w.Add(5*time.Second))
			e.record(second, w.Add(6*time.Second))
			dir := e.write(t)
			file, err := os.Create(filepath.Join(dir, crFileKV))
			if err != nil {
				t.Fatal(err)
			}
			enteredFirst, enteredSecond := make(chan struct{}, 1), make(chan struct{}, 1)
			holdFirst, holdSecond := make(chan struct{}), make(chan struct{})
			releaseFirst, releaseSecond := sync.OnceFunc(func() { close(holdFirst) }), sync.OnceFunc(func() { close(holdSecond) })
			out := newCrJSONL(file.Name(), file, crStallOn{w: crStallOn{w: file, row: []byte(crFixtureKey(second)), entered: enteredSecond, release: holdSecond},
				row: []byte(crFixtureKey(first)), entered: enteredFirst, release: holdFirst})
			t.Cleanup(func() { _ = out.close() })
			kv, _ := e.sorted()
			if !row.stalled {
				kv = kv[:len(kv)-1]
			}
			o := crKVFed(t, e.rev, out, nil, kv)
			t.Cleanup(releaseSecond)
			t.Cleanup(releaseFirst)
			<-enteredFirst
			observed := o.snapshot(w, time.Now().Add(500*time.Millisecond), true)
			releaseFirst()
			crWritten(t, o, e.rev-1)
			if row.stalled {
				<-enteredSecond
			}
			e.appendRecord(func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }, e.recordRows(), w, w.Add(crCatchUpBound))
			sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
			if err != nil {
				t.Fatal(err)
			}
			seal, err := crSealAt(sealer, crSealKindWarm, w, append([]crBoundaryObserver{observed}, e.catchUp(dir, e.warmObservers[1:], w)...), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := crSealWarm(dir, seal); err != nil {
				t.Fatal(err)
			}
			view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(view.Warm.Invalid, func(r string) bool { return strings.Contains(r, "observer "+crKVStream) }) {
				t.Errorf("frozen warm reasons %q; the W seal's kv.jsonl holds every revision through %d, stored 5 s after W, so it covers W", view.Warm.Invalid, e.rev-1)
			}
			crRequirePhase(t, view.Warm, "FAIL")
			if entry := crEntryOf(t, view.Warm, crKeyVerify, open); entry.Outcome != "open_at_end" || !entry.Final {
				t.Errorf("frozen warm entry %+v; open at W in a valid warm phase, its failure is final", entry)
			}
		})
	}
}

func crKVFed(t *testing.T, target uint64, out, rows *crJSONL, kv []crKVEntry) *crStreamObserver {
	t.Helper()
	_, uri := testnats.Start(t)
	js, ctx := crStreamsAt(t, uri)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "CIREQUESTEDKV", Subjects: []string{"kv.>"}, FirstSeq: target, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if target != 0 {
		if last := crPublish(t, ctx, js, "kv.target"); last != target {
			t.Fatalf("the stream's last sequence is %d, want %d", last, target)
		}
	}
	o := newCrStreamObserver(crKVStream, stream, true, out, rows, nil)
	o.conn = js.Conn()
	o.filter = crKVSubjectPrefix + ">"
	t.Cleanup(func() {
		o.closeChannel()
		<-o.done
	})
	for _, row := range kv {
		o.send(crObserved{seq: row.Rev, stored: row.T, line: row})
	}
	return o
}

func TestCIRequestedAWriteCompletedInsideTheBoundIsCreditedWhateverTheSealSawOfIt(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	hold := testnats.StartReplyHold(t, uri)
	js, ctx := crStreamsAt(t, hold.URL(), crTestNotes)
	out, entered, release := crStalledWriter(t, filepath.Join(t.TempDir(), crFileNotifications), "pr2")
	t.Cleanup(func() { _ = out.close() })
	o, err := startCrStreamObserver(ctx, js, crTestNotes, crTestNotes, "notes.fixture.*.checks", out, nil, crDecodeNote)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.stop)
	t.Cleanup(release)
	crWritten(t, o, crPublish(t, ctx, js, "notes.fixture.pr1.checks"))
	second := crPublish(t, ctx, js, "notes.fixture.pr2.checks")
	<-entered
	withheld := hold.Hold("$JS.API.STREAM.MSG.GET." + crTestNotes).Withheld()
	at := time.Now().UTC()
	done := make(chan crBoundaryObserver, 1)
	go func() { done <- o.snapshot(at, at.Add(time.Second), true) }()
	<-withheld
	release()
	crWritten(t, o, second)
	if got := <-done; got.WrittenSeq != second || got.cut() != second {
		t.Errorf("observer %+v; its write of sequence %d completed inside the bound while the target read went unanswered, after any reading the seal took of its position, so the seal holds it written and does not cut it", got, second)
	}
}
