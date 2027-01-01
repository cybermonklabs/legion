//go:build natslive && unix

package slice

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestACopyThatLandsAfterTheTakeoversReadingIsNotWrittenAgain(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	known, fresh := rig.name(0), rig.name(1)
	rig.list(known)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	one := rig.mail(known, "one")
	rig.passed(one)
	first.stop()
	standing := rig.copies(known)[0].seq
	rig.list(fresh)
	underWay := map[string]uint64{known: rig.mail(known, "under way"), fresh: rig.mail(fresh, "under way to a session without a row")}

	second := rig.runner(rig.take("second"), nil)
	reads, landed := make(chan string, len(underWay)), make(chan struct{})
	var landing sync.Once
	defer landing.Do(func() { close(landed) })
	second.holds.beforeNewest = func(session string) {
		reads <- session
		<-landed
	}
	second.begin()
	for range underWay {
		testwait.Receive(t, "the read of a session's newest copy", reads)
	}
	testwait.Until(t, "the new owner to have both messages", func() (int64, bool) {
		read := second.Counts().Read
		return read, read == 3
	})
	late := map[string]uint64{
		known: rig.storedCopy(known, standing, underWay[known], strings.Repeat("ab", 32)),
		fresh: rig.storedCopy(fresh, 0, underWay[fresh], strings.Repeat("cd", 32)),
	}
	landing.Do(func() { close(landed) })
	rig.passed(underWay[fresh])
	for session, want := range map[string][]uint64{known: {one, underWay[known]}, fresh: {underWay[fresh]}} {
		if got := sourcesOf(rig.copies(session)); !slices.Equal(got, want) {
			t.Fatalf("a former owner's copy landed after the takeover's reading, and its message was copied again: %s has copies of %v, want %v", session, got, want)
		}
		if row, _ := rig.row(session); row.Copy != late[session] || row.LogSeq != underWay[session] {
			t.Fatalf("the row of %s is at copy %d of message %d, want the landed copy %d of message %d", session, row.Copy, row.LogSeq, late[session], underWay[session])
		}
	}
}

type sendHook struct {
	Writer
	before func(c route.Copy)
}

func (h sendHook) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	h.before(c)
	h.Writer.Send(c, m, done)
}

func TestACopyUnderAnEarlierLogServesItsMessageUnderThePresentOne(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	var next atomic.Bool
	sending, landed := make(chan route.Copy), make(chan struct{})
	var landing sync.Once
	defer landing.Do(func() { close(landed) })
	run := rig.runner(rig.take("first"), func(_ *Config, d *Dependencies) {
		d.Writer = sendHook{Writer: d.Writer, before: func(c route.Copy) {
			if next.Swap(false) {
				sending <- c
				<-landed
			}
		}}
	})
	run.begin()
	one := rig.mail(session, "one")
	rig.passed(one)
	next.Store(true)
	served := rig.mail(session, "copied under an earlier log")
	owed := testwait.Receive(t, "the copy of the second message", sending)
	below := rig.copies(session)[0]
	header := below.header
	header.MailboxBefore, header.LogSeq, header.MessageID = below.seq, served, owed.MessageID
	header.LogID, header.LogTime = look.Identity{Stream: "stream-before", Loss: id.New()}.String(), header.LogTime-1
	landedAt := rig.storedAs(session, header)
	landing.Do(func() { close(landed) })
	rig.passed(served)
	row, _ := rig.row(session)
	if got := (look.Known{LogID: row.LogID, Seq: row.LogSeq, StoredAt: row.LogTime}); row.Copy != landedAt || row.Gap || got != (look.Known{LogID: rig.logID, Seq: served, StoredAt: rig.storedAt(bus.Stream, served).UnixNano()}) {
		t.Errorf("message %d stands as copy %d under an earlier log, and the row is at copy %d of %+v, want that copy of the message as the present log %s holds it", served, landedAt, row.Copy, got, rig.logID)
	}
	later := rig.mail(session, "later")
	rig.passed(later)
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{one, served, later}) {
		t.Fatalf("the session has copies of %v, want one of each of %v", got, []uint64{one, served, later})
	}
}

type rowHook struct {
	State
	before func(ctx context.Context, row native.FanoutRow)
}

