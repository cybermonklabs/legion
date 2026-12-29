package rolestore_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Whatever happens to one of the two stores of the groups' records, a process that runs and one that starts then
// go by the other, and a heal brings the two in line once the store is there.
func TestOneStoreOfTheGroupsIsEnough(t *testing.T) {
	r := start(t)
	client := r.client(t, r.cluster.URL())
	log, registry := new(logtest.Buffer), metrics.New()
	signals := roleservice.NewSignals(registry)
	running := r.openWith(t, client, signals, slog.New(slog.NewTextHandler(log, nil)))
	want := roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideListener}}
	reads := func(t *testing.T, who string, stores roleservice.Stores) {
		t.Helper()
		if got, err := stores.Groups.Read(testwait.Context(t)); err != nil || got.Small != want.Small || got.Rest != want.Rest || got.StoreTime.IsZero() {
			t.Errorf("%s reads %+v (%v), want %+v", who, got, err, want)
		}
	}
	alarms := func() string {
		const series = "envoy_role_service_unreadable_records_total"
		return strings.TrimPrefix(string(registry.Text(series)), series)
	}
	latest := func(t *testing.T, stream, key string) []byte {
		t.Helper()
		message, err := r.js.GetLastMsg(stream, "$KV."+strings.TrimPrefix(stream, "KV_")+"."+key)
		if err != nil {
			t.Fatalf("%s has nothing under %s: %v", stream, key, err)
		}
		return message.Data
	}
	for name, stream := range map[string]string{"the first": groupsStream, "the second": copiesStream} {
		for what, c := range map[string]struct {
			harm    func(t *testing.T)
			missing bool
		}{
			"its records are deleted": {harm: func(t *testing.T) { r.empty(t, stream) }},
			"every value is spoiled": {harm: func(t *testing.T) {
				for range 3 {
					r.spoil(t, stream, bus.RoleGroupSmall, "an error")
					r.spoil(t, stream, bus.RoleGroupRest, "an error")
				}
			}},
			"its leader names older ones": {harm: func(t *testing.T) {
				newest := r.last(t, stream)
				for _, sequence := range []uint64{newest, newest - 1} {
					if err := r.js.DeleteMsg(stream, sequence); err != nil {
						t.Fatal(err)
					}
				}
			}},
			"it is lost": {missing: true, harm: func(t *testing.T) { rolestoretest.Delete(t, r.conn, stream) }},
		} {
			t.Run(name+": "+what, func(t *testing.T) {
				r.serve(t, roleservice.Groups{Small: want.Rest, Rest: want.Small})
				r.serve(t, want)
				reads(t, "a process that runs", running)
				c.harm(t)
				before := alarms()
				reads(t, "a process that runs", running)
				reads(t, "a process that starts", r.open(t, client))
				if c.missing {
					if err := running.Groups.Heal(testwait.Context(t)); err == nil {
						t.Error("the records are in line without the store")
					}
					if _, err := r.js.StreamInfo(stream); err == nil {
						t.Error("a read or a heal has made the store")
					}
					rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
				}
				if err := running.Groups.Heal(testwait.Context(t)); err != nil {
					t.Fatalf("the heal = %v", err)
				}
				if after := alarms(); after == before {
					t.Errorf("the alarm stays at %s over a store without the latest records", after)
				}
				for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
					if first, second := latest(t, groupsStream, key), latest(t, copiesStream, key); !bytes.Equal(first, second) {
						t.Errorf("after the heal the stores hold %s and %s", first, second)
					}
				}
				reads(t, "after the heal, a process that runs", running)
			})
		}
	}
	if !strings.Contains(log.String(), "a store did not have the latest record of a group") {
		t.Error("the log says nothing of a record that was lost")
	}
}

func TestAStoreOfTheGroupsThatIsSilentCostsASecond(t *testing.T) {
	r := start(t)
	want := roleservice.Group{Side: roleservice.SideService}
	r.serve(t, roleservice.Groups{Small: want, Rest: want})
	for name, stream := range map[string]string{"the first": groupsStream, "the second": copiesStream} {
		t.Run(name, func(t *testing.T) {
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.MSG.GET."+stream)
			stores := r.open(t, r.client(t, relay.URL()))
			relay.Arm(1000)
			began := time.Now()
			got, err := stores.Groups.Read(testwait.Context(t))
			if took := time.Since(began); err != nil || got.Small != want || got.Rest != want || took < time.Second || took > 4*time.Second {
				t.Errorf("the groups are read as %+v (%v) after %s", got, err, took)
			}
			if err := stores.Groups.Heal(testwait.Context(t)); err == nil {
				t.Error("the records are in line, and one store has said nothing")
			}
		})
	}
}
