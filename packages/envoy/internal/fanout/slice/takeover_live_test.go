//go:build natslive && unix

package slice

import (
	"context"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type secondAnswers struct {
	jetstream.JetStream
	asked *sync.Map
}

func (s secondAnswers) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if _, again := s.asked.LoadOrStore(name, true); !again {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.JetStream.Stream(ctx, name)
}

func TestASliceIsTakenWhereEachStoreAnswersOnlyTheSecondQuestion(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	stores := secondAnswers{JetStream: rig.js, asked: new(sync.Map)}
	takeover := rig.takeover("first")
	takeover.Log, takeover.Mailboxes = stores, stores
	if _, err := Take(rig.ctx, Config{Slice: rig.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover); err != nil {
		t.Fatalf("the slice isn't taken: %v", err)
	}
	for _, name := range []string{"KV_" + native.FanoutBucket, bus.Stream, native.MailboxStream} {
		if _, asked := stores.asked.Load(name); !asked {
			t.Errorf("the start did not ask for the state of %s", name)
		}
	}
}

func TestANewOwnerReadsEachRowsNewestCopyOnceBeforeItsFirstWrite(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	a, b := rig.name(0), rig.name(1)
	rig.list(a)
	rig.list(b)
	first := rig.runner(rig.take("first"), nil)
	one, other := rig.mail(a, "one"), rig.mail(b, "other")
	unrowed := rig.mail(a, "a copy whose row the first owner never wrote")
	release, reached := make(chan struct{}), make(chan struct{})
	defer close(release)
	first.holds.afterCopy = func(_ string, logSeq uint64) {
		if logSeq == unrowed {
			close(reached)
			<-release
		}
	}
	first.begin()
	testwait.Receive(t, "the copy without a row", reached)
	rig.passed(other)
	first.stop()

	second := rig.runner(rig.take("second"), func(cfg *Config, _ *Dependencies) { cfg.Hold = 100 * time.Millisecond })
	var mu sync.Mutex
	var read []string
	second.holds.beforeNewest = func(session string) {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, session)
	}
	second.begin()
	last := rig.mail(a, "last")
	place := rig.passed(last)
	mu.Lock()
	got := slices.Clone(read)
	mu.Unlock()
	if want := []string{a}; !slices.Equal(got, want) {
		t.Fatalf("the new owner read the newest copy of %v before its first row writes, want %v once", got, want)
	}
	copies := rig.copies(a)
	if got, want := sourcesOf(copies), []uint64{one, unrowed, last}; !slices.Equal(got, want) {
		t.Fatalf("after the takeover the session has copies of %v, want %v once each in order", got, want)
	}
	if row, _ := rig.row(a); row.Copy != copies[2].seq || !slices.Equal(row.Steps, []uint64{copies[1].seq, copies[0].seq, 0}) {
		t.Fatalf("the row is at copy %d after steps %v, want copy %d after %d and %d", row.Copy, row.Steps, copies[2].seq, copies[1].seq, copies[0].seq)
	}
	if place.Began == nil || place.Began.LogID != rig.logID {
		t.Fatalf("the place began at %+v, want the slice's first place", place.Began)
	}
	testwait.Until(t, "the mailbox place to reach the newest copy once the hold has ended", func() (uint64, bool) {
		at := rig.place().MailboxSeq
		return at, at == copies[2].seq
	})
}

type afterRows struct {
	Kept
	then func()
}

func (k afterRows) Rows(ctx context.Context, slice int) iter.Seq2[state.Entry, error] {
	return func(yield func(state.Entry, error) bool) {
		for entry, err := range k.Kept.Rows(ctx, slice) {
			if !yield(entry, err) {
				return
			}
		}
		k.then()
	}
}

func TestAFormerOwnerStoresNothingThatTheNewOneHasNotRead(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	owed := rig.mail(session, "owed")
	rig.passed(owed)
	first.stop()
	former := rig.owner()

	late := rig.takeover("second")
	var answer state.Answer
	var lateErr error
	late.Kept = afterRows{Kept: rig.states, then: func() {
		answer, lateErr = rig.states.WriteBehind(rig.ctx, rig.slice, session, rig.owedMark(session, owed), former)
	}}
	start, err := Take(rig.ctx, Config{Slice: rig.slice}, late)
	if err != nil {
		t.Fatal(err)
	}
	if _, known := start.Behind[session]; answer.Outcome == state.Stored && !known {
		t.Fatalf("the former owner stored a mark after the new owner's reading, and the new owner does not know it")
	}
	if answer.Outcome != state.Refused {
		t.Fatalf("a former owner's mark after the claim was answered %+v (%v), want a refusal", answer, lateErr)
	}

}

func TestATakeoverFindsAValueThatItsFormRefusesAndALostPlace(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	mark, err := native.FanoutBehindKey(rig.slice, session)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, key string
		taken     bool
		found     Fault
	}{{"row", rig.rowKey(session), true, FormRefused}, {"mark", mark, false, FormRefused}, {"place", rig.placeKey(), false, FormRefused}, {"lost place", "", true, PlaceLost}} {
		if c.key != "" {
			rig.send(&nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + c.key, Data: []byte("no form")})
		}
		var found []Fault
		d := rig.takeover("first")
		d.Finds = func(fault Fault) { found = append(found, fault) }
		_, err := Take(rig.ctx, Config{Slice: rig.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, d)
		if (err == nil) != c.taken || !slices.Equal(found, []Fault{c.found}) {
			t.Errorf("%s: the takeover finds %v and ends with %v, want %v and the slice taken: %t", c.what, found, err, c.found, c.taken)
		}
		if c.key != "" {
			rig.forget(c.key)
		}
	}
}

