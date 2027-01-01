//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestEveryMessageIsCopiedOnceThenItsRowThenThePlace(t *testing.T) {
	rig := newRig(t)
	a, b, other := rig.name(0), rig.name(1), rig.foreign()
	for _, session := range []string{a, b, other} {
		rig.list(session, "notifications.team.build")
	}
	var told sync.Map
	run := rig.runner(rig.start("first"), func(cfg *Config, d *Dependencies) {
		cfg.EmptyEvery = 100 * time.Millisecond
		d.Stored = func(session string, row native.FanoutRow) { told.Store(session, row) }
	})
	first := rig.mail(b, "first")
	held := rig.mail(b, "held")
	release := make(chan struct{})
	var releasing sync.Once
	defer releasing.Do(func() { close(release) })
	reached := make(chan struct{})
	run.holds.afterCopy = func(_ string, logSeq uint64) {
		if logSeq == held {
			close(reached)
			<-release
		}
	}
	run.begin()

	testwait.Until(t, "the held copy to be stored", func() (bool, bool) {
		select {
		case <-reached:
			return true, true
		default:
			return false, false
		}
	})
	passing := rig.mail(a, "passes the held copy")
	testwait.Until(t, "the other session's row", func() (uint64, bool) {
		row, _ := rig.row(a)
		return row.LogSeq, row.LogSeq == passing
	})
	places := run.Counts().Places
	testwait.Until(t, "a place written beside the held copy", func() (int64, bool) {
		now := run.Counts().Places
		return now, now > places || rig.place().LogSeq == held-1
	})
	if row, _ := rig.row(b); row.LogSeq != first {
		t.Fatalf("a row named message %d before its copy was answered, want %d", row.LogSeq, first)
	}
	if place := rig.place(); place.LogSeq >= held {
		t.Fatalf("the place passed message %d to %d before its copy was answered", held, place.LogSeq)
	}
	releasing.Do(func() { close(release) })

	both := rig.publish("notifications.team.build", "both")
	last := rig.mail(b, "last")
	place := rig.passed(last)
	want := map[string][]uint64{a: {passing, both}, b: {first, held, both, last}, other: nil}
	for session, sources := range want {
		copies := rig.copies(session)
		if got := sourcesOf(copies); !reflect.DeepEqual(got, sources) {
			t.Fatalf("copies of %s name messages %v, want %v once each in order", session, got, sources)
		}
		if len(copies) == 0 {
			continue
		}
		newest := copies[len(copies)-1]
		row, _ := rig.row(session)
		if row.Copy != newest.seq || row.LogSeq != newest.header.LogSeq || row.MessageID != newest.header.MessageID || row.List == nil || len(row.Steps) == 0 {
			t.Fatalf("row of %s = %+v, want its newest copy %d of message %d and its list", session, row, newest.seq, newest.header.LogSeq)
		}
	}
	if newest, _ := told.Load(b); newest == nil || newest.(native.FanoutRow).LogSeq != last {
		t.Fatalf("the slice told of %+v as the newest stored row, want message %d", newest, last)
	}
	bCopies := rig.copies(b)
	place = testwait.Until(t, "the mailbox place to reach the newest copy", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.MailboxSeq >= bCopies[len(bCopies)-1].seq
	})
	if place.MailboxSeq != bCopies[len(bCopies)-1].seq || place.NamedSeq != last || place.NamedLogID != rig.logID || place.LogAt == 0 || place.Began == nil {
		t.Fatalf("place = %+v, want the newest copy %d, its message %d and the slice's first place", place, bCopies[len(bCopies)-1].seq, last)
	}
	empty := testwait.Until(t, "a place that found nothing left to read", func() (int64, bool) {
		at := rig.place().EmptyAt
		return at, at != 0
	})
	testwait.Until(t, "the unmoved place to be written again", func() (native.FanoutPlace, bool) {
		again := rig.place()
		return again, again.EmptyAt > empty && again.LogSeq == last
	})

	if _, answer, err := rig.states.TakeOwner(rig.ctx, rig.slice, "second", rig.owner().Revision); err != nil {
		t.Fatalf("a second claim: %+v %v", answer, err)
	}
	rig.mail(a, "after the claim")
	if err := testwait.Receive(t, "the slice to end with its claim", run.ended); !errors.Is(err, ErrClaimLost) {
		t.Fatalf("a slice whose claim another process took ended with %v, want %v", err, ErrClaimLost)
	}
	if place := rig.place(); place.LogSeq != last {
		t.Fatalf("a slice without its claim moved the place to %d, want %d", place.LogSeq, last)
	}
}

