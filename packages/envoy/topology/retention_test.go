package topology_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/topology"
)

const intakeCIPendingStream = "ENVOY_INTAKE_CI_PENDING"

var interestRetentionExceptions = []string{cievidence.RevisionsStream, topology.IntakeDeliveriesStream, intakeCIPendingStream}

func interestRetentionFaults(stores []topology.Store) []string {
	var found []string
	for _, store := range stores {
		want := nats.LimitsPolicy
		if slices.Contains(interestRetentionExceptions, store.Name()) {
			want = nats.InterestPolicy
		}
		if got := store.Config().Retention; got != want {
			found = append(found, fmt.Sprintf("%s has %s retention, want %s", store.Name(), got, want))
		}
	}
	return found
}

// R3's three exceptions alone keep interest retention: the CI revisions stream, intake's delivery
// stream and intake's CI pending stream, each of whose messages leaves when its one durable
// acknowledges it. Every other store keeps limits retention, so a stored message leaves only by
// its age or its key's TTL and a full store refuses a new one. Rows for the two exceptions the
// table does not declare pass beside the table. The breaks it catches are another stream given
// interest or work-queue retention, ENVOY_NOTIFICATIONS among them, and an exception given limits.
func TestOnlyTheDeclaredInterestStreamsHaveInterestRetention(t *testing.T) {
	t.Parallel()
	if found := interestRetentionFaults(topology.Declared()); len(found) > 0 {
		t.Fatalf("the rows break the retention rule: %v", found)
	}
	withExceptions := topology.Declared()
	for _, name := range []string{cievidence.RevisionsStream, intakeCIPendingStream} {
		withExceptions = append(withExceptions, topology.Store{Stream: &nats.StreamConfig{Name: name, Retention: nats.InterestPolicy}})
	}
	if found := interestRetentionFaults(withExceptions); len(found) > 0 {
		t.Fatalf("the rule refuses an exception's interest retention: %v", found)
	}
	for _, control := range []struct {
		name      string
		retention nats.RetentionPolicy
	}{
		{topology.Stream, nats.InterestPolicy},
		{topology.ControlStream, nats.WorkQueuePolicy},
		{topology.IntakeDeliveriesStream, nats.LimitsPolicy},
	} {
		faulted := topology.Declared()
		i := rowIndex(t, faulted, control.name)
		stream := *faulted[i].Stream
		stream.Retention = control.retention
		faulted[i].Stream = &stream
		if found := interestRetentionFaults(faulted); len(found) != 1 || !strings.Contains(found[0], control.name) {
			t.Errorf("fault control: %s with %s retention names %v, want that row alone", control.name, control.retention, found)
		}
	}
}