func TestATakeoverWaitsWhileTheStoresCannotBeTrusted(t *testing.T) {
	rig := newRig(t)
	seq := rig.mail(rig.foreign(), "at the place")
	raw, err := rig.raw.GetMsg(bus.Stream, seq, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	right := native.FanoutPlace{LogID: rig.logID, LogSeq: seq, LogAt: raw.Time.UnixNano(), MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: rig.logID}}
	rig.putPlace(right)
	if start := rig.take("first"); start.Place.LogSeq != seq {
		t.Fatalf("the slice starts at %d, want its stored place %d", start.Place.LogSeq, seq)
	}
	info, err := rig.raw.StreamInfo(bus.Stream, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	safe := info.Config.Discard
	info.Config.Discard = nats.DiscardOld
	if _, err := rig.raw.UpdateStream(&info.Config, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}
	waiting := rig.taking("second")
	stopped := rig.stoppedFor(native.FanoutStopSettings)
	info.Config.Discard = safe
	if _, err := rig.raw.UpdateStream(&info.Config, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}
	if start := testwait.Receive(t, "the take to go on under safe settings", waiting); start.Place.LogSeq != seq || stopped.LogSeq != seq {
		t.Fatalf("the wait for safe settings moved the place from %d to %d and %d", seq, stopped.LogSeq, start.Place.LogSeq)
	}

	wrong := right
	wrong.LogAt += time.Millisecond.Nanoseconds()
	rig.putPlace(wrong)
	waiting = rig.taking("third")
	note, revision := rig.notedBefore(func() bool { return false })
	if note.Store != rig.logID || note.Seq != seq || note.StoredAt != millis(wrong.LogAt) {
		t.Fatalf("a place whose message has another stored time left the note %+v, want message %d of the log", note, seq)
	}
	asked := rig.states.ownAsked.Load()
	testwait.Eventually(t, "the waiting slice to look twice more at what it can write", func() bool { return rig.states.ownAsked.Load() >= asked+4 })
	if place := rig.place(); !reflect.DeepEqual(place, wrong) {
		t.Fatalf("while its own message shows the sign, the place became %+v, want %+v with no word of why the slice stands", place, wrong)
	}
	rig.putPlace(right)
	rig.endSign(rig.slice, revision)
	if start := testwait.Receive(t, "the take to go on without the note", waiting); start.Place.LogSeq != seq {
		t.Fatalf("the slice goes on at %d after the note, want %d", start.Place.LogSeq, seq)
	}
}

func TestATakeoverWaitsForAnAnswerAboutItsStart(t *testing.T) {
	rig := newRig(t)
	first, last := rig.mail(rig.foreign(), "at the start"), rig.mail(rig.foreign(), "at the place")
	stored := rig.placeAt(last)
	stored.LookSum, stored.LookSeq, stored.LookAt = rig.stretchOf(first, last, nil), first, rig.storedAt(bus.Stream, first).UnixNano()
	rig.putPlace(stored)
	log := rig.toldLog()
	log.leads("a", settled, nil)
	log.silence()
	take := rig.takeover("second")
	take.Look = log.look
	waiting := rig.takingWith(take)
	asked := rig.states.ownAsked.Load()
	testwait.Eventually(t, "the slice to try its look again, or to be taken", func() bool {
		return rig.states.ownAsked.Load() >= asked+4 || len(waiting) > 0
	})
	if len(waiting) > 0 {
		t.Fatal("a slice is taken while nobody answers for the message at its start")
	}
	if place := rig.place(); place.LogSeq != last || place.LookSeq != first || place.LookSum != stored.LookSum {
		t.Fatalf("while nobody answers for its start the place became %+v, want it to stay at %+v", place, stored)
	}
	log.leads("a", settled, nil)
	if start := testwait.Receive(t, "the take to go on with an answer", waiting); start.Place.LogSeq != last {
		t.Fatalf("the slice goes on at %d, want its stored place %d", start.Place.LogSeq, last)
	}
}

func TestOwedMailOfATakenSliceGoesBeforeLaterMail(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, returned := rig.name(0), rig.name(1)
	rig.list(session)
	rig.list(returned)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	rig.passed(rig.mail(session, "first"))
	first.stop()
	owner := rig.owner()
	owed := rig.mail(session, "owed")
	earlier := rig.owedMark(returned, owed)
	earlier.Change = 7
	for name, mark := range map[string]native.FanoutBehind{session: rig.owedMark(session, owed), returned: earlier} {
		if answer, err := rig.states.WriteBehind(rig.ctx, rig.slice, name, mark, owner); err != nil || answer.Outcome != state.Stored {
			t.Fatalf("mark %s: %+v %v", name, answer, err)
		}
	}
	rig.putPlace(rig.placeAt(owed))
	later, live := rig.mail(session, "later"), rig.mail(returned, "of a later stay than its mark")

	var marks <-chan marked
	second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) { marks = tellMarks(d) })
	second.begin()
	rig.passed(live)
	if got := sourcesOf(rig.copies(session)); slices.Contains(got, later) {
		t.Fatalf("later mail was copied before the owed mail: %v, want message %d before %d", got, owed, later)
	}
	if got := sourcesOf(rig.copies(returned)); !slices.Equal(got, []uint64{live}) {
		t.Fatalf("a mark of an earlier stay held the session's mail back: copies of %v, want %v", got, []uint64{live})
	}
	m := testwait.Receive(t, "the standing mark to reach the old-log pass", marks)
	if m.session != session || m.mark.LogSeq != owed {
		t.Fatalf("the pass heard of %s at %d, want %s at %d", m.session, m.mark.LogSeq, session, owed)
	}
	rig.giveOwed(second, m)
	testwait.Until(t, "the mark to end", func() (int64, bool) {
		ended := second.Counts().MarksEnded
		return ended, ended == 1
	})
	if got := sourcesOf(rig.copies(session))[1:]; !slices.Equal(got, []uint64{owed, later}) {
		t.Fatalf("the taken session has copies of %v, want the owed %d before %d", got, owed, later)
	}
}

