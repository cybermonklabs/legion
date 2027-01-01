package rolestore_test

import (
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnOlderGroupRecordIsNotFollowed(t *testing.T) {
	r := start(t)
	seen := &rolestore.Seen{}
	opens := func(url string, seen *rolestore.Seen) roleservice.Stores {
		t.Helper()
		stores, end, err := rolestore.Open(testwait.Context(t), r.client(t, url), seen, nil, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(end)
		return stores
	}
	first := opens(r.cluster.Servers[0].URL(), seen)
	stores := map[string]string{groupsStream: bus.RoleGroupsBucket, copyStream: bus.RoleGroupsCopyBucket}
	records := func(side roles.GroupSide, number uint64) {
		t.Helper()
		for _, bucket := range stores {
			for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
				rolestoretest.PutGroup(t, r.conn, bucket, key, roles.Group{Side: side, Number: number})
			}
		}
	}
	names := func(when string, stores roleservice.Stores, want roleservice.Side) {
		t.Helper()
		if got, err := stores.Groups.Read(testwait.Context(t)); err != nil || got.Small.Side != want || got.Rest.Side != want {
			t.Errorf("%s: the groups are %+v (%v), want side %d", when, got, err, want)
		}
	}
	refuses := func(when string) {
		t.Helper()
		again := opens(r.cluster.Servers[1].URL(), seen)
		for connection, stores := range map[string]roleservice.Stores{"the first": first, "a new": again} {
			got, err := stores.Groups.Read(testwait.Context(t))
			if err != nil || got.Small.Side != roleservice.SideMissing || got.Rest.Side != roleservice.SideMissing || got.StoreTime.IsZero() {
				t.Errorf("%s, over %s connection: the groups are %+v (%v), want no record and the time of the store", when, connection, got, err)
			}
		}
	}

	records(roles.GroupListener, 1)
	records(roles.GroupService, 2)
	names("the newest", first, roleservice.SideService)

	r.spoil(t, groupsStream, bus.RoleGroupRest, "an error")
	names("a spoiled value on top", first, roleservice.SideService)
	records(roles.GroupListener, 3)
	names("a move back", first, roleservice.SideListener)
	records(roles.GroupService, 4)
	names("a move again", first, roleservice.SideService)

	for stream := range stores {
		newest := r.last(t, stream)
		for _, sequence := range []uint64{newest, newest - 1} {
			if err := r.js.DeleteMsg(stream, sequence); err != nil {
				t.Fatal(err)
			}
		}
	}
	refuses("the leader names the older records")
	names("a process that has read nothing", opens(r.cluster.URL(), &rolestore.Seen{}), roleservice.SideListener)
	last := map[string]uint64{}
	for stream := range stores {
		r.spoil(t, stream, bus.RoleGroupSmall, "an error")
		last[stream] = r.last(t, stream)
	}
	refuses("a spoiled value lies on an older record")
	for stream := range stores {
		if now := r.last(t, stream); now != last[stream] {
			t.Errorf("an older record was put back: %s went from %d to %d", stream, last[stream], now)
		}
	}
	r.empty(t, groupsStream, copyStream)
	refuses("the leader names none")

	for stream := range stores {
		r.lose(t, stream)
	}
	records(roles.GroupListener, 3)
	refuses("both stores were made again with a lower number")
	records(roles.GroupListener, 5)
	names("both stores were made again with a higher number", opens(r.cluster.URL(), seen), roleservice.SideListener)
}
