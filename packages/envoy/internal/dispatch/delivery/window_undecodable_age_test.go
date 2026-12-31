package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func renameTable(t *testing.T, ctx context.Context, pool *store.Pool, from, to string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `alter table `+from+` rename to `+to); err != nil {
		t.Fatalf("rename %s to %s: %v", from, to, err)
	}
}

// An envelope of the merge window that does not decode is handed back while its gap cannot be
// recorded, past its delivery limit too, and given up once the gap is recorded.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMalformedWindowEnvelopeKeepsItsAckFloorUntilItsGapIsRecorded(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	tuningFor(t).headWriteRedeliverAfter = 100 * time.Millisecond
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	intake := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos = []string{"acme/widgets"}
	startIntake(t, intake)
	awaitBoundDurable(t, client)
	renameTable(t, ctx, pool, "merge_window_event_gaps", "merge_window_event_gaps_away")

	subject := contracts.GithubResourceSubject("acme", "widgets", "pr", "7")
	published, err := client.JS().Publish(subject, []byte("{not an envelope"))
	if err != nil {
		t.Fatalf("publish an envelope that does not decode on %s: %v", subject, err)
	}
	var pastTheLimit string
	waitFor(t, func() bool {
		for _, line := range lines.Entries(t) {
			if line["event"] == "envoy.durable_ack" && line["durable"] == bus.DispatchDeliveryDurable &&
				line["stream_seq"] == float64(published.Sequence) && line["delivery_count"] == float64(3) {
				pastTheLimit, _ = line["outcome"].(string)
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("no outcome for the third delivery of stream sequence %d", published.Sequence)
	})
	if pastTheLimit != string(eventline.AckNak) {
		t.Fatalf("third delivery past the delivery limit with its gap still refused: outcome %q, want %q", pastTheLimit, eventline.AckNak)
	}
	if info := deliveryConsumerInfo(t, client); info.AckFloor.Stream >= published.Sequence {
		t.Fatalf("the envelope was acknowledged past its delivery limit while its gap was still refused: %+v", info)
	}

	renameTable(t, ctx, pool, "merge_window_event_gaps_away", "merge_window_event_gaps")
	awaitAcknowledged(t, client)
	var reason string
	if err := pool.QueryRow(ctx, `select reason from merge_window_event_gaps where repo = 'acme/widgets'`).Scan(&reason); err != nil || !strings.Contains(reason, subject) {
		t.Fatalf("gap recorded for acme/widgets after recovery: %q, %v; want one naming %s", reason, err, subject)
	}
	if gaps := windowGapsRecorded(t, ctx, pool); gaps != 1 {
		t.Fatalf("%d gaps after recovery, want one", gaps)
	}
	var outcome string
	waitFor(t, func() bool {
		for _, line := range lines.Entries(t) {
			if line["event"] == "envoy.durable_ack" && line["durable"] == bus.DispatchDeliveryDurable &&
				line["stream_seq"] == float64(published.Sequence) && line["outcome"] != string(eventline.AckNak) {
				outcome, _ = line["outcome"].(string)
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("no final durable acknowledgement for stream sequence %d", published.Sequence)
	})
	if outcome != string(eventline.AckGiveUp) {
		t.Errorf("the final durable acknowledgement outcome is %q, want %q", outcome, eventline.AckGiveUp)
	}
}
