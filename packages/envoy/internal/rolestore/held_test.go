package rolestore_test

import (
	"bytes"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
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
	t.Run("while one server cannot open the block of two", func(t *testing.T) { blockDoesNotOpen(t, r) })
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
	const newest, late = "ACME.architect", "ACME.planner"
	const every, own = "$KV." + bus.RoleLeasesBucket + ".>", "$KV." + bus.RoleLeasesBucket + "." + newest
	held := storetest.Record("held")
	for _, scene := range []struct {
		name                 string
		stand                []string
		unread, silent, late bool
		want                 map[string][]byte
	}{
		{name: "and reads each by itself", stand: []string{role, newest}, want: map[string][]byte{role: held, newest: held}},
		{name: "nor by itself", stand: []string{role, newest}, unread: true, want: map[string][]byte{role: held, newest: nil}},
		{name: "nor by itself, and the watch does not bring it", stand: []string{newest}, unread: true, silent: true, want: map[string][]byte{newest: nil}},
		{name: "and another is written then", stand: []string{role, newest}, late: true, want: map[string][]byte{role: held, newest: held, late: held}},
	} {
		t.Run(scene.name, func(t *testing.T) {
			r.empty(t, leasesStream)
			for _, key := range scene.stand {
				r.put(t, bus.RoleLeasesBucket, key, held)
			}
			at := r.last(t, leasesStream)
			r.put(t, bus.RoleLeasesBucket, "ACME.tester", held)
			if err := r.js.PurgeStream(leasesStream, &nats.StreamPurgeRequest{Subject: "$KV." + bus.RoleLeasesBucket + ".ACME.tester"}); err != nil {
				t.Fatal(err)
			}
			relay := bustest.StartUnreadableKeys
			if scene.silent {
				relay = bustest.StartUnreadableCopies
			}
			reads := relay(t, r.cluster.Servers[0].URL(), bus.RoleLeasesBucket)
			if scene.unread {
				reads.Damage(own, at)
				reads.Fail(bustest.LastRead, own, -1)
			}
			reads.Fail(bustest.LastRead, every, -1)
			stores := r.open(t, r.client(t, reads.URL()))
			if scene.late {
				r.put(t, bus.RoleLeasesBucket, late, held)
			}
			if all, err := stores.Held.All(testwait.Context(t)); err == nil && !maps.EqualFunc(all, scene.want, bytes.Equal) {
				t.Errorf("the copy is whole with %q, want %q or an error", all, scene.want)
			}
			if !slices.ContainsFunc(reads.Reads(), func(read bustest.StoredRead) bool { return read.Kind == bustest.LastRead && read.Subject == every }) {
				t.Error("nobody asked for the newest lease")
			}
			if scene.silent {
				return
			}
			if err := isHeld(testwait.Context(t), stores, role); err != nil {
				t.Errorf("the lease that the leader finds: %v", err)
			}
			reads.Heal()
			awaitCopy(t, stores, slices.Sorted(maps.Keys(scene.want))...)
		})
	}
}

func blockDoesNotOpen(t *testing.T, r *rig) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	const healthy, broken = 0, 2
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
	last := r.last(t, leasesStream)
	r.cluster.AwaitStreamStored(t, "$G", leasesStream, 3, last)
	r.cluster.Servers[broken].Stop(t)
	if err := os.Chmod(block, 0); err != nil {
		t.Fatal(err)
	}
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
	claims(opens(), "ses_3", "tester")
	r.cluster.AwaitStreamStored(t, "$G", leasesStream, 3, r.last(t, leasesStream))

	served := func() map[string]string {
		servers := map[string]string{}
		for consumer := range r.js.Consumers(leasesStream) {
			servers[consumer.Name] = consumer.Cluster.Leader
		}
		return servers
	}
	holders := func(engine *roleservice.Engine) []string {
		answer := engine.Holders(testwait.Context(t), rolelease.Caller{Kind: rolelease.CallerDispatch, SeesAll: true}, native.RoleHoldersRequest{})
		held := []string{string(answer.Result)}
		for _, h := range answer.Holders {
			held = append(held, h.Session)
		}
		for _, role := range answer.Unreadable {
			held = append(held, "unreadable: "+role.Project+"."+role.Role)
		}
		slices.Sort(held)
		return held
	}
	whole := []string{string(native.RoleHoldersResultPage), "ses_1", "ses_2", "ses_3"}
	named := []string{string(native.RoleHoldersResultPage), "ses_3", "unreadable: ACME.architect", "unreadable: ACME.reviewer", "unreadable: _.filler"}
	var engines []*roleservice.Engine
	for _, scene := range []struct {
		name             string
		leader           int
		brokenBringsCopy bool
		want             []string
	}{
		{"it leads and brings the copy", broken, true, named},
		{"it brings the copy and a healthy server leads", healthy, true, whole},
		{"it leads and a healthy server brings the copy", broken, false, named},
	} {
		t.Run(scene.name, func(t *testing.T) {
			r.cluster.MoveStreamLeader(t, leasesStream, scene.leader)
			engine := testwait.Until(t, "a copy whose watch the right server serves", func() (*roleservice.Engine, bool) {
				others := served()
				engine := opens()
				for consumer, server := range served() {
					if _, other := others[consumer]; !other && server != "" {
						return engine, (server == r.cluster.Name(broken)) == scene.brokenBringsCopy
					}
				}
				return engine, false
			})
			engines = append(engines, engine)
			stored := r.last(t, leasesStream)
			if held := holders(engine); !slices.Equal(held, scene.want) {
				t.Errorf("the holders are %q, want %q", held, scene.want)
			}
			if err := engine.Pass(testwait.Context(t)); (err == nil) != slices.Equal(scene.want, whole) {
				t.Errorf("a pass that hears %q ends with %v", scene.want, err)
			}
			if after := r.last(t, leasesStream); after != stored {
				t.Errorf("a pass wrote a lease: they went from %d to %d", stored, after)
			}
		})
	}
	if t.Failed() {
		return
	}
	r.cluster.MoveStreamLeader(t, leasesStream, healthy)
	for _, engine := range engines {
		testwait.Until(t, "the holders to be known", func() ([]string, bool) {
			held := holders(engine)
			return held, slices.Equal(held, whole)
		})
		if err := engine.Pass(testwait.Context(t)); err != nil {
			t.Errorf("a pass once a healthy server leads: %v", err)
		}
	}
}

