//go:build natslive

package records_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func (r *rig) write(session, recordsID string, newest stores.FinishedList) {
	r.t.Helper()
	at, _, err := r.store.ReadListCopy(r.ctx, session)
	if err != nil {
		r.t.Fatal(err)
	}
	if recordsID == "" {
		recordsID = at.StoreID
	}
	held := stores.ListCopy{RecordsID: recordsID, LogID: r.logID, Newest: &newest}
	if written, err := r.store.WriteListCopy(r.ctx, 5*time.Second, at, held, false); err != nil || written.WriteError != nil {
		r.t.Fatalf("the record of %s: %v %v", session, err, written.WriteError)
	}
}

func (r *rig) row(session string) {
	r.t.Helper()
	of := r.of[session]
	newest := of[len(of)-1]
	row := native.FanoutRow{LogID: r.logID, List: &native.FanoutListEntry{
		LogSeq: newest.Seq, WriteID: newest.Write, FirstSeq: newest.FirstSeq, StoredAt: newest.LoggedAt * 1e6, LogID: r.logID, RecordsID: "earlier",
	}}
	if answer, err := r.rows.WriteRow(r.ctx, topology.FanoutSliceOf(session), session, row, 0); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the row of %s: %+v %v", session, answer, err)
	}
}

func TestLiveARestoredRecordGivesWayToTheNewestEntryOfTheLog(t *testing.T) {
	const of = 3
	r, own, others := newRig(t), named(of, true), named(of, false)
	session, unrowed, unrecorded, replaced := own(), own(), own(), others()
	var want []string
	for _, name := range []string{session, unrowed, unrecorded, replaced} {
		r.list(name)
		if name != unrecorded {
			r.write(name, "earlier", *r.of[name][0])
		}
	}
	r.row(replaced)
	r.row(unrecorded)
	r.list(unrecorded)
	r.handover(replaced, session)
	r.list(session)
	r.row(session)
	place := r.list(unrowed)
	for _, name := range []string{session, unrowed, unrecorded, replaced} {
		r.list(name)
		want = append(want, fmt.Sprintf("%s %d after %d", name, r.of[name][1].Seq, r.of[name][0].Seq), fmt.Sprintf("%s %d after %d", name, r.of[name][2].Seq, r.of[name][1].Seq))
	}
	slices.Sort(want)
	lists, err := r.reader.Entries(r.ctx, of, r.logID, place)
	var got []string
	for _, list := range lists {
		got = append(got, fmt.Sprintf("%s %d after %d", list.Entry.Session, list.Entry.Seq, list.Origin.Before))
	}
	slices.Sort(got)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("with records from a backup the slice starts from %v %v, want %v", got, err, want)
	}
	log, err := r.reader.Ancestry(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{session, unrowed, unrecorded, replaced} {
		if recorded, err := r.reader.Recorded(r.ctx, name, log); err != nil || len(recorded) != 1 || recorded[0].Entry.Seq != r.of[name][2].Seq || recorded[0].LogID != r.logID {
			t.Errorf("a walk back starts for %s from %+v %v, want the log's newest entry %d", name, recorded, err, r.of[name][2].Seq)
		}
	}
}

