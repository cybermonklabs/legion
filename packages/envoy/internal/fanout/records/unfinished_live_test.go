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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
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

	damaged, whole := own(), own()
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