func TestARunningOwnerWritesItsWholeRowBackOverAnOlderOne(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	start := rig.start("first")
	owed := native.FanoutListID{LogSeq: 1, WriteID: writeID(1)}
	answer, err := rig.states.WriteRow(rig.ctx, rig.slice, session, native.FanoutRow{LogID: rig.logID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	start.Rows = map[string]Row{session: {Revision: answer.Seq, Row: native.FanoutRow{
		LogID: rig.logID, FromChange: 1, FromListLogSeq: 1, RemovalSeq: 1, ReadyOwed: &owed, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: 1, StoredAt: 1},
	}}}
	run := rig.runner(start, nil)
	run.begin()
	rig.list(session)
	first := rig.mail(session, "first")
	rig.passed(first)
	older, _ := rig.row(session)
	older.FromChange, older.FromListLogSeq, older.RemovalSeq, older.ReadyOwed, older.SubagentBeforeList = 0, 0, 0, nil, nil
	rig.list(session, "notifications.team.build")
	second := rig.mail(session, "second")
	rig.passed(second)
	confirmed, revision := rig.row(session)

	writes := rig.watch(rig.rowKey(session))
	restored := rig.put(rig.rowKey(session), older)
	third := rig.mail(session, "third")
	if expected := writes.next(); expected != 0 {
		t.Fatalf("the restore came with the condition %d", expected)
	}
	if expected := writes.next(); expected != revision {
		t.Fatalf("the first write after the restore is conditioned on %d, want the slice's own %d", expected, revision)
	}
	back := writes.message()
	if expected := conditionOf(back); expected != restored {
		t.Fatalf("the row was written back on revision %d, want the revision %d just read", expected, restored)
	}
	written, err := native.DecodeFanoutRow(back.Data)
	if err != nil {
		t.Fatal(err)
	}
	place := rig.passed(third)
	row, _ := rig.row(session)
	copies := rig.copies(session)
	if got := sourcesOf(copies); !reflect.DeepEqual(got, []uint64{first, second, third}) {
		t.Fatalf("the mailbox names messages %v after the restore, want no gap and no repeat of %v", got, []uint64{first, second, third})
	}
	if newest := copies[len(copies)-1]; written.Copy != newest.seq || written.LogSeq != third {
		t.Fatalf("the row went back to copy %d of message %d, want copy %d of message %d", written.Copy, written.LogSeq, newest.seq, third)
	}
	wanted := confirmed
	wanted.Copy, wanted.StoredAt, wanted.MessageID, wanted.LogSeq, wanted.LogTime = written.Copy, written.StoredAt, written.MessageID, written.LogSeq, written.LogTime
	wanted.Steps = append([]uint64{confirmed.Copy}, confirmed.Steps...)
	if !reflect.DeepEqual(row, wanted) {
		t.Fatalf("the row written back lost state beside its numbers:\n got %+v\nwant %+v", row, wanted)
	}
	if older := run.Counts().OlderRows; older != 1 {
		t.Fatalf("the slice counted %d older rows, want the one restored", older)
	}
	if place.LogSeq != third {
		t.Fatalf("the place stands at %d, want %d", place.LogSeq, third)
	}

	foreign := row
	list := *row.List
	list.LogSeq += 50
	foreign.List = &list
	rig.put(rig.rowKey(session), foreign)
	rig.mail(session, "fourth")
	if err := testwait.Receive(t, "the slice to end at a row it did not write", run.ended); !errors.Is(err, ErrRowContradicts) {
		t.Fatalf("a slice over a newer row ended with %v, want %v", err, ErrRowContradicts)
	}
}

func TestACopyNumberAboveTheMailboxesStopsTheSliceUntilTheyReachIt(t *testing.T) {
	rig := newRig(t)
	ahead, other := rig.name(0), rig.name(1)
	listed := rig.list(ahead)
	rig.list(other)
	start := rig.start("first")
	const known = 5
	start.Rows = map[string]Row{ahead: rig.store(ahead, native.FanoutRow{
		Copy: known, StoredAt: time.Now().UnixNano(), MailboxID: rig.mailboxID, MessageID: messageID, LogID: rig.logID, LogSeq: 1, LogTime: 1, Change: 1, Steps: []uint64{0},
	})}
	run := rig.runner(start, nil)
	run.begin()
	owed := rig.mail(ahead, "owed")
	stopped := testwait.Until(t, "the reason why the place stands", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.Stopped != nil
	})
	if stopped.Stopped.Cause != native.FanoutStopLossLook || stopped.LogSeq != listed-1 {
		t.Fatalf("the place stands at %d for %+v, want %d for %s", stopped.LogSeq, stopped.Stopped, listed-1, native.FanoutStopLossLook)
	}
	waits := rig.mail(other, "waits")
	places, later := run.Counts().Places, rig.name(2)
	list := rig.list(later)
	testwait.Until(t, "the row of a list entry after the waiting message", func() (*native.FanoutListEntry, bool) {
		row, _ := rig.row(later)
		return row.List, row.List != nil && row.List.LogSeq == list
	})
	if got := rig.copies(other); len(got) != 0 || run.Counts().Places != places || rig.place().Stopped.Since != stopped.Stopped.Since {
		t.Fatalf("a stopped slice wrote %d copies and %d places, with since %d, want none and %d", len(got), run.Counts().Places-places, rig.place().Stopped.Since, stopped.Stopped.Since)
	}
	rig.fillMailboxes(ahead, known)
	place := rig.passed(waits)
	if place.Stopped != nil {
		t.Fatalf("the place moved to %d and still says %+v", place.LogSeq, place.Stopped)
	}
	if got := sourcesOf(rig.copies(ahead)[1:]); !reflect.DeepEqual(got, []uint64{owed}) {
		t.Fatalf("the stopped copy names messages %v, want %v", got, []uint64{owed})
	}
}