func (r *rig) endLogBelow(first uint64) {
	r.t.Helper()
	info, err := r.js.StreamInfo(bus.Stream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	info.Config.Discard, info.Config.MaxMsgs = nats.DiscardOld, int64(info.State.LastSeq-first+1)
	if _, err := r.js.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func TestLiveAListEndsByAgeAlsoWhereItsRecordDoesNotTellItsTime(t *testing.T) {
	const of = 3
	r, own, others := newRig(t), named(of, true), named(of, false)
	untold, sameTime, ended := own(), own(), others()
	r.handover(ended, untold)
	first := r.list(untold)
	r.list(sameTime)
	for _, name := range []string{untold, ended} {
		without := *r.of[name][0]
		without.LoggedAt = 0
		r.write(name, "", without)
	}
	for taken := time.Duration(0); ; {
		with, before := *r.of[sameTime][0], time.Now()
		with.LoggedAt = before.Add(taken).UnixMilli()
		r.write(sameTime, "", with)
		at, _, err := r.store.ReadListCopy(r.ctx, sameTime)
		if err != nil {
			t.Fatal(err)
		}
		if at.Value.StoredAt.UnixMilli() == with.LoggedAt {
			break
		}
		taken = at.Value.StoredAt.Sub(before)
	}
	r.endLogBelow(first)
	lists, err := r.reader.Entries(r.ctx, of, r.logID, r.of[sameTime][0].Seq)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]route.ListEntry{}
	for _, list := range lists {
		entries[list.Entry.Session] = list.Entry
	}
	for _, name := range []string{untold, sameTime} {
		if got, want := entries[name].StoredAt/1e6, r.of[name][0].LoggedAt; got != want {
			t.Errorf("the list of %s was stored at %d, want the log's %d", name, got, want)
		}
	}
	if age := time.Since(time.Unix(0, entries[ended].StoredAt)); entries[ended].StoredAt == 0 || age < 72*time.Hour {
		t.Errorf("a list that the log has ended by its age is %v old (stored at %d), want at least 72 hours", age, entries[ended].StoredAt)
	}
}

func (r *rig) replacedAfterTheBackup(session, by string) {
	r.t.Helper()
	r.entry(session, func(l *listentry.List) {
		l.Topics, l.Handover = nil, &listentry.HandoverTo{To: by, Since: 1, OfList: 1}
	})
}

func (r *rig) places(at uint64) {
	r.t.Helper()
	for of := range native.FanoutSlices {
		r.placeOf(of, at)
	}
}

func (r *rig) placeOf(of int, at uint64) {
	r.t.Helper()
	mailboxes, err := r.js.StreamInfo(native.MailboxStream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	key, err := native.FanoutPlaceKey(of)
	if err != nil {
		r.t.Fatal(err)
	}
	place := native.FanoutPlace{LogID: r.logID, LogSeq: at, LogAt: 1, Began: &native.FanoutBegan{LogID: r.logID}, MailboxID: mailboxes.Config.Metadata[bus.StreamIDMetadataKey] + "." + strings.Repeat("1", 32)}
	body, err := place.Encode()
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.Publish("$KV."+native.FanoutBucket+"."+key, body, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) comparisonEnds() {
	r.t.Helper()
	testwait.Until(r.t, "the finished comparison of the lists", func() (string, bool) {
		at, duty, err := r.store.ReadDuty(r.ctx, stores.DutyLists)
		if err != nil {
			r.t.Fatal(err)
		}
		done, err := stores.DecodeCompared(duty.DoneFor)
		if err != nil {
			r.t.Fatal(err)
		}
		return fmt.Sprintf("%+v", duty), done != nil && done.RecordsID == at.StoreID && len(duty.Open) == 0
	})
}

func (r *rig) compares() {
	r.t.Helper()
	info, err := r.js.StreamInfo(native.MailboxStream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	loss := native.FanoutLoss{Value: strings.Repeat("1", 32), At: uint64(time.Now().UnixMilli()), StreamID: info.Config.Metadata[bus.StreamIDMetadataKey]}
	if answer, err := r.rows.WriteLoss(r.ctx, native.FanoutLossStoreMailboxes, loss, 0); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the mailboxes' loss value: %+v %v", answer, err)
	}
	settings := duties.Settings{
		Clock: clock.Real(), Logger: slog.New(slog.NewTextHandler(r.t.Output(), nil)), Places: stores.NewPlaces(), Holder: id.New(),
		Hold:  func() (stores.Conns, func()) { return r.conns, func() {} },
		Holds: func(string, bool) {}, Ran: func(string) {}, Open: func(int) {}, Unread: func(string, error) {},
	}
	keeper := lists.NewKeeper(lists.Settings{Clock: clock.Real(), Found: func(lists.Case, string) {}, Done: func(lists.Did) {}})
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		duties.Keep(ctx, settings, stores.DutyLists, duties.Comparison(settings.Clock, keeper, func(context.Context) error { return nil }))
	}()
	r.t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(r.t, "the comparison to end", done)
	})
}

func TestLiveMailOfANameThatTheBackupLacksReachesTheSessionThatReplacedIt(t *testing.T) {
	r := newRig(t)
	first, second, third := named(3, true), named(4, true), named(5, true)
	oldest, next, newest := first(), second(), third()
	r.list(oldest)
	stopped := r.list(next)
	for _, name := range []string{oldest, next} {
		r.write(name, "earlier", *r.of[name][0])
	}
	r.places(stopped)
	r.list(newest)
	r.replacedAfterTheBackup(oldest, next)
	r.replacedAfterTheBackup(next, newest)
	place := r.list(newest)
	r.row(newest)
	r.compares()
	reaches := func(when string) {
		t.Helper()
		if got := r.copiedAfterATakeover(oldest, place); !slices.Equal(got, []string{newest}) {
			t.Errorf("%s: the eight slices copy the mail of %s for %v, want %s alone", when, oldest, got, newest)
		}
	}
	reaches("before the comparison")
	r.places(place)
	r.comparisonEnds()
	_, held, err := r.store.ReadReplaced(r.ctx, newest)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, name := range held.Sessions {
		names = append(names, name.Session)
	}
	want := []string{oldest, next}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the record of %s names %v after the comparison, want %v", newest, names, want)
	}
	reaches("after the comparison")
}

