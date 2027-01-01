package rolestore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	zzOther = "ACME.architect"
	zzEvery = "$KV." + bus.RoleLeasesBucket + ".>"
)

func zzSubject(key string) string { return "$KV." + bus.RoleLeasesBucket + "." + key }

type zzCount struct{ whole, refused, absent, unnamed, older int }

func (c zzCount) String() string {
	return fmt.Sprintf("whole %d refused %d ABSENT %d without-a-value %d OLDER %d", c.whole, c.refused, c.absent, c.unnamed, c.older)
}

func (c *zzCount) judge(t *testing.T, stores roleservice.Stores, want map[string]string) {
	t.Helper()
	all, err := stores.Held.All(testwait.Context(t))
	if err != nil {
		c.refused++
		return
	}
	c.whole++
	for key, value := range want {
		got, there := all[key]
		switch {
		case !there:
			c.absent++
			t.Errorf("the copy is whole and leaves %s out: it has %d", key, len(all))
		case got == nil:
			c.unnamed++
		case string(got) != value:
			c.older++
			t.Errorf("the copy is whole and has an older %s", key)
		}
	}
}

func zzRig(t *testing.T) *rig {
	r := start(t)
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
	r.empty(t, leasesStream)
	return r
}

// zzGone leaves the bucket with a last sequence that belongs to no record, so the watcher has to ask for the newest.
func zzGone(t *testing.T, r *rig) {
	t.Helper()
	r.put(t, bus.RoleLeasesBucket, "ACME.gone", storetest.Record("held"))
	if err := r.js.PurgeStream(leasesStream, &nats.StreamPurgeRequest{Subject: zzSubject("ACME.gone")}); err != nil {
		t.Fatal(err)
	}
}

func zzAsked(t *testing.T, u *bustest.UnreadableReads) int {
	t.Helper()
	asked := 0
	for _, read := range u.Reads() {
		if read.Kind == bustest.LastRead && read.Subject == zzEvery && read.Unread {
			asked++
		}
	}
	if asked == 0 {
		t.Error("nobody asked for the newest lease of all")
	}
	return asked
}

func zzSequence(t *testing.T, r *rig, key string) uint64 {
	t.Helper()
	msg, err := r.js.GetLastMsg(leasesStream, zzSubject(key))
	if err != nil {
		t.Fatal(err)
	}
	return msg.Sequence
}

func zzDamage(t *testing.T, r *rig, u *bustest.UnreadableReads, key string) {
	u.Damage(zzSubject(key), zzSequence(t, r, key))
	u.Fail(bustest.LastRead, zzSubject(key), -1)
	u.Fail(bustest.LastRead, zzEvery, -1)
}

var zzStarts = map[string]func(testing.TB, string, string) *bustest.UnreadableReads{
	"the watch delivers":       bustest.StartUnreadableKeys,
	"the watch brings nothing": bustest.StartUnreadableCopies,
}

func TestZZOnlyTheNewestReadFails(t *testing.T) {
	for name, begin := range zzStarts {
		t.Run(name, func(t *testing.T) {
			r := zzRig(t)
			held := string(storetest.Record("held"))
			r.put(t, bus.RoleLeasesBucket, role, []byte(held))
			r.put(t, bus.RoleLeasesBucket, zzOther, []byte(held))
			zzGone(t, r)
			u := begin(t, r.cluster.Servers[0].URL(), bus.RoleLeasesBucket)
			u.Fail(bustest.LastRead, zzEvery, -1)
			var c zzCount
			for range 12 {
				stores := r.open(t, r.client(t, u.URL()))
				for range 3 {
					c.judge(t, stores, map[string]string{role: held, zzOther: held})
				}
			}
			t.Logf("ZZ A %s: %s, asked for the newest %d", name, c, zzAsked(t, u))
		})
	}
}

func TestZZTheNewestLeaseCannotBeRead(t *testing.T) {
	for name, begin := range zzStarts {
		t.Run(name, func(t *testing.T) {
			r := zzRig(t)
			held := string(storetest.Record("held"))
			r.put(t, bus.RoleLeasesBucket, role, []byte(held))
			r.put(t, bus.RoleLeasesBucket, zzOther, []byte(held))
			zzGone(t, r)
			u := begin(t, r.cluster.Servers[0].URL(), bus.RoleLeasesBucket)
			zzDamage(t, r, u, zzOther)
			var c zzCount
			for range 12 {
				stores := r.open(t, r.client(t, u.URL()))
				for range 3 {
					c.judge(t, stores, map[string]string{role: held, zzOther: held})
				}
			}
			t.Logf("ZZ B %s: %s, asked for the newest %d", name, c, zzAsked(t, u))
		})
	}
}

func TestZZALeaseWrittenJustBefore(t *testing.T) {
	for name, begin := range zzStarts {
		t.Run(name, func(t *testing.T) {
			r := zzRig(t)
			held := string(storetest.Record("held"))
			r.put(t, bus.RoleLeasesBucket, role, []byte(held))
			r.put(t, bus.RoleLeasesBucket, zzOther, []byte(held))
			zzGone(t, r)
			u := begin(t, r.cluster.Servers[0].URL(), bus.RoleLeasesBucket)
			zzDamage(t, r, u, zzOther)
			stores := r.open(t, r.client(t, u.URL()))
			want := map[string]string{role: held, zzOther: held}
			var c zzCount
			for i := range 40 {
				key := fmt.Sprintf("ACME.worker-%d", i%8)
				value := string(storetest.Record(fmt.Sprintf("held-%d", i)))
				r.put(t, bus.RoleLeasesBucket, key, []byte(value))
				want[key] = value
				c.judge(t, stores, want)
			}
			t.Logf("ZZ C %s: %s, asked for the newest %d", name, c, zzAsked(t, u))
		})
	}
}

func TestZZTheNewestIsLostWhileTheCopyStands(t *testing.T) {
	for name, begin := range zzStarts {
		t.Run(name, func(t *testing.T) {
			r := zzRig(t)
			held := string(storetest.Record("held"))
			r.put(t, bus.RoleLeasesBucket, role, []byte(held))
			u := begin(t, r.cluster.Servers[0].URL(), bus.RoleLeasesBucket)
			stores := r.open(t, r.client(t, u.URL()))
			var before, during, after zzCount
			before.judge(t, stores, map[string]string{role: held})
			for i := range 10 {
				key := fmt.Sprintf("ACME.worker-%d", i)
				r.put(t, bus.RoleLeasesBucket, key, []byte(held))
				zzDamage(t, r, u, key)
				zzGone(t, r)
				during.judge(t, stores, map[string]string{role: held, key: held})
				time.Sleep(50 * time.Millisecond)
				during.judge(t, stores, map[string]string{role: held, key: held})
				u.Heal()
			}
			if err := r.js.PurgeStream(leasesStream, &nats.StreamPurgeRequest{Subject: zzSubject("ACME.worker-9")}); err != nil {
				t.Fatal(err)
			}
			for range 5 {
				after.judge(t, stores, map[string]string{role: held, "ACME.worker-3": held})
			}
			t.Logf("ZZ D %s: before %s; during %s; after %s, asked for the newest %d", name, before, during, after, zzAsked(t, u))
		})
	}
}