func TestQuietRowsDoNotHoldUpOtherSessions(t *testing.T) {
	const (
		quietRows = 100
		perRead   = 45 * time.Millisecond
		bound     = 2 * time.Second
	)
	rig := newRig(t)
	quiet := make(map[string]bool, quietRows)
	live := rig.name(quietRows)
	old := time.Now().Add(-time.Hour).UnixNano()
	seq := rig.list(live)
	for i := range quietRows {
		quiet[rig.name(i)] = true
		seq = rig.list(rig.name(i), "notifications.team.build")
	}
	rows := make(map[string]native.FanoutRow)
	for i := range quietRows + 1 {
		name, at := rig.name(i), old
		if name == live {
			at = time.Now().UnixNano()
		}
		id := strings.Repeat(fmt.Sprintf("%02x", i), 32)
		row := native.FanoutRow{Copy: rig.storedCopy(name, 0, 1, id), StoredAt: at, MailboxID: rig.mailboxID, MessageID: id, LogID: rig.logID, LogSeq: 1, LogTime: 1, Change: 1, Steps: []uint64{0}}
		list := newestPassed(rig.stored, seq)[name]
		row.List = &native.FanoutListEntry{LogSeq: list.Entry.Seq, WriteID: list.Entry.WriteID, FirstSeq: list.Entry.Seq, StoredAt: list.Entry.StoredAt, LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID}
		rows[name] = row
		rig.put(rig.rowKey(name), row)
	}
	at := newestPassed(rig.stored, seq)[rig.name(quietRows-1)].Entry.StoredAt
	rig.putPlace(native.FanoutPlace{LogID: rig.logID, LogSeq: seq, LogAt: at, MailboxID: rig.mailboxID, MailboxSeq: quietRows + 1, Began: &native.FanoutBegan{LogID: rig.logID}})

	run := rig.runner(rig.take("second"), nil)
	var mu sync.Mutex
	var firstRead, lastRead time.Time
	run.holds.beforeNewest = func(session string) {
		if !quiet[session] {
			return
		}
		mu.Lock()
		if firstRead.IsZero() {
			firstRead = time.Now()
		}
		mu.Unlock()
		time.Sleep(perRead)
		mu.Lock()
		lastRead = time.Now()
		mu.Unlock()
	}
	run.begin()
	rig.publish("notifications.team.build", "to every quiet session")
	var sent []uint64
	for run.Counts().RowReads < quietRows+1 {
		sent = append(sent, rig.mail(live, fmt.Sprintf("during the burst %d", len(sent))))
		time.Sleep(100 * time.Millisecond)
		if rig.ctx.Err() != nil {
			t.Fatalf("only %d newest copies were read", run.Counts().RowReads)
		}
	}
	rig.passed(sent[len(sent)-1])
	mu.Lock()
	reads := lastRead.Sub(firstRead)
	mu.Unlock()
	if reads < 4*time.Second {
		t.Fatalf("no pass: the quiet sessions' reads lasted %v, want at least 4s", reads)
	}
	var worst time.Duration
	copied := 0
	for _, c := range rig.copies(live)[1:] {
		stored, err := rig.raw.GetMsg(native.MailboxStream, c.seq, nats.Context(rig.ctx))
		if err != nil {
			t.Fatal(err)
		}
		copied++
		worst = max(worst, stored.Time.Sub(time.Unix(0, c.header.LogTime)))
	}
	if copied != len(sent) {
		t.Fatalf("the live session got %d copies, want %d", copied, len(sent))
	}
	if worst > bound {
		t.Fatalf("a live session's copy came %v after its message while the quiet rows were read, want at most %v", worst, bound)
	}
	t.Logf("%d live copies, the slowest after %v, beside %v of quiet reads", copied, worst, reads)
}

