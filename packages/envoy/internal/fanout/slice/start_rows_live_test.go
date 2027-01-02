//go:build natslive && unix

package slice

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) listNamed(list uint64, logID string, at int64) *native.FanoutListEntry {
	return &native.FanoutListEntry{LogSeq: list, WriteID: writeID(1), FirstSeq: list, StoredAt: at, LogID: logID, RecordsID: fanouttest.FixtureRecordsID}
}

func (r *rig) quietRow(session, logID string, logSeq uint64, list *native.FanoutListEntry) native.FanoutRow {
	r.t.Helper()
	at := r.logTime(logSeq)
	header := native.CopyHeader{
		MailboxID: r.mailboxID, LogID: logID, LogSeq: logSeq, LogTime: at, ListSeq: 1, MessageID: strings.Repeat("7c", 32), Kind: native.SessionMailCopyKindMessage, Change: 1,
	}
	return native.FanoutRow{
		Copy: r.storedAs(session, header), StoredAt: time.Now().Add(-time.Hour).UnixNano(), MailboxID: r.mailboxID, MessageID: header.MessageID, Steps: []uint64{0},
		LogID: logID, LogSeq: logSeq, LogTime: at, Change: 1, List: list,
	}
}

func (r *rig) standsAt(seq uint64) {
	r.t.Helper()
	at := r.storedAt(bus.Stream, seq).UnixNano()
	r.putPlace(native.FanoutPlace{
		LogID: r.logID, LogSeq: seq, LogAt: at, MailboxID: r.mailboxID, NamedLogID: r.logID, NamedSeq: seq, NamedAt: at, Began: &native.FanoutBegan{LogID: r.logID},
	})
}

func TestARowOfTheLogBeforeHidesNoneOfTheNewMessagesAtItsNumbers(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	reached, moved := rig.name(0), rig.name(1)
	list := rig.list(reached)
	rig.entry(fanouttest.FixtureListEntry{Session: moved, Kind: route.EntryMoveBackEnd, Change: 1}, nil)
	through := rig.mail(rig.foreign(), "the last message that both logs have")
	now := rig.identities(through, through)
	rig.standsAt(through)
	before := look.Identity{Stream: streamBefore, Loss: lossBefore}.String()
	const lost = 5
	rig.store(reached, rig.quietRow(reached, before, through+lost, rig.listNamed(list, before, rig.storedAt(bus.Stream, list).UnixNano())))
	rig.store(moved, native.FanoutRow{LogID: before, FromChange: 2, FromListLogSeq: through + lost, List: rig.listNamed(through+lost, before, time.Now().UnixNano())})

	want := map[string][]uint64{reached: {through + lost}}
	for round := range 3 {
		for _, session := range []string{reached, moved} {
			want[session] = append(want[session], rig.mail(session, fmt.Sprintf("in the present log, round %d", round)))
		}
	}
	rig.moved(moved, 2, look.Known{LogID: now, Seq: through})
	last := rig.mail(moved, "after the list was written back")
	want[moved] = append(want[moved], last)
	second := rig.served(rig.take("second"), nil)
	second.begin()
	rig.passed(last)
	for _, name := range []string{reached, moved} {
		testwait.Until(t, "the mark of "+name+" to end", func() (bool, bool) {
			stands := rig.hasMark(name)
			return stands, !stands
		})
	}
	if got := sourcesOf(rig.copies(reached)); !slices.Equal(got, want[reached]) {
		t.Errorf("a row of the log before names message %d, and the session has copies of %v, want %v", through+lost, got, want[reached])
	}
	if got := sourcesOf(rig.copies(moved)); !slices.Equal(got, want[moved]) {
		t.Errorf("a row of the log before notes a start by list %d, and the moved session has copies of %v, want %v", through+lost, got, want[moved])
	}
}

