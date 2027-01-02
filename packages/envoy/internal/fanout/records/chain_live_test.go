//go:build natslive

package records_test

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// copiedAfterATakeover gives the sessions for which any of the eight slices copies direct mail of a session, where
// each slice knows only what it starts from behind message place.
func (r *rig) copiedAfterATakeover(session string, place uint64) []string {
	r.t.Helper()
	var copied []string
	for of := range native.FanoutSlices {
		copied = append(copied, r.copiedBy(r.reader, of, session, place)...)
	}
	return copied
}

// copiedBy is copiedAfterATakeover of one slice, which starts from what reader gives it. It reads the entries between
// that start and the mail in the log.
func (r *rig) copiedBy(reader *records.Reader, of int, session string, place uint64, entries ...uint64) (copied []string) {
	r.t.Helper()
	lists, err := reader.Entries(r.ctx, of, r.logID, place)
	if err != nil {
		r.t.Fatalf("slice %d starts from no lists: %v", of, err)
	}
	routes := route.New(records.Decoder{}, fanouttest.FixtureVisibility{})
	routes.Owns(func(name string) bool { return topology.FanoutSliceOf(name) == of })
	for _, list := range lists {
		routes.Load([]route.ListEntry{list.Entry})
	}
	routes.Begin(place)
	subject := contracts.AgentTopicPrefix + session
	body, err := json.Marshal(listenerwire.Envelope{EventID: "mail", Source: "agent", SourceEventID: "mail", Topic: subject, DedupeKey: "mail", IssuedAt: time.Now().UnixMilli(), PayloadSummary: "mail", TraceID: "mail"})
	if err != nil {
		r.t.Fatal(err)
	}
	mail := route.Message{LogID: r.logID, Seq: place + 1, StoredAt: time.Now().UnixNano(), Subject: subject, First: subject, Data: body}
	for _, seq := range entries {
		entry, err := r.cfg.Log.Get(r.ctx, seq)
		if err != nil {
			r.t.Fatal(err)
		}
		entry.LogID = r.logID
		if _, err := routes.Apply(entry); err != nil {
			r.t.Fatal(err)
		}
		mail.Seq = seq + 1
	}
	verdict, err := routes.Apply(mail)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range verdict.Copies {
		copied = append(copied, c.Session)
	}
	return copied
}

func TestLiveAHandoverWhileASliceReadsItsListsLeadsTheMailOn(t *testing.T) {
	r, old, to := newRig(t), named(3, true)(), named(4, true)()
	r.list(old)
	place := r.list(to)
	r.record(old)
	r.record(to)
	relay, conn := r.relayed(bustest.StartUnreadableKeys, topology.SessionRecordsBucket)
	var handover uint64
	handsOver := sync.OnceFunc(func() { handover = r.handover(old, to) })
	relay.FailWhere(func(read bustest.StoredRead) bool {
		if strings.HasPrefix(read.Subject, testnats.KVSubject(topology.SessionRecordsBucket, "list.")) {
			handsOver()
		}
		return false
	})
	cfg, places := r.cfg, stores.NewPlaces()
	cfg.Records = func() (*stores.Store, error) {
		return stores.New(stores.Conns{Log: conn, Native: conn}, places, stores.SignIn, new(bus.LeaderAsks))
	}
	reader := records.New(cfg)
	if got := r.copiedBy(reader, 4, old, place, place+1); handover != place+1 || !slices.Equal(got, []string{to}) {
		t.Errorf("slice 4, whose reading of the lists met the handover at message %d, copies the mail behind it for %v, want it at %d, and %s alone", handover, got, place+1, to)
	}
}

func TestLiveMailOfAChainThatLeadsNowhereStaysWithItsSessionAfterATakeover(t *testing.T) {
	r := newRig(t)
	first, second, third := named(3, true), named(4, true), named(5, true)
	for _, c := range []struct {
		name  string
		build func(a, b, c string) uint64
	}{
		{"the next one's own handover is older", func(a, b, c string) uint64 {
			r.handover(b, c)
			return r.handover(a, b)
		}},
		{"the next one is back on the old path", func(a, b, _ string) uint64 {
			r.handover(a, b)
			return r.entry(b, func(l *listentry.List) { l.LeftBy, l.Ended = at(9), "move" })
		}},
		{"the one behind the next is back on the old path", func(a, b, c string) uint64 {
			r.handover(a, b)
			r.handover(b, c)
			return r.entry(c, func(l *listentry.List) { l.LeftBy, l.Ended = at(9), "move" })
		}},
		{"the two lead to each other", func(a, b, _ string) uint64 {
			r.handover(a, b)
			return r.handover(b, a)
		}},
	} {
		names := []string{first(), second(), third()}
		for _, name := range names {
			r.list(name)
		}
		place := c.build(names[0], names[1], names[2])
		for _, name := range names {
			r.record(name)
		}
		if got := r.copiedAfterATakeover(names[0], place); !slices.Equal(got, names[:1]) {
			t.Errorf("%s: the eight slices copy the mail of %s for %v, want it in its own mailbox alone", c.name, names[0], got)
		}
	}
}