func TestASessionGoesOnBehindANewestCopyWhoseHeaderIsBroken(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	run := rig.runner(rig.start("first"), nil)
	run.begin()
	first := rig.mail(session, "first")
	rig.passed(first)
	broken := rig.send(&nats.Msg{Subject: rig.mailbox(session), Data: []byte("damaged")})
	owed := rig.mail(session, "owed")
	if place := rig.passed(owed); place.Stopped != nil || rig.hasMark(session) {
		t.Fatalf("behind a copy whose header is broken the place says %+v and the session is marked %t, want neither a stop nor a mark", place.Stopped, rig.hasMark(session))
	}
	rig.drop(native.MailboxStream, broken)
	copies := rig.copies(session)
	if got := sourcesOf(copies); !reflect.DeepEqual(got, []uint64{first, 0, owed}) || copies[1].header.MailboxBefore != broken || rig.gapAt(copies[1].seq).Reason != native.FanoutGapRowLost {
		t.Fatalf("the mailbox holds %+v, want message %d, a gap for a lost row behind copy %d, and message %d", copies, first, broken, owed)
	}
	if missing := run.Counts().MissingCopies; missing != 1 {
		t.Fatalf("%d copies count as missing, want the broken one", missing)
	}
}

type refusedRows struct {
	State
	ends  atomic.Bool
	tries atomic.Int64
}

func (r *refusedRows) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (state.Answer, error) {
	if r.ends.Load() {
		return r.State.WriteRow(ctx, slice, session, row, revision)
	}
	r.tries.Add(1)
	return state.Answer{Outcome: state.Unknown}, errors.New("the store takes no row")
}

func TestARefusedRowIsLoggedAndWrittenAgainAfterAPause(t *testing.T) {
	const pause = 200 * time.Millisecond
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	rows := &refusedRows{State: rig.states}
	run := rig.runner(rig.start("first"), func(cfg *Config, d *Dependencies) { cfg.RetryEvery, d.State = pause, rows })
	began := time.Now()
	run.begin()
	mail := rig.mail(session, "whose row is refused")
	testwait.Until(t, "the third try", func() (int64, bool) {
		tries := rows.tries.Load()
		return tries, tries >= 3
	})
	if took := time.Since(began); took < 2*pause {
		t.Fatalf("three tries of a refused row took %s, want a pause of %s between them", took, pause)
	}
	if lines := logged.Lines("a row is not stored"); !strings.Contains(lines, "the store takes no row") {
		t.Fatalf("the log says %q of a refused row, want the store's answer", lines)
	}
	rows.ends.Store(true)
	rig.passed(mail)
}

