package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const (
	windowGapHandedBack     = "dispatch delivery: record the merge window's gap for an envelope that did not decode; handing it back"
	windowUndecodableLapsed = "dispatch delivery: an envelope of the merge window that did not decode reached the park age, and its gap could not be recorded; acknowledging it: the window event it carried is lost, and the slow reconcile owes the repository a whole read once its last complete read is an hour old"
)

// An envelope of a merge window repository that does not decode, while merge_window_event_gaps
// refuses the gap it owes, is handed back while it is younger than the park age, and acknowledged
// with an ERROR line once its age, the time since the stream stored it, reaches the park age, so
// the ack floor moves past it. The gap table is renamed away after the durable is bound, since the
// bind of a durable created at the stream's tip records a gap of its own. The age reaches the park
// age when the test moves the intake's clock (shiftIntakeClock), once the envelope has been handed
// back twice.
//
// Fails at 12dce21d, where such an envelope is handed back with no bound: the ack floor never
// moves past it (awaitAcknowledged gives up).
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheAckFloorAgeOfAMalformedWindowEnvelopeWhoseGapWriteFailsEndsAtTheParkAge(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	logs := captureIntakeLogs(t)
	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	shift, _ := shiftIntakeClock(t)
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
	if info := deliveryConsumerInfo(t, client); info.AckFloor.Stream >= published.Sequence {
		t.Fatalf("the envelope was acknowledged below the park age %s: %+v", parkAge, info)
	}
	shifted := len(logs())
	shift(parkAge)
	awaitAcknowledged(t, client)

	for _, record := range subjectOf(logs(), windowGapHandedBack) {
		if age := loggedAge(t, record); age >= parkAge {
			t.Errorf("the envelope was handed back at an age of %s, past the park age %s: %v", age, parkAge, record)
		}
	}
	lapsed := subjectOf(logs()[shifted:], windowUndecodableLapsed)
	if len(lapsed) != 1 || lapsed[0]["level"] != "ERROR" || lapsed[0]["repo"] != "acme/widgets" || lapsed[0]["error"] == nil || lapsed[0]["gap_error"] == nil {
		t.Fatalf("logged %v for the acknowledgement once the age passed the park age, want one ERROR line naming the repository, the decode error and the gap write's error", lapsed)
	}
	if age := loggedAge(t, lapsed[0]); age < parkAge {
		t.Fatalf("the envelope was acknowledged at an age of %s, want at least the park age %s", age, parkAge)
	}
	if info := deliveryConsumerInfo(t, client); info.AckFloor.Stream < published.Sequence {
		t.Fatalf("the ack floor stands at %d, want it at or past the envelope's %d: %+v", info.AckFloor.Stream, published.Sequence, info)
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
