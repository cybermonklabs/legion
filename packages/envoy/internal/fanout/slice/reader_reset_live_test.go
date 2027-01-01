//go:build natslive && unix

package slice

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const rowsStream = "KV_" + native.FanoutBucket

// startsAbove stands before target and has the reader begin above the number that it is set back to, as long as
// above gives a number, like a reader whose new leader was away.
func (r *rig) startsAbove(target, stream, durable string, above func() uint64) string {
	r.t.Helper()
	const asked = "test.reader-reset"
	relay := testnats.StartUnansweredRelayOn(r.t, target, "$JS.API.CONSUMER.RESET."+stream+"."+durable)
	conn := testnats.Connect(r.t, target)
	r.t.Cleanup(conn.Close)
	if _, err := conn.Subscribe(asked, func(request *nats.Msg) {
		answer, err := conn.RequestWithContext(r.ctx, relay.Subject(), request.Data)
		if seq := above(); err == nil && seq != 0 {
			var later *nats.Msg
			if later, err = conn.RequestWithContext(r.ctx, relay.Subject(), fmt.Appendf(nil, `{"seq":%d}`, seq+1)); err == nil {
				answer.Data, err = pendingOf(answer.Data, later.Data)
			}
		}
		if err == nil {
			_ = request.Respond(answer.Data)
		}
	}); err != nil {
		r.t.Fatal(err)
	}
	if err := conn.FlushWithContext(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	relay.Misdirect(0, math.MaxInt, asked)
	return relay.URL()
}

func pendingOf(answer, later []byte) ([]byte, error) {
	var told, stands map[string]json.RawMessage
	if err := json.Unmarshal(answer, &told); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(later, &stands); err != nil {
		return nil, err
	}
	told["num_pending"] = stands["num_pending"]
	return json.Marshal(told)
}

func (r *rig) statesOn(url string) *placeTimes {
	r.t.Helper()
	conn := testnats.Connect(r.t, url)
	r.t.Cleanup(conn.Close)
	_, raw := streams(r.t, conn)
	kv, err := bus.OpenKeyValue(r.ctx, conn, raw, native.FanoutBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	return &placeTimes{State: state.New(kv), own: r.slice}
}

func TestANewOwnerBeginsOnlyWithEveryRowAndMark(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	behind, other := rig.name(0), rig.name(1)
	first := rig.owns("first", rig.mail(other, "served"))
	first.stop()
	_, row := rig.row(other)
	owed := rig.mail(behind, "owed")
	rig.putPlace(rig.placeAt(owed))
	rig.standsBehind(behind, rig.owedMark(behind, owed))
	_, mark, err := rig.states.ReadBehind(rig.ctx, rig.slice, behind)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		above    uint64
		starting bool
	}{
		{"a_row", row, false},
		{"a_mark", mark, false},
		{"a_mark_and_a_server_that_has_just_started", mark, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.in(t)
			var cut, counts atomic.Int32
			url := rig.startsAbove(rig.cluster.Servers[0].URL(), rowsStream, topology.FanoutRowsReaderName(rig.slice), func() uint64 {
				if cut.Add(1) > 2 {
					return 0
				}
				return c.above
			})
			member := testnats.StartStartingMember(t, url, rowsStream)
			d := rig.takeover(c.name)
			d.Kept = rig.statesOn(member.URL())
			if c.starting {
				member.Answers(func(ofSubjects bool) bool { return ofSubjects && counts.Add(1) <= 4 })
			}
			start := testwait.Receive(t, "the slice to be taken", rig.takingWith(d))
			if _, stands := start.Behind[behind]; !stands || len(start.Rows) != 2 {
				t.Fatalf("the reader left out %s twice, and the new owner begins with %d rows and the mark %t, want both rows and the mark", c.name, len(start.Rows), stands)
			}
			if passes := cut.Load(); passes != 3 {
				t.Errorf("the new owner read its rows %d times, want 3", passes)
			}
			if asked := counts.Load(); c.starting && asked <= 4 {
				t.Errorf("the keys were counted %d times, want more than the 4 of the starting server", asked)
			}
		})
	}

	marks := make(<-chan marked)
	later := rig.mail(behind, "later")
	run := rig.runner(rig.take("last"), func(_ *Config, d *Dependencies) { marks = tellMarks(d) })
	run.begin()
	rig.passed(later)
	rig.giveOwed(run, testwait.Receive(t, "the mark to reach the old-log pass", marks))
	testwait.Until(t, "the later mail behind the owed mail", func() ([]uint64, bool) {
		got := sourcesOf(rig.copies(behind))
		return got, len(got) > 1 && slices.Equal(got[len(got)-2:], []uint64{owed, later})
	})
}