func TestAListWrittenBackAfterALogLossTellsTheLostRow(t *testing.T) {
	rig := newRig(t)
	back, fresh, held := rig.name(0), rig.name(1), rig.name(2)
	mark := rig.mail(rig.foreign(), "before the place")
	raw, err := rig.raw.GetMsg(bus.Stream, mark, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	place := native.FanoutPlace{LogID: rig.logID, LogSeq: mark, LogAt: raw.Time.UnixNano(), MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: strings.Repeat("0", 32), LogSeq: 1}}
	rig.putPlace(place)
	run := rig.runner(rig.take("first"), nil)
	run.begin()
	before := time.Now()
	rig.entry(fanouttest.FixtureListEntry{Session: back, Kind: route.EntryList, Change: 1}, nats.Header{firstWriteHeader: {writeID(10)}})
	rig.list(fresh)
	owed, toFresh := rig.mail(back, "owed"), rig.mail(fresh, "to a new session")
	rig.passed(toFresh)
	copies := rig.copies(back)
	gaps := gapsOf(t, rig, back)
	if len(copies) != 2 || copies[0].header.Kind != native.SessionLiveGap || len(gaps) != 1 || gaps[0].Reason != native.FanoutGapRowLost || copies[1].header.LogSeq != owed {
		t.Fatalf("a list written back for a session without a row gave %d entries with the gaps %+v, want the gap row_lost before the first copy", len(copies), gaps)
	}
	if since := time.UnixMilli(int64(gaps[0].Since)); since.Before(before.Add(-72*time.Hour-time.Minute)) || since.After(time.Now().Add(-72*time.Hour+time.Minute)) {
		t.Fatalf("the gap counts from %v, want 72 hours before it was written", since)
	}
	if row, _ := rig.row(back); row.Copy != copies[1].seq || row.List == nil {
		t.Fatalf("the row is %+v, want its newest copy %d and its list", row, copies[1].seq)
	}
	if got := rig.copies(fresh); len(got) != 1 || got[0].header.LogSeq != toFresh || run.Counts().RowsLost != 1 {
		t.Fatalf("a new session got %d entries and %d rows count as lost, want its mail alone and one lost row", len(got), run.Counts().RowsLost)
	}
	run.stop()

	place = rig.place()
	place.Began = &native.FanoutBegan{LogID: rig.logID}
	rig.putPlace(place)
	standing := rig.storedCopy(held, 0, mark, strings.Repeat("cd", 32))
	second := rig.runner(rig.take("second"), nil)
	second.begin()
	rig.list(held)
	next := rig.mail(held, "next")
	rig.passed(next)
	if got := rig.copies(held); len(got) != 2 || got[1].header.LogSeq != next || got[1].header.MailboxBefore != standing {
		t.Fatalf("the session with a standing copy and no row has %+v, want its next copy to name %d and no gap", got, standing)
	}
}

