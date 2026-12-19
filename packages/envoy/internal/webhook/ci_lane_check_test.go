package webhook

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// settlingLane answers the publish with published and settles its answer with settled and
// republished, keeping the answer it was asked to settle in asked.
type settlingLane struct {
	published, settled bus.StoredAck
	republished        bool
	asked              *bus.StoredAck
}

func (l settlingLane) PublishCI(context.Context, contracts.Envelope) (bus.StoredAck, error) {
	return l.published, nil
}

func (l settlingLane) SettleCIDuplicate(_ context.Context, _ contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, bool, error) {
	*l.asked = ack
	return l.settled, l.republished, nil
}

// The route hands the publish's answer to bus.Client.SettleCIDuplicate and counts the delivery
// once, by what the settle returned: republished where it published again; duplicate where the
// answer that stands is a duplicate that answers no resend, the route's own earlier copy; and
// stored otherwise, a Resent duplicate of its own first send among them. Each is answered 200.
func TestACILaneDeliveryIsCountedByItsSettledAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		published, settled bus.StoredAck
		republished        bool
		result             string
	}{
		{"stored anew", bus.StoredAck{Sequence: 8}, bus.StoredAck{Sequence: 8}, false, ciLaneStored},
		{"the route's own earlier copy", bus.StoredAck{Sequence: 7, Duplicate: true}, bus.StoredAck{Sequence: 7, Duplicate: true}, false, ciLaneDuplicate},
		{"a Resent duplicate of its own first send", bus.StoredAck{Sequence: 7, Duplicate: true, Resent: true}, bus.StoredAck{Sequence: 7, Duplicate: true, Resent: true}, false, ciLaneStored},
		{"republished past a planted copy", bus.StoredAck{Sequence: 7, Duplicate: true}, bus.StoredAck{Sequence: 9}, true, ciLaneRepublished},
		{"republished, then a duplicate of its own republish", bus.StoredAck{Sequence: 7, Duplicate: true}, bus.StoredAck{Sequence: 9, Duplicate: true}, true, ciLaneRepublished},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var asked bus.StoredAck
			registry := metrics.New()
			handler := GitHubHandler("s", "@legion", "", &mockPublisher{}, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil),
				WithCILane(settlingLane{published: row.published, settled: row.settled, republished: row.republished, asked: &asked},
					registry.NewCounter(ciLaneCounter, "test")))
			if rec := postToLane(t, handler, contracts.GithubWorkflowJob, uuid.NewString(), recordedJob(t, "completed")); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			if asked != row.published {
				t.Errorf("the route asked to settle %+v, want the publish's answer %+v", asked, row.published)
			}
			if got := ciLaneRegistryCount(registry, contracts.GithubWorkflowJob, "completed", row.result); got != 1 {
				t.Errorf("counted %d %s, want 1:\n%s", got, row.result, registry.Text(ciLaneCounter))
			}
		})
	}
}
