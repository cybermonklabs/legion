package rolestore_test

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The copy of the leases has each lease of the bucket, or it is an error: a role that it leaves out looks as if
// nobody held it.
func TestTheCopyOfTheLeasesLeavesNoneOut(t *testing.T) {
	r := start(t)
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
	t.Run("in a process that has just opened its stores", func(t *testing.T) { openedIsWhole(t, r) })
	t.Run("of a bucket whose last lease was deleted", func(t *testing.T) { emptiedIsWhole(t, r) })
	t.Run("while the leader does not find the newest one", func(t *testing.T) { newestIsNotFound(t, r) })
	t.Run("while the leader cannot open the block of two", func(t *testing.T) { blockDoesNotOpen(t, r) })
}

func awaitCopy(t *testing.T, stores roleservice.Stores, want ...string) {
	t.Helper()
	testwait.Until(t, "the copy to be whole", func() ([]string, bool) {
		all, err := stores.Held.All(testwait.Context(t))
		if err != nil {
			return []string{err.Error()}, false
		}
		held := slices.Sorted(maps.Keys(all))
		return held, slices.Equal(held, want)
	})
}

func openedIsWhole(t *testing.T, r *rig) {
	client := r.client(t, r.cluster.URL())
	for i := range 40 {
		if all, err := r.open(t, client).Held.All(testwait.Context(t)); err != nil || len(all) != 0 {
			t.Fatalf("open %d of an empty bucket: the copy has %d leases (%v)", i, len(all), err)
		}
	}
}

func emptiedIsWhole(t *testing.T, r *rig) {
	r.put(t, bus.RoleLeasesBucket, role, storetest.Record("held"))
	r.empty(t, leasesStream)
	stores := r.open(t, r.client(t, r.cluster.URL()))
	awaitCopy(t, stores)
	if landed, err := stores.Leases.Write(testwait.Context(t), role, storetest.Record("held"), 0); err != nil || !landed {
		t.Fatalf("the first lease after that: %t (%v)", landed, err)
	}
	awaitCopy(t, stores, role)
}

func newestIsNotFound(t *testing.T, r *rig) {
	const other, every = "$KV." + bus.RoleLeasesBucket + ".ACME.architect", "$KV." + bus.RoleLeasesBucket + ".>"
	r.empty(t, leasesStream)
	r.put(t, bus.RoleLeasesBucket, role, storetest.Record("held"))
	r.put(t, bus.RoleLeasesBucket, "ACME.architect", storetest.Record("held"))
	if err := r.js.PurgeStream(leasesStream, &nats.StreamPurgeRequest{Subject: other}); err != nil {
		t.Fatal(err)
	}
	unread := bustest.StartUnreadableKeys(t, r.cluster.Servers[0].URL(), bus.RoleLeasesBucket)
	newest := func(read bustest.StoredRead) bool { return read.Kind == bustest.LastRead && read.Subject == every }
	unread.FailWhere(newest)
	stores := r.open(t, r.client(t, unread.URL()))
	if all, err := stores.Held.All(testwait.Context(t)); err == nil {
		t.Errorf("the copy is whole with %d leases, want an error", len(all))
	}
	if !slices.ContainsFunc(unread.Reads(), newest) {
		t.Error("nobody asked for the newest lease")
	}
	if err := isHeld(testwait.Context(t), stores, role); err != nil {
		t.Errorf("the lease that the leader finds: %v", err)
	}
	unread.Heal()
	awaitCopy(t, stores, role)
}

func blockDoesNotOpen(t *testing.T, r *rig) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	const broken = 2
	small := rolestoretest.Configs()[leasesStream]
	small.MaxBytes = 100_000
	rolestoretest.Delete(t, r.conn, leasesStream)
	rolestoretest.Make(t, r.cluster, r.conn, small)
	signals := roleservice.NewSignals(metrics.New())
	opens := func() *roleservice.Engine {
		return engineOn(r.openWith(t, r.client(t, r.cluster.URL()), signals, slog.New(slog.DiscardHandler)), signals)
	}
	claims := func(engine *roleservice.Engine, session, name string) {
		t.Helper()
		ask := claim
		ask.Role = name
		if got := engine.Claim(testwait.Context(t), agent(session), ask); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("the claim of %s hears %+v", name, got)
		}
	}
	before := opens()
	claims(before, "ses_1", "reviewer")
	claims(before, "ses_2", "architect")
	for range 4 {
		r.put(t, bus.RoleLeasesBucket, "filler", make([]byte, 10_000))
	}

	block := filepath.Join(r.cluster.Servers[broken].StoreDir(), "jetstream", "$G", "streams", leasesStream, "msgs", "1.blk")
	chmod := func(mode os.FileMode) {
		if err := os.Chmod(block, mode); err != nil {
			t.Fatal(err)
		}
	}
	last := r.last(t, leasesStream)
	r.cluster.AwaitStreamStored(t, "$G", leasesStream, 3, last)
	r.cluster.Servers[broken].Stop(t)
	chmod(0)
	r.cluster.Servers[broken].Start(t)
	r.cluster.AwaitReady(t)
	r.cluster.AwaitStreamStored(t, "$G", leasesStream, 3, last)
	r.cluster.MoveStreamLeader(t, leasesStream, broken)
	newest := last
	for ; newest > 0; newest-- {
		if _, err := r.js.GetMsg(leasesStream, newest); err != nil {
			break
		}
		if err := r.js.DeleteMsg(leasesStream, newest); err != nil {
			t.Fatal(err)
		}
	}
	if newest == last || newest == 0 {
		t.Fatalf("the leader finds messages down to %d of %d, want some of them", newest, last)
	}

	served := func() map[string]string {
		servers := map[string]string{}
		for consumer := range r.js.Consumers(leasesStream) {
			servers[consumer.Name] = consumer.Cluster.Leader
		}
		return servers
	}
	engine := testwait.Until(t, "a copy whose watch the broken server serves", func() (*roleservice.Engine, bool) {
		others := served()
		engine := opens()
		for consumer, server := range served() {
			if _, other := others[consumer]; !other && server == r.cluster.Name(broken) {
				return engine, true
			}
		}
		return engine, false
	})
	holders := func() ([]string, bool) {
		answer := engine.Holders(testwait.Context(t), rolelease.Caller{Kind: rolelease.CallerDispatch, SeesAll: true}, native.RoleHoldersRequest{})
		held := []string{string(answer.Result)}
		for _, h := range answer.Holders {
			held = append(held, h.Session)
		}
		slices.Sort(held)
		return held, answer.Result == native.RoleHoldersResultPage
	}
	unknown := func(when string) {
		t.Helper()
		stored := r.last(t, leasesStream)
		if held, known := holders(); known {
			t.Errorf("%s the holders are %q, want no answer", when, held)
		}
		if err := engine.Pass(testwait.Context(t)); err == nil {
			t.Errorf("%s a pass is whole", when)
		}
		if after := r.last(t, leasesStream); after != stored {
			t.Errorf("%s a pass wrote: the leases went from %d to %d", when, stored, after)
		}
	}
	unknown("at the start")
	claims(engine, "ses_3", "tester")
	unknown("after a claim of another role")
	chmod(0o640)
	want := []string{string(native.RoleHoldersResultPage), "ses_1", "ses_2", "ses_3"}
	testwait.Until(t, "the holders to be known", func() ([]string, bool) {
		held, _ := holders()
		return held, slices.Equal(held, want)
	})
	if err := engine.Pass(testwait.Context(t)); err != nil {
		t.Errorf("a pass once the block opens again: %v", err)
	}
}
