//go:build natslive

package records_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/records"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// copiedAfterATakeover gives the sessions for which any of the eight slices copies direct mail of a session, where
// each slice knows only what it starts from behind message place.
func (r *rig) copiedAfterATakeover(session string, place uint64) []string {
	r.t.Helper()
	subject := contracts.AgentTopicPrefix + session
	body, err := json.Marshal(listenerwire.Envelope{EventID: "mail", Source: "agent", SourceEventID: "mail", Topic: subject, DedupeKey: "mail", IssuedAt: time.Now().UnixMilli(), PayloadSummary: "mail", TraceID: "mail"})
	if err != nil {
		r.t.Fatal(err)
	}
	var copied []string
	for of := range native.FanoutSlices {
		lists, err := r.reader.Entries(r.ctx, of, r.logID, place)
		if err != nil {
			r.t.Fatalf("slice %d starts from no lists: %v", of, err)
		}
		routes := route.New(records.Decoder{}, fanouttest.FixtureVisibility{})
		routes.Owns(func(name string) bool { return topology.FanoutSliceOf(name) == of })
		for _, list := range lists {
			routes.Load([]route.ListEntry{list.Entry})
		}
		routes.Begin(place)
		verdict, err := routes.Apply(route.Message{LogID: r.logID, Seq: place + 1, StoredAt: time.Now().UnixNano(), Subject: subject, First: subject, Data: body})
		if err != nil {
			r.t.Fatal(err)
		}
		for _, c := range verdict.Copies {
			copied = append(copied, c.Session)
		}
	}
	return copied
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
