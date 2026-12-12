package delivery

import (
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestNoDeliveryDurableTakesTheSnapshotSubjects: neither of Dispatch's two delivery intakes takes
// a message of a Legion state snapshot: not the request, which the Legion intake publishes on
// Dispatch's lane (contracts.LegionStateRequestedSubject), nor a part of the answer, which a daemon
// publishes on its state lane (contracts.LegionStateSubject). By nats-server's subject rule, no
// filter of either durable (deliveryConsumerConfig, jobConsumerConfig) overlaps either subject, for
// any project or token. The Legion intake's durable, which takes the parts and no request, is held
// in internal/dispatch/legion (TestTheLegionDurableTakesTheStateLaneAndNotTheSnapshotRequest).
func TestNoDeliveryDurableTakesTheSnapshotSubjects(t *testing.T) {
	t.Parallel()
	subjects := []string{
		contracts.LegionStateRequestedSubject("*"),
		contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix,
	}
	for _, config := range []natsgo.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), jobConsumerConfig(tuningFor(t))} {
		filters := slices.DeleteFunc(append([]string{config.FilterSubject}, config.FilterSubjects...), func(filter string) bool { return filter == "" })
		if len(filters) == 0 {
			t.Errorf("durable %s's config names no filter, so it takes every subject of the stream", config.Durable)
		}
		for _, filter := range filters {
			for _, subject := range subjects {
				if server.SubjectsCollide(filter, subject) {
					t.Errorf("durable %s's filter %q overlaps the snapshot subject %s", config.Durable, filter, subject)
				}
			}
		}
	}
}
