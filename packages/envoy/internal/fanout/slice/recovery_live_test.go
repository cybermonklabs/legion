//go:build natslive && unix

package slice

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) firstSince(at time.Time, from uint64) uint64 {
	r.t.Helper()
	for seq := from; ; seq++ {
		if !r.storedAt(bus.Stream, seq).Before(at) {
			return seq
		}
	}
}

func TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain(t *testing.T) {
	rig := newRig(t)
	rig.mail(rig.foreign(), "has ended")
	session, waits, waitsLonger, kept := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	oldest := rig.list(session)
	waitsList := rig.list(waits)
	longerList := rig.list(waitsLonger)
	keptList := rig.list(kept)
	first := rig.runner(rig.start("first"), nil)
	first.begin()
	var mails []uint64
	for _, text := range []string{"one", "two", "three", "four"} {
		mails = append(mails, rig.mail(session, text))
		rig.passed(mails[len(mails)-1])
	}
	rig.passedCopies(session)
	first.stop()
	last := mails[3]
	owner := rig.owner()
	mark := native.FanoutBehind{
		LogID: rig.logID, LogSeq: last, List: rig.stored[1].Raw, ListLogSeq: waitsList, ListLogID: rig.logID, ListWriteID: writeID(1),
		ListCountFrom: waitsList, Change: 1, Reason: native.FanoutBehindCopiesInLine,
	}
	longer := mark
	longer.LogID = look.Identity{Stream: "before", Loss: "before"}.String()
	longer.List, longer.ListLogSeq, longer.ListCountFrom = rig.stored[2].Raw, longerList, longerList
	held := longer
	held.LogAt = rig.storedAt(bus.Stream, last).UnixNano()
	held.List, held.ListLogSeq, held.ListCountFrom = rig.stored[3].Raw, keptList, keptList
	for name, stands := range map[string]native.FanoutBehind{waits: mark, waitsLonger: longer, kept: held} {
		if _, err := rig.states.WriteBehind(rig.ctx, rig.slice, name, stands, owner); err != nil {
			t.Fatal(err)
		}
	}
	before, old := rig.stores, rig.place()
	rig.putPlaceOf(rig.slice+1, native.FanoutPlace{
		LogID: rig.logID, LogSeq: mails[2], LogAt: rig.storedAt(bus.Stream, mails[2]).UnixNano(), MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: rig.logID},
	})
	copies := rig.copies(session)
	mailboxesAt := rig.storedAt(native.MailboxStream, copies[0].seq)
	for _, c := range copies[2:] {
		rig.drop(native.MailboxStream, c.seq)
	}
	rig.endLogBelow(oldest)
	rig.recovered(bus.Stream, last)
	rig.recovered(native.MailboxStream, copies[2].seq)
	writes := rig.watch(">")
	start := rig.taken("second")

	log, _ := rig.loss(native.FanoutLossStoreLog)
	mailboxes, _ := rig.loss(native.FanoutLossStoreMailboxes)
	if log.Value == before.Log.Now.Loss || mailboxes.Value == before.Mailboxes.Now.Loss {
		t.Fatalf("after the recovery the log has the loss value %s and the mailboxes %s, want two new ones", log.Value, mailboxes.Value)
	}
	if log.Before != before.Log.Now.Loss || mailboxes.Before != before.Mailboxes.Now.Loss || log.StreamID != rig.identity(bus.Stream) || mailboxes.StreamID != rig.identity(native.MailboxStream) {
		t.Fatalf("the drawn values name %+v and %+v, want the values before them and the present streams", log, mailboxes)
	}
	if log.Through != mails[1] || log.At != uint64(rig.storedAt(bus.Stream, mails[1]).UnixMilli()) {
		t.Fatalf("nothing of the log counts as lost through %d at %d, want message %d below the place of the slice that is further back, and its stored time", log.Through, log.At, mails[1])
	}
	if mailboxes.Through != copies[0].seq || mailboxes.At != uint64(mailboxesAt.UnixMilli()) {
		t.Fatalf("nothing of the mailboxes counts as lost through %d at %d, want copy %d and its stored time %d", mailboxes.Through, mailboxes.At, copies[0].seq, mailboxesAt.UnixMilli())
	}
	resume := min(rig.firstSince(time.UnixMilli(int64(mailboxes.At)), oldest)-1, mails[0]-1)
	place := rig.place()
	if place.LogSeq != resume || place.LogID != rig.logID || place.MailboxID != rig.mailboxID || place.MailboxSeq != min(old.MailboxSeq, mailboxes.Through) {
		t.Fatalf("the recovered place is %+v, want log message %d and the lower one of copy %d and %d under the new identities", place, resume, old.MailboxSeq, mailboxes.Through)
	}
	if place.NamedSeq != resume || place.NamedLogID != rig.logID || place.NamedAt != rig.storedAt(bus.Stream, resume).UnixNano() {
		t.Fatalf("the recovered place still represents message %d of %s from the old place %d", place.NamedSeq, place.NamedLogID, old.NamedSeq)
	}
	var order []string
	for len(order) < 3 {
		key := strings.TrimPrefix(writes.message().Subject, "$KV."+native.FanoutBucket+".")
		if !strings.HasPrefix(key, "owner.") {
			order = append(order, key)
		}
	}
	if want := []string{"loss.log", "loss.mailboxes", "place.3"}; !slices.Equal(order, want) {
		t.Fatalf("the recovery wrote %v, want %v", order, want)
	}

	var marks <-chan marked
	second := rig.runner(start, func(_ *Config, d *Dependencies) { marks = tellMarks(d) })
	second.begin()
	told := make(map[string]native.FanoutBehind)
	for range 3 {
		next := testwait.Receive(t, "the old marks", marks)
		told[next.session] = next.mark
	}
	if at := told[waits]; at.LogSeq != resume || at.LogID != rig.logID {
		t.Fatalf("a mark at the old number %d is told as message %d of %s, want the resume point %d", last, at.LogSeq, at.LogID, resume)
	}
	for name, gaps := range map[string][]string{waitsLonger: {native.FanoutGapStoodStill}, kept: nil} {
		if at := told[name]; at.LogSeq != oldest || at.LogID != rig.logID {
			t.Errorf("a mark of a log that the present one does not name is told as message %d of %s, want %d, the first that stands", at.LogSeq, at.LogID, oldest)
		}
		var got []string
		for _, c := range rig.copies(name) {
			got = append(got, rig.gapAt(c.seq).Reason)
		}
		if !slices.Equal(got, gaps) {
			t.Errorf("a session whose mark names a log that the present one does not has the gaps %v before its mail, want %v: one unless the log still holds all since the marked message", got, gaps)
		}
	}
	rig.passed(last)
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, mails) {
		t.Fatalf("after the recovery the session has copies of %v, want the lost ones made again and each of %v once", got, mails)
	}
}