func (h rowHook) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (state.Answer, error) {
	h.before(ctx, row)
	return h.State.WriteRow(ctx, slice, session, row, revision)
}

func TestTheNextOwnerFindsTheCopyBelowAGap(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	first := rig.runner(rig.start("first"), nil)
	first.begin()
	rig.passed(rig.mail(session, "one"))
	first.stop()
	rig.forgetRow(session)
	underWay := rig.mail(session, "under way")

	second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) {
		d.State = rowHook{State: d.State, before: func(ctx context.Context, _ native.FanoutRow) { <-ctx.Done() }}
	})
	reads, landed := make(chan struct{}, 1), make(chan struct{})
	var landing sync.Once
	defer landing.Do(func() { close(landed) })
	second.holds.beforeNewest = func(string) {
		reads <- struct{}{}
		<-landed
	}
	second.begin()
	testwait.Receive(t, "the read of the session's newest copy", reads)
	rig.storedCopy(session, rig.copies(session)[0].seq, underWay, strings.Repeat("ab", 32))
	landing.Do(func() { close(landed) })
	testwait.Until(t, "the gap of the second owner", func() (int, bool) {
		gaps := len(gapsOf(t, rig, session))
		return gaps, gaps == 1
	})
	second.stop()

	third := rig.runner(rig.take("third"), nil)
	reading := make(chan struct{})
	defer close(reading)
	third.holds.beforeMail = func(uint64) { <-reading }
	third.begin()
	rig.passed(underWay)
	if made, gaps := rig.madeOf(session, underWay), gapsOf(t, rig, session); made != 1 || len(gaps) != 1 {
		t.Fatalf("the newest entry was a gap that names no message, and the next owner left %d copies of message %d and %d gaps, want one of each", made, underWay, len(gaps))
	}
	if row, _ := rig.row(session); row.LogSeq != underWay || !row.Gap {
		t.Fatalf("the row is at message %d, a gap: %t, want the gap with message %d", row.LogSeq, row.Gap, underWay)
	}
}

