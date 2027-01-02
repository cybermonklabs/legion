//go:build natslive

package records_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/oldlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/records"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/slice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestLiveAHandoverThatTheRecordHasOnlyBegunCountsFromTheLog(t *testing.T) {
	const of = 3
	r, own, others := newRig(t), named(of, true), named(of, false)
	next, onlyBegun, goneOn, replaced := own(), own(), own(), others()
	for _, session := range []string{next, onlyBegun, goneOn, replaced} {
		r.list(session)
		r.record(session)
	}
	begin := func(session, write string) {
		t.Helper()
		at, held, err := r.store.ReadListCopy(r.ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		list := r.of[session][0]
		held.Writing = &stores.WritingList{
			LogID: r.logID, Write: write, Count: list.Count + 1, After: list.Seq, WriteBefore: list.Write,
			Why: "change", Above: list.Seq, Since: time.Now().UnixMilli(), List: list.List,
		}
		if written, err := r.store.WriteListCopy(r.ctx, 5*time.Second, at, held, false); err != nil || written.WriteError != nil {
			t.Fatalf("the record of %s: %v %v", session, err, written.WriteError)
		}
	}
	begin(onlyBegun, id.New())
	earlier := r.handover(goneOn, next)
	begin(goneOn, r.of[goneOn][1].Write)
	place := r.handover(replaced, next)
	begin(replaced, r.of[replaced][1].Write)
	later := r.list(goneOn)

	lists, err := r.reader.Entries(r.ctx, of, r.logID, place)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, list := range lists {
		got = append(got, fmt.Sprintf("%s %s %d", list.Entry.Session, list.Entry.Kind, list.Entry.Seq))
	}
	for _, want := range []string{fmt.Sprintf("%s handover %d", replaced, place), fmt.Sprintf("%s list %d", onlyBegun, r.of[onlyBegun][0].Seq), fmt.Sprintf("%s list %d", goneOn, later), fmt.Sprintf("%s handover %d", goneOn, earlier)} {
		if !slices.Contains(got, want) {
			t.Errorf("the slice of the successor starts from %q, want %q among them", got, want)
		}
	}
}

func TestLiveAValueThatCannotBeReadIsToldWithItsSession(t *testing.T) {
	r, own := newRig(t), named(3, true)
	damage := func(stream, key string) {
		t.Helper()
		if _, err := r.js.Publish("$KV."+stream+"."+key, []byte("no such value"), nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
	}
	row, names := own(), own()
	for _, session := range []string{row, names} {
		r.list(session)
		r.record(session)
	}
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(row), row)
	if err != nil {
		t.Fatal(err)
	}
	damage(native.FanoutBucket, key)
	at, _, err := r.store.ReadReplaced(r.ctx, names)
	if err != nil {
		t.Fatal(err)
	}
	damage(topology.SessionRecordsBucket, at.Key)
	walker, mark := oldlog.NewWalker(r.reader), native.FanoutBehind{LogID: r.logID, LogSeq: r.of[names][0].Seq + 1}
	if _, err := walker.At(r.ctx, row, mark); !unreadOf(err, row) {
		t.Errorf("a handover to a session with an unreadable row is answered with %v, want the session named as not readable", err)
	}
	if entries, err := walker.At(r.ctx, names, mark); !unreadOf(err, names) || len(entries) != 1 {
		t.Errorf("a session whose record of replaced names is unreadable is answered with %v and %v, want its own entry and the session named as not readable", entries, err)
	}
	last := own()
	r.handover(names, last)
	if led, err := r.reader.Leads(r.ctx, last); !errors.Is(err, oldlog.ErrListUnreadable) || !slices.Equal(led, []string{names}) {
		t.Errorf("the successor of that session replaced %v (%v), want %v and the record that cannot be read", led, err, []string{names})
	}

	bare, damaged, whole := own(), own(), own()
	stands := r.list(bare)
	if key, err = native.FanoutRowKey(topology.FanoutSliceOf(bare), bare); err != nil {
		t.Fatal(err)
	}
	damage(native.FanoutBucket, key)
	lost, place := r.list(damaged), r.list(whole)
	for range 2 {
		r.list(damaged)
	}
	for _, session := range []string{damaged, whole} {
		r.record(session)
	}
	cfg := r.cfg
	cfg.Log = r.withoutReading(lost)
	lists, err := records.New(cfg).Entries(r.ctx, 3, r.logID, place)
	var unread *records.UnreadError
	if !errors.As(err, &unread) || !errors.Is(unread.Sessions[damaged], oldlog.ErrListUnreadable) || unread.Sessions[whole] != nil {
		t.Errorf("with a list that stands in the log and that no server can read the slice starts with %v, want that session alone named for it", err)
	}
	if !slices.ContainsFunc(lists, func(list slice.StoredList) bool { return list.Entry.Session == whole }) {
		t.Error("the slice starts without the list of another session")
	}
	if !slices.ContainsFunc(lists, func(list slice.StoredList) bool { return list.Entry.Session == bare && list.Entry.Seq == stands }) {
		t.Error("a session without a record and with an unreadable row starts without the list that the log holds, so it gets no mail and no gap")
	}

	newest := r.of[damaged][2].Seq
	cfg.Log = r.withoutReading(r.of[damaged][1].Seq)
	entries, err := oldlog.NewWalker(records.New(cfg)).At(r.ctx, damaged, native.FanoutBehind{LogID: r.logID, LogSeq: newest + 1})
	if err != nil || len(entries) != 1 || entries[0].Seq != newest {
		t.Errorf("a session whose older list no server can read is answered with %v and %v, want its newest list, which its record holds", entries, err)
	}
}