func TestEachStartStoresTheRowsThatItsLoadingChanged(t *testing.T) {
	rig := newRig(t)
	quiet, ended, live := rig.name(0), rig.name(1), rig.name(2)
	names := []string{quiet, ended, live}
	for _, name := range names {
		rig.list(name)
	}
	first := rig.runner(rig.start("first"), nil)
	first.begin()
	mails := make(map[string]uint64)
	for _, name := range names {
		mails[name] = rig.mail(name, "before the recovery")
	}
	rig.passed(mails[live])
	rig.passedCopies(live)
	first.stop()
	old, _ := rig.row(ended)
	old.List.StoredAt = time.Now().Add(-72 * time.Hour).UnixNano()
	rig.put(rig.rowKey(ended), old)
	ends := map[string]time.Time{native.FanoutLossStoreLog: rig.storedAt(bus.Stream, mails[live]), native.FanoutLossStoreMailboxes: time.Now().Add(time.Hour)}
	for store, stream := range map[string]string{native.FanoutLossStoreLog: bus.Stream, native.FanoutLossStoreMailboxes: native.MailboxStream} {
		loss, revision := rig.loss(store)
		rig.recovered(stream, mails[live])
		next := native.FanoutLoss{Value: id.New(), Before: loss.Value, Through: mails[live], At: uint64(ends[store].UnixMilli()), StreamID: rig.identity(stream)}
		if _, err := rig.states.WriteLoss(rig.ctx, store, next, revision); err != nil {
			t.Fatal(err)
		}
	}
	rig.taken("ends once its place is stored")
	if place, row := rig.place(), rowOf(rig, quiet); place.LogID != rig.logID || row.LogID == rig.logID {
		t.Fatalf("no pass: a start that ended before it ran left the place under %s and a row under %s, want only the place under %s", place.LogID, row.LogID, rig.logID)
	}

	writes := rig.watch(rig.rowKey(quiet))
	next := rig.runner(rig.taken("next"), nil)
	var reads atomic.Int64
	next.holds.beforeNewest = func(session string) {
		if session == ended {
			reads.Add(1)
		}
	}
	next.begin()
	for _, name := range []string{quiet, live} {
		row := rowOf(rig, name)
		for limit := time.Now().Add(10 * time.Second); row.LogID != rig.logID && time.Now().Before(limit); row = rowOf(rig, name) {
			time.Sleep(10 * time.Millisecond)
		}
		if row.LogID != rig.logID || row.List == nil || row.List.LogID != rig.logID || row.LogSeq != mails[name] || row.Gap {
			t.Fatalf("a start left the row of a session without new mail at message %d of %s with the list %+v, want message %d and the list under %s", row.LogSeq, row.LogID, row.List, mails[name], rig.logID)
		}
	}
	rig.passed(rig.mail(live, "after both rows"))
	if pending, _, err := writes.sub.Pending(); err != nil || pending != 1 {
		t.Errorf("the row was stored in %d writes (%v), want one whole write", pending, err)
	}
	if row, copies := rowOf(rig, ended), rig.copies(ended); reads.Load() != 0 || row.LogID != old.LogID || len(copies) != 1 {
		t.Fatalf("a start touched the session whose list entry is 72 hours old: %d reads, %d mailbox entries, a row under %s, want only its one copy and the row as it was", reads.Load(), len(copies), row.LogID)
	}
}

func rowOf(r *rig, session string) native.FanoutRow {
	r.t.Helper()
	row, _ := r.row(session)
	return row
}

func TestMailOfAQuietSessionWaitsForNoRowThatAStartStores(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	changed, waits := rig.name(0), rig.name(1)
	lists := []uint64{rig.list(changed), rig.list(waits)}
	through := rig.mail(rig.foreign(), "the last message that both logs have")
	now := rig.identities(through, through)
	rig.standsAt(through)
	for i, logID := range []string{look.Identity{Stream: streamBefore, Loss: lossBefore}.String(), now} {
		session := []string{changed, waits}[i]
		rig.store(session, rig.quietRow(session, logID, 1, rig.listNamed(lists[i], logID, rig.storedAt(bus.Stream, lists[i]).UnixNano())))
	}
	run := rig.runner(rig.take("second"), nil)
	reading, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	run.holds.beforeNewest = func(session string) {
		if session == changed {
			reading <- struct{}{}
			<-release
		}
	}
	run.begin()
	testwait.Receive(t, "the read for the row that the start changed", reading)
	mail := rig.mail(waits, "while that read has no answer")
	for limit := time.Now().Add(10 * time.Second); rig.madeOf(waits, mail) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("mail for a quiet session waits behind a row that the start stores on its own account")
		}
	}
}
