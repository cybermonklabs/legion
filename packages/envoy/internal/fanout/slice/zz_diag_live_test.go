//go:build natslive

package slice

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/topology"
)

func (r *rig) diag(run *running, when string) {
	done := make(chan struct{})
	run.queue.put(func() {
		defer close(done)
		c := run.core
		r.t.Logf("DIAG %s: placed=%+v front=%+v signed=%t short=%d untold=%d ages=%v led=%t looked=%t lookedAt=%v read=%d applied=%d lostPlace=%t stretch=%+v leave=%+v", when, c.placed, *c.front, c.signed, len(c.short), len(c.untold), c.ages != nil, c.led, c.looked != nil, c.lookedAt, c.read, c.applied, c.lostPlace, c.stretch, c.leave())
		for name, s := range c.sessions {
			r.t.Logf("DIAG %s: session %s lists=%d settling=%t ready=%t stood=%+v open=%d sent=%t behind=%+v proof=%+v row=%+v judged=%t judging=%t", when, name, len(s.lists), s.settling, c.ready(s), s.stood, len(s.open), s.sent != nil, s.behind, s.proof, s.row, s.judged, s.judging)
		}
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		r.t.Logf("DIAG %s: the core does not answer", when)
	}
}

func (r *rig) diagStores(when string) {
	place, revision, err := r.states.ReadPlace(r.ctx, r.slice)
	sign, _, signErr := r.states.ReadSign(r.ctx, r.slice)
	r.t.Logf("DIAG %s: stored place=%+v rev=%d err=%v sign=%+v err=%v", when, place, revision, err, sign, signErr)
	for _, c := range r.copies(r.name(0)) {
		r.t.Logf("DIAG %s: entry seq=%d kind=%s log_seq=%d", when, c.seq, c.header.Kind, c.header.LogSeq)
	}
}

func TestDiagLost(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	rig.diagStores("after first")
	rig.forget(rig.placeKey())
	log := rig.toldLog()
	log.leads("a", 30*time.Second, nil)
	start := log.take("second")
	t.Logf("DIAG start lost=%t place=%+v lists=%d rows=%d unread=%+v", start.lost, start.Place, len(start.Lists), len(start.Rows), start.Unread)
	run := log.begin(start)
	for _, after := range []time.Duration{time.Second, 4 * time.Second, 5 * time.Second} {
		time.Sleep(after)
		rig.diag(run, fmt.Sprint("lost, after ", after))
		rig.diagStores("lost")
	}
}

func TestDiagMissing(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.servedOnce(1)
	one := rig.copies(session)[0]
	missing, later := rig.mail(session, "missing"), rig.mail(session, "later")
	rig.storedCopy(session, one.seq, later, strings.Repeat("ab", 32))
	last := rig.mail(session, "last")
	second := rig.owns("second", last)
	rig.diagStores("after second")
	second.stop()
	rig.putPlace(rig.placeAt(one.header.LogSeq))
	rig.diagStores("put back for third")
	third := rig.owns("third", last)
	third.stop()
	rig.diagStores("after third")
	log := rig.toldLog()
	log.leads("a", settled, map[uint64]time.Time{missing: time.Now().Add(-time.Hour)})
	start := log.take("fourth")
	t.Logf("DIAG fourth took: missing=%d place=%+v start=%+v copies=%+v compared=%+v", missing, start.Place, lookStart(start.Place), start.copies, start.compared)
}

func TestDiagReset(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	away := rig.canGoAway()
	durable := topology.FanoutLogReaderName(rig.slice)
	say := func(when string) {
		info, err := rig.raw.ConsumerInfo(bus.Stream, durable, nats.MaxWait(2*time.Second))
		if err != nil {
			t.Logf("DIAG %s: consumer %v", when, err)
			return
		}
		t.Logf("DIAG %s: consumer leader=%s", when, info.Cluster.Leader)
		for _, r := range info.Cluster.Replicas {
			t.Logf("DIAG %s:   replica %s current=%t offline=%t lag=%d active=%s", when, r.Name, r.Current, r.Offline, r.Lag, r.Active)
		}
	}
	say("before")
	rig.cluster.Servers[away].Stop(t)
	say("away")
	last := rig.mail(rig.name(1), "while away")
	second := rig.owns("second", last)
	second.stop()
	say("owned while away")
	rig.cluster.Servers[away].Start(t)
	rig.cluster.AwaitReady(t)
	rig.cluster.MoveStreamLeader(t, bus.Stream, away)
	say("stream moved to " + rig.cluster.Name(away))
	for i := range 6 {
		answer, err := rig.conn.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+durable, fmt.Appendf(nil, `{"placement":{"preferred":%q}}`, rig.cluster.Name(away)), 2*time.Second)
		if err != nil {
			t.Logf("DIAG step down %d: %v", i, err)
		} else {
			t.Logf("DIAG step down %d: %s", i, answer.Data)
		}
		time.Sleep(2 * time.Second)
		say(fmt.Sprint("after step down ", i))
	}
}

func TestDiagDamaged(t *testing.T) {
	rig := newRig(t)
	var last uint64
	for i := range 8 {
		last = rig.mail(rig.foreign(), fmt.Sprint("before ", i))
	}
	say := func(when string) (string, uint64) {
		info, err := rig.raw.StreamInfo(bus.Stream, nats.MaxWait(time.Second))
		if err != nil || info.Cluster == nil {
			t.Logf("DIAG %s: info %v", when, err)
			return "", 0
		}
		t.Logf("DIAG %s: leader=%s since=%v last=%d", when, info.Cluster.Leader, info.Cluster.LeaderSince, info.State.LastSeq)
		return info.Cluster.Leader, info.State.LastSeq
	}
	leader, _ := say("before")
	spoil(t, rig.lastBlock(rig.cluster.Member(leader)), last-2)
	began := time.Now()
	for time.Since(began) < 40*time.Second {
		_, _ = rig.raw.GetMsg(bus.Stream, 1, nats.MaxWait(time.Second))
		if _, now := say("waiting"); now != 0 && now < last {
			break
		}
		time.Sleep(time.Second)
	}
	for i := range 8 {
		ack, err := rig.raw.Publish("notifications.agent."+rig.foreign(), fmt.Append(nil, "after ", i), nats.AckWait(2*time.Second))
		t.Logf("DIAG publish %d: %+v %v", i, ack, err)
		say(fmt.Sprint("after publish ", i))
	}
	t.Logf("DIAG server log:\n%s", strings.Join(lastLines(rig.cluster.Servers[rig.cluster.Member(leader)].Log(), 12), "\n"))
}

func lastLines(text string, n int) []string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return lines[max(0, len(lines)-n):]
}
