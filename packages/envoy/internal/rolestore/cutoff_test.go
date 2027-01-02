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
	"github.com/sjawhar/envoy/topology"
)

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
