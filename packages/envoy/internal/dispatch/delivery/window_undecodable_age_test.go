package delivery

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const windowGapHandedBack = "dispatch delivery: record the merge window's gap for an envelope that did not decode; handing it back"

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMalformedWindowEnvelopeKeepsItsAckFloorUntilItsGapIsRecorded(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	logs := captureIntakeLogs(t)
	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	capHeadWriteDeliveriesAt(t, 2)
	shift, _ := shiftIntakeClock(t)
	tuningFor(t).headWriteRedeliverAfter = 100 * time.Millisecond
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	intake := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos = []string{"acme/widgets"}
	startIntake(t, intake)
	awaitBoundDurable(t, client)
	countHandBacks(t, ctx, pool, intake, func(attempt int32) {
		if attempt == 2 {
			shift(parkAge)
		}
	})
	renameTable(t, ctx, pool, "merge_window_event_gaps", "merge_window_event_gaps_away")

	subject := contracts.GithubResourceSubject("acme", "widgets", "pr", "7")
	published, err := client.JS().Publish(subject, []byte("{not an envelope"))
	if err != nil {
		t.Fatalf("publish an envelope that does not decode on %s: %v", subject, err)
	}
	subjectOf := func(records []map[string]any, message string) []map[string]any {
		var found []map[string]any
		for _, record := range records {
			if record["msg"] == message && record["subject"] == subject {
				found = append(found, record)
			}
		}
		return found
	}
	waitFor(t, func() bool { return len(subjectOf(logs(), windowGapHandedBack)) >= 2 }, func() string {
		return fmt.Sprintf("the envelope was not handed back twice below the park age: %v", logs())
	})
	for _, record := range subjectOf(logs(), windowGapHandedBack)[:2] {
		if age := loggedAge(t, record); age >= parkAge {
			t.Fatalf("the envelope reached age %s before the clock was shifted past %s: %v", age, parkAge, record)
		}
	}
	var postShiftOutcome string
	waitFor(t, func() bool {
		for _, line := range lines.Entries(t) {
			if line["event"] == "envoy.durable_ack" && line["durable"] == bus.DispatchDeliveryDurable &&
				line["stream_seq"] == float64(published.Sequence) && line["delivery_count"] == float64(3) {
				postShiftOutcome, _ = line["outcome"].(string)
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("no outcome for the third delivery of stream sequence %d", published.Sequence)
	})
	if postShiftOutcome != string(eventline.AckNak) {
		t.Fatalf("third delivery past the park age and delivery limit with its gap still refused: outcome %q, want %q", postShiftOutcome, eventline.AckNak)
	}
	if info := deliveryConsumerInfo(t, client); info.AckFloor.Stream >= published.Sequence {
		t.Fatalf("the envelope was acknowledged past the park age %s while its gap was still refused: %+v", parkAge, info)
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
