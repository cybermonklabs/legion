//go:build natslive

package records_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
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
	if _, err := walker.Ahead(r.ctx, row, mark); !unreadOf(err, row) {
		t.Errorf("a handover to a session with an unreadable row is answered with %v, want the session named as not readable", err)
	}
	if entries, err := walker.At(r.ctx, names, mark); !unreadOf(err, names) || len(entries) != 1 {
		t.Errorf("a session whose record of replaced names is unreadable is answered with %v and %v, want its own entry and the session named as not readable", entries, err)
	}
	if entries, err := walker.Ahead(r.ctx, names, mark); err != nil || len(entries) != 1 {
		t.Errorf("a handover to that session is answered with %v and %v, want its own entry", entries, err)
	}
}

func unreadOf(err error, session string) bool {
	var unread *oldlog.UnreadError
	return errors.As(err, &unread) && errors.Is(unread.Names[session], oldlog.ErrListUnreadable)
}