func TestTheStartOfAnOwnerTellsMissingListsAndMailThatEnded(t *testing.T) {
	rig := newRig(t)
	told, ended, reached := rig.name(0), rig.name(1), rig.name(2)
	rests, fresh, renewed := rig.name(3), rig.name(4), rig.name(5)
	rig.list(told)
	rig.entry(fanouttest.FixtureListEntry{Session: ended, Kind: route.EntryOwnEnd, Change: 1}, nil)
	at := rig.list(reached)
	place := native.FanoutPlace{LogID: rig.logID, LogSeq: at, LogAt: time.Now().Add(-73 * time.Hour).UnixNano(), MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: rig.logID, LogSeq: at}}
	unread := rig.mail(told, "ended by its age")
	rig.mail(told, "the first message that stands")
	rig.endLogBelow(unread + 1)
	rig.putPlace(place)
	list := newestPassed(rig.stored, at)[reached]
	reachedRow := native.FanoutRow{Copy: rig.storedCopy(reached, 0, unread, messageID), StoredAt: time.Now().UnixNano(), MailboxID: rig.mailboxID, MessageID: messageID, LogID: rig.logID, LogSeq: unread, LogTime: 1, Change: 1, Steps: []uint64{0}}
	reachedRow.List = &native.FanoutListEntry{LogSeq: list.Entry.Seq, WriteID: list.Entry.WriteID, FirstSeq: list.Entry.Seq, StoredAt: list.Entry.StoredAt, LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID}
	rig.put(rig.rowKey(reached), reachedRow)

	early := rig.mail(renewed, "before its list was written again")
	repeated := rig.entry(fanouttest.FixtureListEntry{Session: renewed, Kind: route.EntryList, Change: 1}, nats.Header{firstSeqHeader: {fmt.Sprint(at)}})
	above := rig.entry(fanouttest.FixtureListEntry{Session: rests, Kind: route.EntryList, Change: 1}, nats.Header{restsOnHeader: {"1"}})
	rig.list(fresh)
	rig.mail(rests, "after its list")
	last := rig.mail(fresh, "to a new session")

	log := rig.toldLog()
	log.leads("a", settled, nil)
	start := log.take("first")
	if start.Unread.First != at+1 || start.Unread.Last != unread {
		t.Fatalf("messages %+v count as ended, want %d through %d", start.Unread, at+1, unread)
	}
	run := log.begin(start)
	rig.passed(last)
	for session, want := range map[string][]native.FanoutGap{
		told:    {{Reason: native.FanoutGapStoodStill, LastLostLogSeq: unread}},
		ended:   {{Reason: native.FanoutGapStoodStill, LastLostLogSeq: unread}},
		reached: {{Reason: native.FanoutGapStoodStill, LastLostLogSeq: unread}},
		rests:   {{Reason: native.FanoutGapListMissing, LastLostLogSeq: above - 1}},
		fresh:   nil,
		renewed: {{Reason: native.FanoutGapStoodStill, LastLostLogSeq: unread}},
	} {
		got := gapsOf(t, rig, session)
		for i := range got {
			got[i].Since = 0
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s was told %+v at the owner's start, want %+v", session, got, want)
		}
	}
	if got := rig.copies(rests); len(got) != 2 || got[0].header.Kind != native.SessionLiveGap {
		t.Fatalf("the session whose earlier list is missing has %d entries, want the gap and then its mail", len(got))
	}
	if got := sourcesOf(rig.copies(renewed)); !slices.Equal(got, []uint64{0, early}) {
		t.Fatalf("the session whose list was written again at %d has copies of %v, want the gap and its earlier mail %d", repeated, got, early)
	}
	testwait.Until(t, "the start of the look to pass the mail that ended", func() (uint64, bool) {
		at := rig.place().LookSeq
		return at, at > unread
	})
	run.stop()
	entries := len(rig.copies(told))
	log.begin(log.take("second"))
	rig.passed(rig.mail(told, "after another takeover"))
	if got := rig.copies(told); len(got) != entries+1 {
		t.Fatalf("another takeover gave the session %d further entries, want its mail alone", len(got)-entries)
	}
}

func TestAnOldRowDoesNotChooseTheListOfLaterMail(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	named := newestPassed(rig.stored, 1)[session]
	added := rig.list(session, "notifications.team.build")
	rig.put(rig.rowKey(session), native.FanoutRow{LogID: rig.logID, List: &native.FanoutListEntry{
		LogSeq: named.Entry.Seq, WriteID: named.Entry.WriteID, FirstSeq: named.Entry.Seq, StoredAt: named.Entry.StoredAt, LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID,
	}})
	rig.putPlace(native.FanoutPlace{LogID: rig.logID, LogSeq: added, LogAt: rig.storedAt(bus.Stream, added).UnixNano(), MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: rig.logID}})
	run := rig.runner(rig.take("first"), nil)
	run.begin()
	topic := rig.publish("notifications.team.build", "to the added topic")
	rig.passed(topic)
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{topic}) || run.Counts().PassedNewer != 1 {
		t.Fatalf("a session whose row names an older list has copies of %v and %d alarms, want %v by the list that the place passed, and one", got, run.Counts().PassedNewer, []uint64{topic})
	}
}