// relayed gives a connection on which the reads of bucket that the test fails are not answered with a message.
func (r *rig) relayed(start func(testing.TB, string, string) *bustest.UnreadableReads, bucket string) (*bustest.UnreadableReads, *nats.Conn) {
	r.t.Helper()
	relay := start(r.t, r.conn.ConnectedUrl(), bucket)
	conn := testnats.Connect(r.t, relay.URL(), nats.ReconnectBufSize(-1))
	r.t.Cleanup(conn.Close)
	return relay, conn
}

func (r *rig) stateOn(conn *nats.Conn) *state.State {
	r.t.Helper()
	js, err := bus.JetStreamOn(conn)
	if err != nil {
		r.t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(r.ctx, conn, js, native.FanoutBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	return state.New(kv)
}

// The leader lists each of these records and does not return it, as where a block of its store is damaged. No other copy
// of the rows' stream gives one either.
func TestLiveARecordThatTheServerCannotReturnIsToldWithItsSession(t *testing.T) {
	r, own := newRig(t), named(3, true)
	names, list, row, next, replaced, before := own(), own(), own(), own(), own(), own()
	for _, session := range []string{names, list, row, next, replaced, before} {
		r.list(session)
	}
	r.handover(before, names)
	for _, session := range []string{names, list, row, next, before} {
		r.record(session)
	}
	r.row(row)
	r.replacedAfterTheBackup(replaced, next)
	at, _, err := r.store.ReadListCopy(r.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	r.places(r.list(named(4, true)()))
	r.compared(at.StoreID)
	kept, conn := r.relayed(bustest.StartUnreadableKeys, topology.SessionRecordsBucket)
	rows, rowsConn := r.relayed(bustest.StartUnreadableCopies, native.FanoutBucket)
	places := stores.NewPlaces()
	cfg := r.cfg
	cfg.State = r.stateOn(rowsConn)
	cfg.Records = func() (*stores.Store, error) {
		return stores.New(stores.Conns{Log: conn, Native: conn}, places, stores.SignIn, new(bus.LeaderAsks))
	}
	reader := records.New(cfg)
	if led, err := reader.Leads(r.ctx, next); err != nil || len(led) != 0 {
		t.Fatalf("while every record is readable the session replaced %v (%v), want nobody", led, err)
	}

	rowKey, err := native.FanoutRowKey(topology.FanoutSliceOf(row), row)
	if err != nil {
		t.Fatal(err)
	}
	namesAt, _, err := r.store.ReadReplaced(r.ctx, names)
	if err != nil {
		t.Fatal(err)
	}
	listAt, _, err := r.store.ReadListCopy(r.ctx, list)
	if err != nil {
		t.Fatal(err)
	}
	kept.Fail(bustest.LastRead, testnats.KVSubject(topology.SessionRecordsBucket, namesAt.Key), -1)
	kept.Fail(bustest.LastRead, testnats.KVSubject(topology.SessionRecordsBucket, listAt.Key), -1)
	rows.Fail(bustest.LastRead, testnats.KVSubject(native.FanoutBucket, rowKey), -1)
	end := r.of[replaced][1].Seq + 1
	for what, session := range map[string]string{"names that it replaced": names, "list": list, "row": row} {
		if _, err := oldlog.NewWalker(reader).At(r.ctx, session, native.FanoutBehind{LogID: r.logID, LogSeq: end}); !unreadOf(err, session) {
			t.Errorf("a session whose record of the %s the server does not return is answered with %v, want the session named as not readable", what, err)
		}
	}
	lists, err := reader.Entries(r.ctx, 3, r.logID, end)
	var unread *records.UnreadError
	want := []string{names, list}
	slices.Sort(want)
	if !errors.As(err, &unread) || !slices.Equal(unread.Unread(), want) {
		t.Errorf("a slice starts with %v, want the sessions %v named alone", err, want)
	}
	if !slices.ContainsFunc(lists, func(stood slice.StoredList) bool { return stood.Entry.Session == list }) {
		t.Error("a session whose record the server does not return starts without the list that the log holds, so it gets no mail and no gap")
	}

	for of := range 2 {
		placeKey, err := native.FanoutPlaceKey(of)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.js.Publish(testnats.KVSubject(native.FanoutBucket, placeKey), []byte("no such value"), nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
		if of == 1 {
			rows.Fail(bustest.LastRead, testnats.KVSubject(native.FanoutBucket, placeKey), -1)
		}
	}
	if _, _, err := cfg.State.ReadPlace(r.ctx, 1); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the place that the server does not return is read as %v, so its slice would take this for its first start", err)
	}
	kept.Fail(bustest.LastRead, testnats.KVSubject(topology.SessionRecordsBucket, "duty."+stores.DutyLists), -1)
	if led, err := reader.Leads(r.ctx, next); err != nil || !slices.Equal(led, []string{replaced}) {
		t.Errorf("without the duty's record and two slices' places the session replaced %v (%v), want %s, whose handover stands in the log alone", led, err, replaced)
	}
}

// withoutReading is the log's leader where it lists the message at seq and cannot read it.
func (r *rig) withoutReading(seq uint64) *look.StreamLeader {
	r.t.Helper()
	prefix, conn := "unread-"+id.New(), r.conn
	relay, err := conn.Subscribe(prefix+".>", func(m *nats.Msg) {
		api := "$JS.API" + strings.TrimPrefix(m.Subject, prefix)
		answer, err := conn.Request(api, m.Data, 10*time.Second)
		if err != nil {
			return
		}
		var asked struct{ Seq uint64 }
		if strings.HasPrefix(api, "$JS.API.STREAM.MSG.GET.") && json.Unmarshal(m.Data, &asked) == nil && asked.Seq == seq {
			answer.Data = []byte(`{"error":{"code":500,"err_code":10051,"description":"message not read"}}`)
		}
		_ = m.Respond(answer.Data)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = relay.Unsubscribe() })
	js, err := jetstream.NewWithAPIPrefix(conn, prefix)
	if err != nil {
		r.t.Fatal(err)
	}
	return look.NewStreamLeader(js, bus.Stream)
}

func unreadOf(err error, session string) bool {
	var unread *oldlog.UnreadError
	return errors.As(err, &unread) && errors.Is(unread.Names[session], oldlog.ErrListUnreadable)
}