func TestLiveASessionThatIsNotComparedYetStillLeadsToItsReader(t *testing.T) {
	r := newRig(t)
	first, second := named(3, true), named(4, true)
	replaced, reader := first(), second()
	r.list(replaced)
	r.write(replaced, "earlier", *r.of[replaced][0])
	r.replacedAfterTheBackup(replaced, reader)
	place := r.list(reader)
	r.record(reader)
	at, _, err := r.store.ReadListCopy(r.ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	r.compared(at.StoreID, replaced)
	if got := r.copiedAfterATakeover(replaced, place); !slices.Equal(got, []string{reader}) {
		t.Errorf("the eight slices copy the mail of %s for %v, want %s alone", replaced, got, reader)
	}
	names, _, err := r.store.ReadReplaced(r.ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish("$KV."+topology.SessionRecordsBucket+"."+names.Key, []byte("no such value"), nats.Context(r.ctx)); err != nil {
		t.Fatal(err)
	}
	if led, err := r.reader.Leads(r.ctx, reader); !errors.Is(err, oldlog.ErrListUnreadable) || !slices.Equal(led, []string{replaced}) {
		t.Errorf("with the record of its names unreadable, %s replaced %v (%v), want %s, which the log names, and the record that cannot be read", reader, led, err, replaced)
	}
}

func TestLiveMailOfAReplacedSessionReachesItsSuccessorByTheLogAlone(t *testing.T) {
	r := newRig(t)
	first, second := named(3, true), named(4, true)
	replaced, listedAgain := first(), first()
	to := map[string]string{replaced: second(), listedAgain: second()}
	for session, successor := range to {
		r.list(session)
		r.replacedAfterTheBackup(session, successor)
		r.list(successor)
	}
	r.list(listedAgain)
	for session, successor := range to {
		if got := r.copiedAfterATakeover(session, r.of[session][1].Seq); !slices.Equal(got, []string{successor}) {
			t.Errorf("without a record, a row, a place and a duty the eight slices copy the mail right after the handover of %s for %v, want %s alone", session, got, successor)
		}
	}
}

func (r *rig) renewLog(through uint64) {
	r.t.Helper()
	loss, revision, err := r.rows.ReadLoss(r.ctx, native.FanoutLossStoreLog)
	if err != nil {
		r.t.Fatal(err)
	}
	loss.Value, loss.Before, loss.Through = id.New(), loss.Value, through
	if answer, err := r.rows.WriteLoss(r.ctx, native.FanoutLossStoreLog, loss, revision); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the log's new loss value: %+v %v", answer, err)
	}
	r.logID = look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String()
}

// The reader is behind, and its mark lies between the handover to it and the list with which the replaced session came
// back. Every place is past both.
func TestLiveAHandoverBelowEveryPlaceIsFoundForASessionThatIsBehind(t *testing.T) {
	r, own, others := newRig(t), named(3, true), named(4, true)
	reader, replaced, other := own(), others(), others()
	for _, session := range []string{replaced, reader} {
		r.list(session)
		r.write(session, "earlier", *r.of[session][0])
	}
	r.replacedAfterTheBackup(replaced, reader)
	at := r.list(other)
	r.list(replaced)
	r.places(r.list(other))
	starts := func(cfg records.Config) (bool, []route.ListEntry, error) {
		entries, err := oldlog.NewWalker(records.New(cfg)).At(r.ctx, reader, native.FanoutBehind{LogID: r.logID, LogSeq: at})
		return slices.ContainsFunc(entries, func(e route.ListEntry) bool { return e.Session == replaced && e.Successor == reader }), entries, err
	}
	shared := r.cfg
	shared.Handovers = records.NewHandovers()
	if found, entries, err := starts(shared); found || err != nil {
		t.Errorf("with every place above it the handover of %s is found: %+v %v", replaced, entries, err)
	}
	r.renewLog(at)
	if found, entries, err := starts(shared); !found || err != nil {
		t.Errorf("under a new loss value of the log, which lowers each place, the session starts from %+v %v, want the handover of %s to it too", entries, err, replaced)
	}
	r.places(r.list(other))
	mark := native.FanoutBehind{
		LogID: r.logID, LogSeq: at, List: json.RawMessage(`{}`), ListLogSeq: r.of[reader][0].Seq, ListLogID: r.logID,
		ListWriteID: r.of[reader][0].Write, ListCountFrom: 1, Reason: native.FanoutBehindCopiesInLine,
	}
	body, err := mark.Encode()
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.FanoutBehindKey(topology.FanoutSliceOf(reader), reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range []struct {
		what     string
		value    []byte
		returned bool
	}{{"stands", body, true}, {"cannot be decoded", []byte("no such value"), true}, {"is not returned by the server", body, false}} {
		if _, err := r.js.Publish(testnats.KVSubject(native.FanoutBucket, key), stored.value, nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
		cfg := r.cfg
		relay, conn := r.relayed(bustest.StartUnreadableCopies, native.FanoutBucket)
		cfg.State = r.stateOn(conn)
		if !stored.returned {
			relay.Fail(bustest.LastRead, testnats.KVSubject(native.FanoutBucket, key), -1)
		}
		if found, entries, err := starts(cfg); err != nil || !found {
			t.Errorf("with a mark that %s the session starts from %+v %v, want the handover of %s to it too", stored.what, entries, err, replaced)
		}
	}

	r.compares()
	r.comparisonEnds()
	if found, entries, err := starts(r.cfg); err != nil || !found {
		t.Errorf("after the comparison the session that is still behind starts from %+v %v, want the handover of %s too, which has come back since", entries, err, replaced)
	}
}

// The first slice of a process that starts after a recovery looks for the handovers of all of them, and a slice that
// starts later can go back further.
func TestLiveASliceThatGoesBackFurtherThanTheFirstFindsItsHandover(t *testing.T) {
	r, own, others := newRig(t), named(3, true), named(4, true)
	reader, replaced, other := own(), others(), others()
	for _, session := range []string{replaced, reader} {
		r.list(session)
		r.write(session, "earlier", *r.of[session][0])
	}
	r.replacedAfterTheBackup(replaced, reader)
	further := r.list(other)
	r.list(replaced)
	at := r.list(other)
	r.places(at)
	r.renewLog(at)
	cfg := r.cfg
	cfg.Handovers = records.NewHandovers()
	starts := func(of int, place uint64) []slice.StoredList {
		r.placeOf(of, place)
		lists, err := records.New(cfg).Entries(r.ctx, of, r.logID, place)
		if err != nil {
			t.Fatal(err)
		}
		return lists
	}
	starts(topology.FanoutSliceOf(replaced), at)
	lists := starts(topology.FanoutSliceOf(reader), further)
	if !slices.ContainsFunc(lists, func(l slice.StoredList) bool { return l.Entry.Session == replaced && l.Entry.Successor == reader }) {
		t.Errorf("the slice of %s goes back to message %d and starts from %+v, want the handover of %s to it too", reader, further, lists, replaced)
	}
}

// Mailboxes with a new identity give the log a new loss value, and a record names the one under which it was written.
func TestLiveAListStaysFoundUnderTheSecondNewLossValueOfTheLog(t *testing.T) {
	r, own, others := newRig(t), named(3, true), named(4, true)
	session, other := own(), others()
	list := r.list(session)
	r.write(session, "", *r.of[session][0])
	r.row(session)
	last := r.list(other)
	for values := range 3 {
		lists, err := r.reader.Entries(r.ctx, 3, r.logID, last)
		if err != nil || !slices.ContainsFunc(lists, func(l slice.StoredList) bool { return l.Entry.Session == session && l.Entry.Seq == list }) {
			t.Errorf("after %d new values the slice starts from %+v %v, want the list %d of %s", values, lists, err, list, session)
		}
		entries, err := oldlog.NewWalker(r.reader).At(r.ctx, session, native.FanoutBehind{LogID: r.logID, LogSeq: last})
		if err != nil || !slices.ContainsFunc(entries, func(e route.ListEntry) bool { return e.Session == session && e.OwnSeq == list }) {
			t.Errorf("after %d new values a mark of %s goes by %+v %v, want the list %d", values, session, entries, err, list)
		}
		r.renewLog(last)
	}
}