func TestAWrongAnswerHidesNoEntryOfAMailbox(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, other := rig.name(0), rig.name(1)
	rig.list(session)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	one := rig.mail(session, "one")
	rig.passed(one)
	first.stop()
	two := rig.mail(session, "two")
	late := rig.storedCopy(session, rig.copies(session)[0].seq, two, strings.Repeat("ab", 32))
	word := rig.storedKind(native.SessionMailCopyKindProjectRemoved, session, late, one, strings.Repeat("cd", 32))
	rig.storedCopy(other, 0, one, strings.Repeat("ef", 32))

	const prefix, get = "standin.API", "$JS.API.STREAM.MSG.GET." + native.MailboxStream
	var tailRead, crossed, missed atomic.Bool
	sub, err := rig.conn.Subscribe(prefix+".>", func(req *nats.Msg) {
		target, asked := "$JS.API"+strings.TrimPrefix(req.Subject, prefix), string(req.Data)
		switch {
		case target == get && strings.Contains(asked, session+".") && !(crossed.Load() && tailRead.Load()):
			crossed.Store(true)
			_ = rig.conn.PublishRequest(get, req.Reply, []byte(strings.ReplaceAll(asked, session+".", other+".")))
		case target == get && asked == fmt.Sprintf(`{"seq":%d}`, late) && !tailRead.CompareAndSwap(false, true) && missed.CompareAndSwap(false, true):
			_ = req.Respond([]byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`))
		default:
			_ = rig.conn.PublishRequest(target, req.Reply, req.Data)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	mailboxes, err := jetstream.NewWithAPIPrefix(rig.conn, prefix)
	if err != nil {
		t.Fatal(err)
	}
	second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) { d.Mailboxes = mailboxes })
	reading := make(chan struct{})
	defer close(reading)
	second.holds.beforeMail = func(uint64) { <-reading }
	second.begin()
	rig.passed(two)
	if made := rig.madeOf(session, two); made != 1 || !crossed.Load() || !missed.Load() {
		t.Errorf("a read of the newest entry got another session's (%t), the first read of the copy below it found nothing (%t), and the slice left %d copies of its message, want one", crossed.Load(), missed.Load(), made)
	}
	if row, _ := rig.row(session); row.Copy != word || row.LogSeq != two {
		t.Fatalf("the row is at entry %d with message %d, want the word's entry %d with message %d", row.Copy, row.LogSeq, word, two)
	}
}

type silentWriter struct {
	Writer
	silent  atomic.Bool
	settled chan struct{}
}

func (w *silentWriter) Known(session string, seq uint64, at int64) bool {
	took := w.Writer.Known(session, seq, at)
	if !w.silent.Load() {
		select {
		case w.settled <- struct{}{}:
		default:
		}
	}
	return took
}

func (w *silentWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	if w.silent.CompareAndSwap(true, false) {
		done(copywrite.Result{Copy: c, Cause: copywrite.NoAnswer, Answer: copywrite.Answer{Outcome: copywrite.Unknown}})
		return
	}
	w.Writer.Send(c, m, done)
}

func TestAGapsNumberCoversNoMessageThatTheLogStoredAfterIt(t *testing.T) {
	rig := newRig(t)
	sessions := []string{rig.name(0), rig.name(1)}
	for _, session := range sessions {
		rig.list(session)
	}
	first := rig.runner(rig.start("first"), nil)
	first.begin()
	one := []uint64{rig.mail(sessions[0], "one"), rig.mail(sessions[1], "one")}
	rig.passed(one[1])
	first.stop()
	const again = 4
	gaps := make([]uint64, len(sessions))
	for i, session := range sessions {
		gaps[i] = rig.storedGap(session, rig.copies(session)[0].seq, native.FanoutGap{Reason: native.FanoutGapListMissing, LastLostLogSeq: one[1] + 2*again, Since: 1})
	}
	want := [][]uint64{{one[0], 0}, {one[1], 0, 0}}
	for round := range again {
		for i, session := range sessions {
			want[i] = append(want[i], rig.mail(session, fmt.Sprintf("under a number of the gap, round %d", round)))
		}
		if round == 0 {
			rig.storedGap(sessions[1], gaps[1], native.FanoutGap{Reason: native.FanoutGapChainNotReadable, Since: 1})
		}
	}
	second := rig.runner(rig.take("second"), nil)
	second.begin()
	last := rig.mail(sessions[1], "above the gap")
	rig.passed(last)
	want[1] = append(want[1], last)
	for i, session := range sessions {
		if got := sourcesOf(rig.copies(session)); !slices.Equal(got, want[i]) {
			t.Fatalf("after gaps that name %d the mailbox %d holds the messages %v, want %v: 0 for each gap, and every message that the log stored after it", one[1]+2*again, i, got, want[i])
		}
	}
}

func TestARefusedRowTakesTheLaterCopyAndKeepsItsOwnList(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	first := rig.runner(rig.start("first"), nil)
	first.begin()
	rig.passed(rig.mail(session, "one"))
	first.stop()
	former, _ := rig.row(session)
	former.FromChange, former.FromListLogSeq = 1, 1
	rig.put(rig.rowKey(session), former)
	former.FromChange, former.FromListLogSeq = 0, 0
	underWay := rig.mail(session, "under way")

	var marks <-chan marked
	settled, asked, landed, reading := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var asking, landing, read sync.Once
	defer landing.Do(func() { close(landed) })
	defer read.Do(func() { close(reading) })
	second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) {
		marks = tellMarks(d)
		writer := &silentWriter{Writer: d.Writer, settled: settled}
		writer.silent.Store(true)
		d.Writer = writer
		d.State = rowHook{State: d.State, before: func(_ context.Context, row native.FanoutRow) {
			if row.List != nil && row.List.LogSeq > underWay {
				asking.Do(func() { close(asked) })
				<-landed
			}
		}}
	})
	second.holds.beforeMail = func(uint64) { <-reading }
	second.begin()
	mark := testwait.Receive(t, "the mark of the session without an answer", marks)
	testwait.Receive(t, "the look at the newest copy after the missing answer", settled)
	added := rig.list(session, "notifications.team.build")
	testwait.Receive(t, "the row that names the second list", asked)
	late := rig.storedCopy(session, former.Copy, underWay, strings.Repeat("ab", 32))
	former.Steps = append([]uint64{former.Copy}, former.Steps...)
	former.Copy, former.MessageID, former.LogSeq = late, strings.Repeat("ab", 32), underWay
	former.StoredAt, former.LogTime = rig.storedAt(native.MailboxStream, late).UnixNano(), rig.storedAt(bus.Stream, underWay).UnixNano()
	rig.put(rig.rowKey(session), former)
	landing.Do(func() { close(landed) })
	rig.passed(added)
	if row, _ := rig.row(session); row.List == nil || row.List.LogSeq != added || row.FromListLogSeq != 1 || row.Copy != late || row.LogSeq != underWay {
		t.Fatalf("the place passed list %d while the row names %+v, the start by list %d and copy %d of message %d, want that list, the start by list 1 and the former owner's copy %d of message %d",
			added, row.List, row.FromListLogSeq, row.Copy, row.LogSeq, late, underWay)
	}
	read.Do(func() { close(reading) })
	rig.giveOwed(second, mark)
	testwait.Until(t, "the end of the mark", func() (bool, bool) {
		stands := rig.hasMark(session)
		return stands, !stands
	})
	if made := rig.madeOf(session, underWay); made != 1 {
		t.Fatalf("message %d stands %d times after the owed pass, want once", underWay, made)
	}
}

func TestALostRowTakesTheNumberOfACopyThatLandedLate(t *testing.T) {
	rig := newRig(t)
	cases := map[string]string{"its row gone": rig.name(0), "an old list in its row": rig.name(1)}
	first := rig.runner(rig.start("first"), nil)
	first.begin()
	one, underWay, late := map[string]uint64{}, map[string]uint64{}, map[string]uint64{}
	for _, session := range cases {
		rig.list(session)
		one[session] = rig.mail(session, "one")
		rig.passed(one[session])
	}
	first.stop()
	gone, old := cases["its row gone"], cases["an old list in its row"]
	rig.forgetRow(gone)
	row, _ := rig.row(old)
	row.List.StoredAt = time.Now().Add(-73 * time.Hour).UnixNano()
	rig.put(rig.rowKey(old), row)
	var last uint64
	for _, session := range cases {
		last = rig.mail(session, "under way")
		underWay[session] = last
	}

	second := rig.runner(rig.take("second"), nil)
	reads, landed := make(chan string, len(cases)), make(chan struct{})
	var landing sync.Once
	defer landing.Do(func() { close(landed) })
	second.holds.beforeNewest = func(session string) {
		reads <- session
		<-landed
	}
	second.begin()
	for range cases {
		testwait.Receive(t, "the read of a session's newest copy", reads)
	}
	for _, session := range cases {
		late[session] = rig.storedCopy(session, rig.copies(session)[0].seq, underWay[session], strings.Repeat("ab", 32))
	}
	landing.Do(func() { close(landed) })
	testwait.Until(t, "the messages under way to be passed or held back", func() (int64, bool) {
		held := second.Counts().HeldBack
		return held, held == int64(len(cases)) || rig.place().LogSeq >= last
	})
	var unknown []string
	for name, session := range cases {
		if row, _ := rig.row(session); rig.madeOf(session, underWay[session]) != 1 || row.LogSeq != underWay[session] {
			unknown = append(unknown, name)
		}
	}
	if slices.Sort(unknown); len(unknown) != 0 {
		t.Fatalf("a former owner's copy landed before the gap row_lost, and its message was not known as copied for the session with %s", strings.Join(unknown, " and with "))
	}
	for name, session := range cases {
		gaps, copies := gapsOf(t, rig, session), rig.copies(session)
		if len(gaps) != 1 || gaps[0].Reason != native.FanoutGapRowLost || len(copies) != 3 || copies[2].header.Kind != native.SessionLiveGap || copies[2].header.MailboxBefore != late[session] {
			t.Fatalf("the session with %s has the entries %+v with the gaps %+v, want one row_lost behind the late copy %d", name, copies, gaps, late[session])
		}
		if row, _ := rig.row(session); row.LogSeq != underWay[session] || row.Copy != copies[2].seq {
			t.Fatalf("the row of the session with %s is at entry %d of message %d, want the gap %d and message %d", name, row.Copy, row.LogSeq, copies[2].seq, underWay[session])
		}
	}
}

func TestAMessageMissingBelowALateCopyIsToldOnceInItsPlace(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, other := rig.name(0), rig.name(1)
	rig.list(session)
	rig.list(other)
	first := rig.runner(rig.take("first"), func(cfg *Config, _ *Dependencies) { cfg.Window = 4 })
	var next atomic.Bool
	sending, landed := make(chan struct{}), make(chan struct{})
	var landing sync.Once
	defer landing.Do(func() { close(landed) })
	first.holds.beforeCopy = func(name string, _ uint64) {
		if name == session && next.Swap(false) {
			close(sending)
			<-landed
		}
	}
	first.begin()
	one := rig.mail(session, "one")
	rig.passed(one)
	next.Store(true)
	missing := rig.mail(session, "missing")
	testwait.Receive(t, "the copy of the second message", sending)
	later := rig.mail(session, "later")
	late := rig.storedCopy(session, rig.copies(session)[0].seq, later, strings.Repeat("ab", 32))
	landing.Do(func() { close(landed) })
	testwait.Until(t, "the message to be held back", func() (int64, bool) {
		held := first.Counts().HeldBack
		return held, held == 1
	})
	last := rig.mail(other, "above it")
	rig.passed(last)
	want := native.FanoutGap{Reason: native.FanoutGapCopyMissing, LogSeq: missing, LogTime: rig.storedAt(bus.Stream, missing).UnixNano()}
	want.Since = millis(want.LogTime)
	told := func() []native.FanoutGap { return gapsOf(t, rig, session) }
	if gaps := told(); !reflect.DeepEqual(gaps, []native.FanoutGap{want}) {
		t.Fatalf("message %d has no copy under the late copy %d of message %d, and its session has the gaps %+v, want %+v", missing, late, later, gaps, want)
	}
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{one, later, 0}) || rig.hasMark(session) {
		t.Errorf("the session has entries of %v and a mark: %t, want the gap behind the late copy of %d and no mark", got, rig.hasMark(session), later)
	}
	if row, _ := rig.row(session); row.LogSeq != later || first.Counts().CopiesMissing != 1 {
		t.Errorf("the session's row is at message %d, and %d copies count as missing, want %d and one", row.LogSeq, first.Counts().CopiesMissing, later)
	}
	first.stop()
	second := rig.runner(rig.take("second"), nil)
	second.begin()
	rig.passed(rig.mail(session, "under the next owner"))
	if gaps := told(); !reflect.DeepEqual(gaps, []native.FanoutGap{want}) {
		t.Fatalf("the next owner left the gaps %+v, want the one that told of message %d", gaps, missing)
	}
}

func TestTheMailboxPlaceStaysAtWhatTheNewOwnerHasRead(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	active, absent := rig.name(0), rig.name(1)
	rig.list(active)
	rig.list(absent)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	rig.mail(active, "one")
	passed := rig.mail(absent, "two")
	rig.passed(passed)
	first.stop()

	start := rig.take("second")
	read := start.Place.MailboxSeq
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	var told sync.Map
	second := rig.runner(start, func(cfg *Config, d *Dependencies) {
		cfg.Hold = 2 * time.Second
		d.Stored = func(session string, row native.FanoutRow) { told.Store(session, row.Copy) }
	})
	reached := make(chan uint64, 64)
	second.holds.beforeMail = func(seq uint64) {
		select {
		case reached <- seq:
		default:
		}
		<-release
	}
	second.begin()
	rig.passed(rig.mail(active, "after the claim"))
	stood := testwait.Receive(t, "the new owner's reading of the mailboxes", reached)
	late := rig.storedCopy(absent, 2, passed, strings.Repeat("ab", 32))
	more := rig.mail(active, "more")
	place := rig.passed(more)
	newest := rig.copies(active)[2].seq
	if place.MailboxSeq >= stood {
		t.Fatalf("the mailbox place passed to %d during the hold, above %d through which the new owner has read, so the late copy %d would never be found", place.MailboxSeq, max(read, stood-1), late)
	}
	once.Do(func() { close(release) })
	testwait.Until(t, "the late copy to be in the absent session's row", func() (uint64, bool) {
		row, _ := rig.row(absent)
		return row.Copy, row.Copy == late
	})
	testwait.Until(t, "the wake part to hear of the late copy", func() (any, bool) {
		copy, _ := told.Load(absent)
		return copy, copy == late
	})
	testwait.Until(t, "the mailbox place to follow the reading", func() (uint64, bool) {
		at := rig.place().MailboxSeq
		return at, at == newest
	})
}
