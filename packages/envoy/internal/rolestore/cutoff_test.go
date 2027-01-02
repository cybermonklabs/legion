package rolestore_test

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func cutoffIsRead(t *testing.T, r *rig) {
	r.empty(t, leasesStream)
	service := roleservice.Group{Side: roleservice.SideService}
	r.serve(t, roleservice.Groups{Small: service, Rest: service})
	stores := r.open(t, r.client(t, r.cluster.Servers[0].URL()))
	kv, err := r.js.KeyValue(bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	key, last := contracts.CutoffKey(contracts.CutoffRest), uint64(0)
	writes := func(value string) func() error {
		return func() (err error) { last, err = kv.Update(key, []byte(value), last); return err }
	}
	spoils := func() (err error) { last, err = kv.PutString(key, "spoiled"); return err }
	for _, step := range []struct {
		name   string
		does   func() error
		number uint64
		known  bool
	}{
		{"none stands", func() error { return nil }, 0, true},
		{"an empty one", writes(`{"v":1}`), 0, true},
		{"the first value of a mover", writes(`{"v":1,"number":7}`), 7, true},
		{"its second value", writes(`{"v":1,"number":7}`), 7, true},
		{"one spoiled value, written as a mover writes", writes("spoiled"), 7, true},
		{"two", spoils, 7, true},
		{"three", spoils, 0, false},
	} {
		if err := step.does(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		got, err := stores.LeasesCutoff(t.Context(), contracts.CutoffRest)
		if want := (rolelease.Cutoff{Known: step.known, Number: step.number}); got != want || (err == nil) != step.known {
			t.Errorf("%s: the cutoff is %+v (%v), want %+v", step.name, got, err, want)
		}
		if other, err := stores.LeasesCutoff(t.Context(), contracts.CutoffSmall); err != nil || other != (rolelease.Cutoff{Known: true}) {
			t.Errorf("%s: the cutoff of the other group is %+v (%v), want none", step.name, other, err)
		}
		if stored, err := r.js.GetLastMsg(leasesStream, "$KV."+bus.RoleLeasesBucket+"."+key); last > 0 && (err != nil || stored.Sequence != last) {
			t.Errorf("%s: after the read the key is at %+v (%v), want it untouched at %d", step.name, stored, err, last)
		}
	}
}

func cutoffStands(t *testing.T, r *rig) {
	r.empty(t, leasesStream)
	service := roleservice.Group{Side: roleservice.SideService}
	r.serve(t, roleservice.Groups{Small: service, Rest: service})
	registry, log := metrics.New(), &logtest.Buffer{}
	signals, logger := roleservice.NewSignals(registry), slog.New(slog.NewTextHandler(log, nil))
	stores := r.openWith(t, r.conn, signals, logger)
	key := contracts.CutoffKey(contracts.CutoffSmall)
	cutoffs := map[string]string{"$KV." + bus.RoleLeasesBucket + "." + key: leasesStream}
	for n := range topology.RoleMailStreams {
		cutoffs[contracts.RoleMailboxCutoffSubject(uint64(n), contracts.CutoffSmall, 0, 1)] = n.Name()
	}
	before := map[string]uint64{}
	for subject, stream := range cutoffs {
		stored, err := r.js.Publish(subject, []byte(`{"v":1}`))
		if err != nil || stored.Stream != stream {
			t.Fatalf("put a cutoff under %s: %+v, %v", subject, stored, err)
		}
		before[subject] = stored.Sequence
	}
	testwait.Eventually(t, "the copy of the leases to hold the cutoff", func() bool {
		all, err := stores.Held.All(t.Context())
		return err == nil && all[key] != nil
	})

	if err := roleservice.New(stores, roleservice.Options{Now: time.Now, Logger: logger, Signals: signals}).Pass(t.Context()); err != nil {
		t.Errorf("the pass was not whole: %v", err)
	}
	for subject, stream := range cutoffs {
		if left, err := r.js.GetLastMsg(stream, subject); err != nil || left.Sequence != before[subject] {
			t.Errorf("after a pass the cutoff under %s is %+v (%v), want it as it was put, at %d", subject, left, err, before[subject])
		}
	}
	for _, count := range []string{"envoy_role_service_foreign_messages_total", "envoy_role_service_unreadable_records_total", "envoy_role_service_unreadable_copies"} {
		if text := string(registry.Text(count)); !strings.Contains(text, count+" 0\n") {
			t.Errorf("the signal says %q, want that nothing was counted", text)
		}
	}
	if text := log.String(); strings.Contains(text, "cutoff") || strings.Contains(text, "level=ERROR") {
		t.Errorf("the pass wrote about a cutoff:\n%s", text)
	}
}