func TestAFirstMessageThatEndsWhileAStartReadsItOwesNoGap(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	ends := rig.mail(rig.foreign(), "ends while the start reads it")
	list := rig.list(session)
	owed := rig.mail(session, "owed")
	mark := rig.owedMark(session, owed)
	mark.LogID, mark.LogAt = look.Identity{Stream: "before", Loss: "before"}.String(), rig.storedAt(bus.Stream, owed).UnixNano()
	rig.start("first")
	rig.standsBehind(session, mark)
	rig.putPlace(rig.placeAt(owed))
	d := rig.takeover("second")
	end := sync.OnceFunc(func() { rig.endLogBelow(list) })
	d.Log = rig.intercepted("ends", func(target string, _ *nats.Msg) bool {
		if target == "$JS.API.STREAM.MSG.GET."+bus.Stream {
			end()
		}
		return false
	})
	start := testwait.Receive(t, "the slice to be taken", rig.takingWith(d))
	var marks <-chan marked
	rig.runner(start, func(_ *Config, d *Dependencies) { marks = tellMarks(d) }).begin()
	told := testwait.Receive(t, "the mark", marks)
	if gaps := gapsOf(t, rig, session); told.mark.LogSeq != list || len(gaps) != 0 {
		t.Fatalf("message %d ended while the start read it, and a session that lost nothing is told of the gaps %+v before its mail from message %d, want none and %d, the first that stands", ends, gaps, told.mark.LogSeq, list)
	}
}