// The watch keeps the row of a lease whose newer one the leader cannot read, so that row can name a former holder.
func TestTheCopyOfTheLeasesPassesNoOlderLeaseForOneThatTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	older, damaged := storetest.Record("older"), string(storetest.Record("damaged"))
	conn := kvwatchtest.StartDamagedBucket(t, bus.RoleLeasesBucket, damaged,
		[2]string{"ACME.architect", string(storetest.Record("held"))}, [2]string{"ACME.reviewer", damaged})
	leases, err := rolestore.OpenBucket(testwait.Context(t), conn, bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	all, end, err := rolestore.FollowAfter(testwait.Context(t), leases, "ACME.reviewer", older, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(end)
	copied := testwait.Until(t, "the copy to be whole beside the writes of one role", func() (map[string][]byte, bool) {
		rolestoretest.Put(t, conn, bus.RoleLeasesBucket, "ACME.writer", storetest.Record("held"))
		copied, err := all(testwait.Context(t))
		return copied, err == nil
	})
	if value, named := copied["ACME.reviewer"]; !named || value != nil || len(copied) != 3 {
		t.Errorf("the copy has %q, want three roles, with no value under ACME.reviewer", copied)
	}
}

// A server passes over a record that it cannot load and brings the later ones, so the watch has all it can bring and
// the copy still has the lease before that record.
func TestTheCopyOfTheLeasesNamesNoFormerHolderAfterARecordThatTheWatchPassedOver(t *testing.T) {
	t.Parallel()
	former, holder, other := storetest.Record("former"), storetest.Record("holder"), storetest.Record("other")
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.RoleLeasesBucket, Storage: nats.FileStorage, History: rolestore.KeptValues}); err != nil {
		t.Fatal(err)
	}
	rolestoretest.Put(t, conn, bus.RoleLeasesBucket, "ACME.reviewer", former)
	leases, err := rolestore.OpenBucket(testwait.Context(t), conn, bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	var passed atomic.Bool
	all, end, err := rolestore.FollowPassing(testwait.Context(t), leases, func(value []byte) bool {
		return bytes.Equal(value, holder) && passed.CompareAndSwap(false, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(end)
	whole := func(want map[string][]byte) {
		t.Helper()
		copied := testwait.Until(t, "the copy to be whole", func() (map[string][]byte, bool) {
			copied, err := all(testwait.Context(t))
			return copied, err == nil
		})
		if !maps.EqualFunc(copied, want, bytes.Equal) {
			t.Errorf("the copy is whole with %q, want %q", copied, want)
		}
	}
	whole(map[string][]byte{"ACME.reviewer": former})
	rolestoretest.Put(t, conn, bus.RoleLeasesBucket, "ACME.reviewer", holder)
	rolestoretest.Put(t, conn, bus.RoleLeasesBucket, "ACME.architect", other)
	for range 3 {
		whole(map[string][]byte{"ACME.reviewer": holder, "ACME.architect": other})
	}
	if !passed.Load() {
		t.Error("the watch passed over no record")
	}
}
