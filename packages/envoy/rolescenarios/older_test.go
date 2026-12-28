package rolescenarios

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	leasesStore = "KV_" + bus.RoleLeasesBucket
	leaseOf     = "$KV." + bus.RoleLeasesBucket + "."
)

func (r *rig) leases() nats.JetStreamContext {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	return js
}

func (r *rig) leasesWritten() uint64 {
	r.t.Helper()
	info, err := r.leases().StreamInfo(leasesStore)
	if err != nil {
		r.t.Fatal(err)
	}
	return info.State.LastSeq
}

func (r *rig) newestLease(of rolelease.Role) *nats.RawStreamMsg {
	r.t.Helper()
	newest, err := r.leases().GetLastMsg(leasesStore, leaseOf+of.Key())
	if err != nil {
		r.t.Fatal(err)
	}
	return newest
}

// hides takes one record out of the leases by its number. Each server then names the one before it, as one that
// searches wrongly does.
func (r *rig) hides(record *nats.RawStreamMsg) {
	r.t.Helper()
	if err := r.leases().DeleteMsg(leasesStore, record.Sequence); err != nil {
		r.t.Fatal(err)
	}
}

// deletesForGood deletes a lease, shows it to the replicas that run, and waits for the note of it to end.
func (r *rig) deletesForGood(of rolelease.Role) {
	r.t.Helper()
	js, err := bus.JetStreamOn(r.admin)
	if err != nil {
		r.t.Fatal(err)
	}
	leases, err := bus.OpenKeyValue(testwait.Context(r.t), r.admin, js, bus.RoleLeasesBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := leases.PurgeWithin(testwait.Context(r.t), of.Key(), r.newestLease(of).Sequence, time.Second); err != nil {
		r.t.Fatal(err)
	}
	r.pass()
	testwait.Until(r.t, "the note of the deletion to end", func() (error, bool) {
		_, err := r.leases().GetLastMsg(leasesStore, leaseOf+of.Key())
		return err, errors.Is(err, nats.ErrMsgNotFound)
	})
}

func (r *rig) notesALoss() {
	r.t.Helper()
	lost := roles.Group{Side: service, LeasesLostAt: r.clock.Now().UTC().Truncate(time.Millisecond)}
	r.serve(lost, lost)
}

func (r *rig) changesConnections() {
	r.t.Helper()
	for _, p := range r.replicas {
		p.dies()
		p.opens(r.cluster.URL())
		p.start()
	}
}

func (a *agent) isFree(when string) {
	a.r.t.Helper()
	if got := a.triesToAsk(); got.Result != native.LeaseResultNoLease {
		a.r.t.Errorf("%s: the question who holds the role hears %+v", when, got)
	}
}

func TestAnOlderLeaseIsNotBelieved(t *testing.T) {
	t.Parallel()
	t.Run("the leader names the lease of the former holder", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		former, stranger := r.agent("ses_former").holds(), r.agent("ses_stranger")
		pushed := r.pushesTo(former)
		holder := r.agent("ses_holder")
		holder.beat()
		if got := holder.claim(hard); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("a hard claim hears %+v", got)
		}
		r.sent(r.daemon, "waits")
		sleeper, worker := r.holder("ses_sleeper", "planner"), r.holder("ses_worker", "author")
		r.pass()
		r.hides(r.newestLease(reviewer))
		r.suspends(sleeper)

		written, copies := r.leasesWritten(), r.inMailbox()
		nobodyIsBelieved := func(when string) {
			t.Helper()
			const unreadable = "envoy_role_service_unreadable_records_total"
			for i, p := range r.replicas {
				before := string(p.series.Text(unreadable))
				if err := p.engine.Pass(testwait.Context(t)); err == nil {
					t.Errorf("%s: a pass of replica %d is whole", when, i)
				}
				if after := string(p.series.Text(unreadable)); after == before {
					t.Errorf("%s: replica %d counts no record that cannot be read: %s", when, i, after)
				}
			}
			holder.nobodyKnows(when, stranger)
			for _, a := range []*agent{former, holder} {
				if got := a.triesToRead(0); got.Result != native.RoleCatchupResultUnavailable {
					t.Errorf("%s: %s reads the mail and hears %+v", when, a.by.identity, got)
				}
			}
			if n := former.takes(pushed); n != 0 {
				t.Errorf("%s: %d pushes go to the former holder", when, n)
			}
			if n := r.wakes(reviewer); n != 0 {
				t.Errorf("%s: the role has %d wakes", when, n)
			}
			if now, left := r.leasesWritten(), r.inMailbox(); now != written || left != copies {
				t.Errorf("%s: the leases went from %d to %d, and the mailboxes from %d copies to %d", when, written, now, copies, left)
			}
			sleeper.ownerHears(when, noAnswer)
			r.send(r.daemon, worker.role, "work "+when, "work "+when)
			if texts := worker.handles(); !slices.Equal(texts, []string{"work " + when}) {
				t.Errorf("%s: the holder of another role handles %q", when, texts)
			}
		}
		nobodyIsBelieved("both agents run")
		r.changesConnections()
		nobodyIsBelieved("after a change of connections")
		r.clock.Pass(301 * time.Second)
		worker.beat()
		nobodyIsBelieved("both agents are silent")

		rolestoretest.Drop(t, r.admin, bus.RoleLeasesBucket, reviewer.Key())
		r.notesALoss()
		r.pass()
		holder.beat()
		if got := holder.triesToRead(0); got.Result != native.RoleCatchupResultClaimAgain {
			t.Errorf("the older lease is deleted and the time noted: the holder reads and hears %+v", got)
		}
		r.clock.Pass(lossWait)
		if got := holder.triesToClaim(soft); got.Result != native.RoleClaimResultHeld {
			t.Errorf("the older lease is deleted and the time noted: the holder claims again and hears %+v", got)
		}
	})
	t.Run("a write comes in before the leader's answer", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		a := r.agent("ses_a").holds()
		r.pass()
		p := r.replicas[0]
		before := r.newestLease(reviewer)
		var once atomic.Bool
		relay := testnats.StartPublishRewriteRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+leasesStore, func(request []byte) ([]byte, error) {
			if !strings.Contains(string(request), reviewer.Key()) || !once.CompareAndSwap(true, false) {
				return request, nil
			}
			rolestoretest.Put(t, r.admin, bus.RoleLeasesBucket, reviewer.Key(), before.Data)
			if err := p.engine.Pass(testwait.Context(t)); err != nil {
				t.Errorf("a pass on the other connection: %v", err)
			}
			return json.Marshal(map[string]uint64{"seq": before.Sequence})
		})
		next := &replica{r: r, series: p.series, signals: p.signals, seen: p.seen}
		next.opens(relay.URL())
		t.Cleanup(func() { next.end() })
		r.onlyThrough(next, func() {
			once.Store(true)
			if got := a.triesToAsk(); got.Result != native.LeaseResultLease || got.HolderEpoch != a.epoch {
				t.Errorf("the question who holds the role hears %+v", got)
			}
			if once.Load() {
				t.Error("no write came in between")
			}
		})
	})
	t.Run("a deleted lease is no older one", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		a := r.agent("ses_a").holds()
		r.pass()
		away := r.replicas[0]
		away.dies()
		away.end()
		r.deletesForGood(reviewer)
		a.isFree("the replica saw the deletion")
		r.clock.Pass(61 * time.Minute)
		away.opens(r.cluster.URL())
		r.onlyThrough(away, func() {
			a.isFree("the replica was away for the deletion")
			if got := a.triesToClaim(soft); got.Result != native.RoleClaimResultHeld {
				t.Errorf("a claim of the free role hears %+v", got)
			}
		})
	})
	t.Run("the bucket is made anew without a note", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		a, other := r.agent("ses_a").holds(), r.agent("ses_other")
		r.pass()
		r.lose(leasesStore)
		a.nobodyKnows("the leases are gone", other)
		r.changesConnections()
		a.nobodyKnows("the leases are gone, after a change of connections", other)
		r.notesALoss()
		r.pass()
		r.clock.Pass(lossWait)
		if got := a.triesToClaim(soft); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("the loss is noted: the agent claims again and hears %+v", got)
		}
		if got := a.triesToAsk(); got.Result != native.LeaseResultLease || got.Holder == nil || got.Holder.Session != "ses_a" {
			t.Errorf("the loss is noted: the question who holds the role hears %+v", got)
		}
	})
	t.Run("a spoiled lease", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		former, holder, other := r.agent("ses_former").holds(), r.agent("ses_holder"), r.agent("ses_other")
		holder.beat()
		holder.claim(hard)
		good := r.newestLease(reviewer)
		r.pass()
		spoils := func() { rolestoretest.Put(t, r.admin, bus.RoleLeasesBucket, reviewer.Key(), []byte(`{"streams":[]}`)) }
		spoils()
		r.hides(good)
		written := r.leasesWritten()
		for _, p := range r.replicas {
			r.onlyThrough(p, func() { former.nobodyKnows("each value that is left is older", other) })
		}
		if now := r.leasesWritten(); now != written {
			t.Errorf("a value that is older than the last good one is written: the leases went from %d to %d", written, now)
		}

		r.notesALoss()
		r.pass()
		r.deletesForGood(reviewer)
		spoils()
		holder.isFree("a deleted lease is spoiled after its note has ended")
	})
}