func TestTheReadingGoesOnFromItsPlaceWhereverTheReaderBegins(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	want := sourcesOf(rig.copies(session))
	var last uint64
	for i := range 6 {
		last = rig.mail(session, fmt.Sprint("waits ", i))
		want = append(want, last)
	}
	var resets atomic.Int32
	conn := testnats.Connect(t, rig.startsAbove(rig.cluster.Servers[0].URL(), bus.Stream, topology.FanoutLogReaderName(rig.slice), func() uint64 {
		if resets.Add(1) > 1 {
			return 0
		}
		return last - 3
	}))
	t.Cleanup(conn.Close)
	js, _ := streams(t, conn)
	run := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) { d.Log = js })
	run.begin()
	rig.passed(last)
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, want) {
		t.Fatalf("the reader began at message %d, and the session has copies of %v, want %v", last-2, got, want)
	}
}

// followerOf is a server that leads neither stream nor the cluster, and that the rig's connection does not use.
func (r *rig) followerOf(streams ...string) int {
	r.t.Helper()
	leads := map[string]bool{r.cluster.Name(r.cluster.MetaLeader()): true}
	for _, stream := range streams {
		info, err := r.raw.StreamInfo(stream, nats.Context(r.ctx))
		if err != nil {
			r.t.Fatal(err)
		}
		leads[info.Cluster.Leader] = true
	}
	for i, server := range r.cluster.Servers {
		if !leads[r.cluster.Name(i)] && server.URL() != r.conn.ConnectedUrl() {
			return i
		}
	}
	return -1
}

func (r *rig) leadsReader(stream, durable string, member int) {
	r.t.Helper()
	want, asked := r.cluster.Name(member), time.Time{}
	testwait.Until(r.t, want+" to lead the reader "+durable, func() (string, bool) {
		info, err := r.raw.ConsumerInfo(stream, durable, nats.Context(r.ctx))
		if err != nil || info.Cluster == nil {
			return fmt.Sprint(err), false
		}
		if info.Cluster.Leader != want && info.Cluster.Leader != "" && time.Since(asked) > 2*time.Second {
			asked = time.Now()
			_, _ = r.conn.RequestWithContext(r.ctx, "$JS.API.CONSUMER.LEADER.STEPDOWN."+stream+"."+durable, fmt.Appendf(nil, `{"placement":{"preferred":%q}}`, want))
		}
		return info.Cluster.Leader, info.Cluster.Leader == want
	})
}

func TestAServerThatWasAwayForAResetLeadsNoReaderPastAMessage(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	behind, other := rig.name(0), rig.name(1)
	away := rig.followerOf(bus.Stream, rowsStream)
	if away < 0 {
		rig.cluster.MoveStreamLeader(t, rowsStream, rig.cluster.Member(mustLead(t, rig, bus.Stream)))
		away = rig.followerOf(bus.Stream, rowsStream)
	}
	if away < 0 {
		t.Fatal("each server leads something, want one that can go away")
	}
	want := sourcesOf(rig.copies(other))
	rig.cluster.Servers[away].Stop(t)
	owed := rig.mail(behind, "owed")
	rig.putPlace(rig.placeAt(owed))
	rig.standsBehind(behind, rig.owedMark(behind, owed))
	one := rig.mail(other, "while the server is away")
	second := rig.owns("second", one)
	second.stop()
	rig.cluster.Servers[away].Start(t)
	rig.cluster.AwaitReady(t)
	two := rig.mail(other, "after its return")
	for _, stream := range []string{bus.Stream, rowsStream} {
		rig.cluster.MoveStreamLeader(t, stream, away)
	}
	rig.leadsReader(bus.Stream, topology.FanoutLogReaderName(rig.slice), away)
	rig.leadsReader(rowsStream, topology.FanoutRowsReaderName(rig.slice), away)
	start := rig.take("third")
	if _, stands := start.Behind[behind]; !stands || len(start.Rows) != 2 {
		t.Fatalf("the returned server leads the reader, and the new owner begins with %d rows and the mark %t, want both rows and the mark", len(start.Rows), stands)
	}
	run := rig.runner(start, nil)
	run.begin()
	rig.passed(two)
	if got := sourcesOf(rig.copies(other)); !slices.Equal(got, append(want, one, two)) {
		t.Fatalf("the returned server leads the log and its reader, and the session has copies of %v, want %v", got, append(want, one, two))
	}
	if got := rig.madeOf(behind, owed); got != 0 {
		t.Fatalf("the owed message %d has %d copies before its pass, want none", owed, got)
	}
}

func mustLead(t *testing.T, rig *rig, stream string) string {
	t.Helper()
	info, err := rig.raw.StreamInfo(stream, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	return info.Cluster.Leader
}