func TestASessionWhoseNewestCopyEndedGetsItsNextOne(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	first := rig.runner(rig.take("first"), rig.copiesEndAtOnce)
	first.begin()
	rig.passed(rig.mail(session, "ends by its age"))
	ended := rig.copies(session)[0].seq
	rig.endMailboxes()
	writes := rig.watchMail(session)
	next := rig.mail(session, "after three days")
	if got := []uint64{writes.next(), writes.next()}; !reflect.DeepEqual(got, []uint64{ended, 0}) {
		t.Fatalf("the writes after the ended copy %d are conditioned on %v, want its own number and then the 0 that the refusal names", ended, got)
	}
	rig.passed(next)
	copies := rig.copies(session)
	if len(copies) != 1 || copies[0].header.LogSeq != next || copies[0].header.MailboxBefore != ended || copies[0].header.Kind != native.SessionMailCopyKindMessage {
		t.Fatalf("the mailbox holds %+v, want the one copy of message %d, which names the ended copy %d as the one before it", copies, next, ended)
	}
	first.stop()

	ended = copies[0].seq
	rig.endMailboxes()
	second := rig.runner(rig.take("second"), rig.copiesEndAtOnce)
	second.begin()
	last := rig.mail(session, "to a new owner")
	if got := writes.next(); got != 0 {
		t.Fatalf("a new owner conditions the write after the ended copy %d on %d, want the 0 that it has read", ended, got)
	}
	rig.passed(last)
	copies = rig.copies(session)
	if len(copies) != 1 || copies[0].header.LogSeq != last || copies[0].header.MailboxBefore != ended || copies[0].header.Kind != native.SessionMailCopyKindMessage {
		t.Fatalf("the mailbox holds %+v, want the one copy of message %d, which names the ended copy %d as the one before it", copies, last, ended)
	}
}

type laggingWriter struct {
	Writer
	lags       atomic.Bool
	conditions chan uint64
}

func (w *laggingWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	if w.lags.CompareAndSwap(true, false) {
		done(copywrite.Result{Copy: c, Cause: copywrite.LowerNumber, Answer: copywrite.Answer{Outcome: copywrite.Unknown}})
		return
	}
	w.Writer.Send(c, m, done)
}

func (w *laggingWriter) Recover(session string, before uint64, at int64, condition uint64) bool {
	w.conditions <- condition
	return w.Writer.Recover(session, before, at, condition)
}

func TestARefusalOfALaggingLeaderIsRepeatedOnTheOwnNumber(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	lagging := &laggingWriter{conditions: make(chan uint64, 4)}
	run := rig.runner(rig.start("first"), func(_ *Config, d *Dependencies) {
		lagging.Writer = d.Writer
		d.Writer = lagging
	})
	run.begin()
	first := rig.mail(session, "first")
	rig.passed(first)
	own := rig.copies(session)[0].seq
	lagging.lags.Store(true)
	second := rig.mail(session, "second")
	if got := testwait.Receive(t, "the writer to be told of the copy that stands", lagging.conditions); got != own {
		t.Fatalf("after a refusal by a leader that lags the next write is conditioned on %d, want the copy %d that stands", got, own)
	}
	place := rig.passed(second)
	if got := sourcesOf(rig.copies(session)); place.Stopped != nil || !reflect.DeepEqual(got, []uint64{first, second}) {
		t.Fatalf("the mailbox names messages %v and the place says %+v, want %v and no stop", got, place.Stopped, []uint64{first, second})
	}
}

type unreadyWriter struct {
	Writer
	cause        copywrite.Cause
	fails, ready atomic.Bool
	calls        chan string
}

func (w *unreadyWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	if w.fails.CompareAndSwap(true, false) {
		w.ready.Store(false)
		w.calls <- "a copy that fails"
		done(copywrite.Result{Copy: c, Cause: w.cause, Answer: copywrite.Answer{Outcome: copywrite.Unknown}})
		return
	}
	w.calls <- "a copy"
	w.Writer.Send(c, m, done)
}