func TestTheLowerResumePointOfTheTwoKeysWins(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	first := rig.runner(rig.start("first"), nil)
	first.begin()
	var mails []uint64
	for _, text := range []string{"one", "two", "three"} {
		mails = append(mails, rig.mail(session, text))
	}
	rig.passed(mails[2])
	first.stop()
	ends := map[string]time.Time{native.FanoutLossStoreLog: rig.storedAt(bus.Stream, mails[0]), native.FanoutLossStoreMailboxes: time.Now().Add(time.Hour)}
	for store, stream := range map[string]string{native.FanoutLossStoreLog: bus.Stream, native.FanoutLossStoreMailboxes: native.MailboxStream} {
		loss, revision := rig.loss(store)
		rig.recovered(stream, mails[2])
		next := native.FanoutLoss{Value: strings.Repeat("ab", 16), Before: loss.Value, Through: mails[0], At: uint64(ends[store].UnixMilli()), StreamID: rig.identity(stream)}
		if _, err := rig.states.WriteLoss(rig.ctx, store, next, revision); err != nil {
			t.Fatal(err)
		}
	}
	if start := rig.taken("second"); start.Place.LogSeq != mails[0] {
		t.Fatalf("the slice goes on from message %d, want the log's own point %d below the mailboxes' one", start.Place.LogSeq, mails[0])
	} else if at := ends[native.FanoutLossStoreLog].Truncate(time.Millisecond).UnixNano(); start.Place.LookSeq != mails[0] || start.Place.LookAt != at {
		t.Fatalf("the slice's start is message %d of %d, want the log's own point %d with its time %d", start.Place.LookSeq, start.Place.LookAt, mails[0], at)
	}
}

func TestARecoveryWithNothingLeftCountsItsTimeFromThePlaces(t *testing.T) {
	rig := newRig(t)
	rig.mail(rig.foreign(), "the only one")
	named := time.Now().Add(-30 * time.Hour)
	place := native.FanoutPlace{
		LogID: rig.logID, LogSeq: 1, LogAt: rig.storedAt(bus.Stream, 1).UnixNano(), MailboxID: rig.mailboxID, MailboxSeq: 9, NamedSeq: 1, NamedLogID: rig.logID,
		NamedAt: named.UnixNano(), Began: &native.FanoutBegan{LogID: rig.logID},
	}
	rig.putPlace(place)
	stood := time.Now().Add(-80 * time.Hour)
	place.LogAt, place.NamedSeq, place.NamedLogID, place.NamedAt = stood.UnixNano(), 0, "", 0
	rig.putPlaceOf(rig.slice+1, place)
	rig.recovered(bus.Stream, 0)
	rig.recovered(native.MailboxStream, 0)
	rig.taken("second")
	if log, _ := rig.loss(native.FanoutLossStoreLog); log.Through != 0 || log.At != uint64(stood.Add(-time.Nanosecond).UnixMilli()) {
		t.Fatalf("a log with nothing left counts as whole through %d until %d, want 0 and right before the place of the slice that stood still, %d", log.Through, log.At, stood.UnixMilli())
	}
	mailboxes, _ := rig.loss(native.FanoutLossStoreMailboxes)
	if want := uint64(named.Add(-72 * time.Hour).UnixMilli()); mailboxes.Through != 0 || mailboxes.At != want {
		t.Fatalf("mailboxes with nothing left count as whole through %d until %d, want 0 and 72 hours before the newest message that a place represents, %d", mailboxes.Through, mailboxes.At, want)
	}
}

func TestALostBucketKeepsTheValuesThatItsCopiesName(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.storedCopy(session, 0, rig.mail(session, "copied"), messageID)
	before := rig.stores
	purge := func() {
		t.Helper()
		if err := rig.raw.PurgeStream("KV_"+native.FanoutBucket, nats.Context(rig.ctx)); err != nil {
			t.Fatal(err)
		}
	}
	purge()
	if start := rig.taken("first"); start.Stores.Log.Now != before.Log.Now || start.Stores.Mailboxes.Now != before.Mailboxes.Now {
		t.Fatalf("a lost bucket changed the identities to %s and %s, want those that the newest copy names", rig.logID, rig.mailboxID)
	}
	rig.recovered(bus.Stream, 1)
	rig.recovered(native.MailboxStream, 1)
	purge()
	taken := rig.taking("second")
	log := testwait.Until(t, "the rebuilt value of the log", func() (native.FanoutLoss, bool) {
		loss, _, err := rig.states.ReadLoss(rig.ctx, native.FanoutLossStoreLog)
		return loss, err == nil
	})
	if log.Through != 0 {
		t.Fatalf("a rebuilt value counts as whole through %d, want 0 where nothing proves it", log.Through)
	}
	start := testwait.Receive(t, "the second owner", taken)
	if start.Stores.Log.Now.Loss == before.Log.Now.Loss || start.Stores.Mailboxes.Now.Loss == before.Mailboxes.Now.Loss || start.Stores.Mailboxes.LossBefore != before.Mailboxes.Now.Loss {
		t.Fatalf("a value of an earlier stream was taken for the present one: %+v", start.Stores)
	}
}