func (w *unreadyWriter) Known(session string, seq uint64, at int64) bool {
	if !w.ready.Swap(true) {
		w.calls <- "Known, not taken"
		return false
	}
	w.calls <- "Known"
	return w.Writer.Known(session, seq, at)
}

func (w *unreadyWriter) Recover(session string, before uint64, at int64, condition uint64) bool {
	if !w.ready.Swap(true) {
		w.calls <- "Recover, not taken"
		return false
	}
	w.calls <- "Recover"
	return w.Writer.Recover(session, before, at, condition)
}

func TestANumberThatTheWriterDidNotTakeIsToldAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause copywrite.Cause
		want  []string
	}{
		{"at the first copy", copywrite.NoCause, []string{"Known, not taken", "a copy", "Known", "a copy"}},
		{"after a missing answer", copywrite.NoAnswer, []string{"Known", "a copy that fails", "Known, not taken", "Known", "a copy", "a copy"}},
		{"after a lower number", copywrite.LowerNumber, []string{"Known", "a copy that fails", "Recover, not taken", "Recover", "a copy", "a copy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(t)
			rig.begun()
			session := rig.name(0)
			rig.list(session)
			first := rig.runner(rig.take("first"), nil)
			first.begin()
			one := rig.mail(session, "one")
			rig.passed(one)
			first.stop()
			writer := &unreadyWriter{cause: tc.cause, calls: make(chan string, 16)}
			writer.fails.Store(tc.cause != copywrite.NoCause)
			writer.ready.Store(tc.cause != copywrite.NoCause)
			var marks <-chan marked
			second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) {
				marks = tellMarks(d)
				writer.Writer = d.Writer
				d.Writer = writer
			})
			second.begin()
			two := rig.mail(session, "two")
			if tc.cause == copywrite.NoAnswer {
				rig.giveOwed(second, testwait.Receive(t, "the mark of the session without an answer", marks))
				testwait.Until(t, "the end of the mark", func() (bool, bool) {
					stands := rig.hasMark(session)
					return stands, !stands
				})
			}
			rig.passed(two)
			three := rig.mail(session, "three")
			rig.passed(three)
			second.stop()
			close(writer.calls)
			var calls []string
			for call := range writer.calls {
				calls = append(calls, call)
			}
			if !reflect.DeepEqual(calls, tc.want) {
				t.Errorf("the slice called the writer for %q, want %q", calls, tc.want)
			}
			if got := sourcesOf(rig.copies(session)); !reflect.DeepEqual(got, []uint64{one, two, three}) {
				t.Errorf("the mailbox names messages %v, want each of %v once", got, []uint64{one, two, three})
			}
		})
	}
}

func TestASetBackLogReadingGoesOnOnlyUnderItsClaim(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	run := rig.runner(rig.start("first"), nil)
	run.begin()
	first := rig.mail(session, "first")
	rig.passed(first)
	setBack := func() {
		t.Helper()
		other, err := logread.OpenDurable(rig.ctx, rig.js, bus.Stream, topology.FanoutLogReaderName(rig.slice), 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = other.Close() })
	}
	setBack()
	second := rig.mail(session, "second")
	rig.passed(second)
	if got := sourcesOf(rig.copies(session)); !reflect.DeepEqual(got, []uint64{first, second}) {
		t.Fatalf("after its reading was set back the slice copied messages %v, want %v once each in order", got, []uint64{first, second})
	}
	testwait.Until(t, "the place to have nothing further to say", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.EmptyAt != 0 && place.LogSeq == second && place.MailboxSeq == 2
	})
	if _, answer, err := rig.states.TakeOwner(rig.ctx, rig.slice, "second", rig.owner().Revision); err != nil {
		t.Fatalf("a second claim: %+v %v", answer, err)
	}
	setBack()
	if err := testwait.Receive(t, "the slice to end at a reading that is no longer its own", run.ended); !errors.Is(err, ErrClaimLost) {
		t.Fatalf("a slice whose reading and claim another process took ended with %v, want %v", err, ErrClaimLost)
	}
}
