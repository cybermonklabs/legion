package wirecapture

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

// The programs, by the names packages/envoy/docker/Dockerfile builds them under. A capture runs
// the catch-up service only where the baseline's directory holds it.
const (
	listenerProgram = "envoy-listener"
	dispatchProgram = "envoy-dispatch"
	natstailProgram = "natstail"
	catchupProgram  = "envoy-catchup"
)

const (
	// The listener reads its role-claims bucket again a minute after each read
	// (store.roleClaimRepairInterval), from just after its start. Stopping 150 s after the aligned
	// start falls between the second and third re-read whatever Dispatch's boot took.
	fixtureStopAfter       = 150 * time.Second
	roleClaimRereadsWanted = 2
	// Dispatch's first webhook-redelivery sweep runs during its boot; in UTC minute :59 or :00 the
	// sweep's 72-hour window splits into fewer filters (redeliver.pendingFilters).
	redeliveryBootWindow = 90 * time.Second
)

// meetsHourBoundary reports whether a stack started at start could run Dispatch's first
// redelivery sweep in UTC minute :59 or :00.
func meetsHourBoundary(start time.Time) bool {
	for at := start.UTC().Truncate(time.Minute); !at.After(start.Add(redeliveryBootWindow)); at = at.Add(time.Minute) {
		if minute := at.Minute(); minute == 59 || minute == 0 {
			return true
		}
	}
	return false
}

// roleClaimRereads counts the listener's scheduled re-reads of the role-claims bucket: each
// creates a last_per_subject consumer on KV_envoy_roles after the stack's startup.
func roleClaimRereads(capture wirerecord.Capture) int {
	rereads := 0
	for _, operation := range capture.Programs[listenerProgram] {
		if operation.Step != "startup" && operation.Direction == "client" && operation.Verb == "PUB" &&
			strings.HasPrefix(operation.Subject, "$JS.API.CONSUMER.CREATE.KV_envoy_roles.") &&
			strings.Contains(operation.Payload, `"deliver_policy":"last_per_subject"`) {
			rereads++
		}
	}
	return rereads
}

// redeliveryFilterCounts are the numbers of filter subjects of each webhook-redelivery consumer
// envoy-dispatch created.
func redeliveryFilterCounts(capture wirerecord.Capture) []int {
	var counts []int
	for _, operation := range capture.Programs[dispatchProgram] {
		if operation.Direction != "client" || !strings.HasPrefix(operation.Subject, "$JS.API.CONSUMER.CREATE.KV_envoy_webhook_redelivery.") {
			continue
		}
		var request struct {
			Config struct {
				FilterSubjects []string `json:"filter_subjects"`
			} `json:"config"`
		}
		_ = json.Unmarshal([]byte(operation.Payload), &request)
		counts = append(counts, len(request.Config.FilterSubjects))
	}
	return counts
}

// checkRedeliveryFilters refuses two captures whose redelivery consumers hold different numbers of
// filters: the runs' first sweeps then fell on different sides of an hour boundary.
func checkRedeliveryFilters(base, head wirerecord.Capture) error {
	baseCounts, headCounts := redeliveryFilterCounts(base), redeliveryFilterCounts(head)
	if len(baseCounts) == 0 || !slices.Equal(baseCounts, headCounts) {
		return fmt.Errorf("INVALID FIXTURE: the webhook-redelivery consumers hold %v filters in the base run and %v in the head run", baseCounts, headCounts)
	}
	return nil
}

func TestPlannedStartsAvoidTheHourBoundary(t *testing.T) {
	t.Parallel()
	for _, start := range []string{"11:58:31", "11:59:37", "12:00:10"} {
		at, _ := time.Parse(time.TimeOnly, start)
		if !meetsHourBoundary(at) {
			t.Errorf("a start at %s, whose first %s meets minute :59 or :00, was allowed", start, redeliveryBootWindow)
		}
	}
	for _, start := range []string{"11:57:29", "12:01:00", "12:14:37"} {
		at, _ := time.Parse(time.TimeOnly, start)
		if meetsHourBoundary(at) {
			t.Errorf("a start at %s was refused", start)
		}
	}
	// A phase of 52 s puts the sweep at 12:00:52 and the start at 11:59:37, which moves one
	// interval later.
	now := time.Date(2026, 12, 13, 11, 58, 0, 0, time.UTC)
	planned := planSweepAlignment(now, 52*time.Second)
	if want := time.Date(2026, 12, 13, 12, 4, 37, 0, time.UTC); !planned.StartAt.Equal(want) || planned.SweepAt.Sub(planned.StartAt) != keptSweepLead {
		t.Fatalf("the planner started at %s with its sweep at %s, want %s", planned.StartAt, planned.SweepAt, want)
	}
}

func TestTheFixtureRecordsExactlyTwoRoleClaimRereads(t *testing.T) {
	t.Parallel()
	create := func(step string) wirerecord.Operation {
		return wirerecord.Operation{Step: step, Direction: "client", Verb: "PUB", Subject: "$JS.API.CONSUMER.CREATE.KV_envoy_roles.abc.$KV.envoy_roles.>",
			Payload: `{"stream_name":"KV_envoy_roles","config":{"deliver_policy":"last_per_subject","filter_subject":"$KV.envoy_roles.\u003e"}}`}
	}
	capture := func(steps ...string) wirerecord.Capture {
		operations := []wirerecord.Operation{create("startup"), create("startup")}
		for _, step := range steps {
			operations = append(operations, create(step))
		}
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{listenerProgram: operations}}
	}
	if got := roleClaimRereads(capture("step 09 role_lane_forward", "step 19 send_undeployed")); got != roleClaimRereadsWanted {
		t.Fatalf("two re-reads counted %d", got)
	}
	for _, steps := range [][]string{{"step 19 send_undeployed"}, {"step 05 github_webhook", "step 12 takeover_claim", "step 19 send_undeployed"}} {
		if got := roleClaimRereads(capture(steps...)); got == roleClaimRereadsWanted {
			t.Errorf("%d re-reads counted as the wanted %d", len(steps), roleClaimRereadsWanted)
		}
	}
}

func TestRedeliveryFilterCountsMustMatch(t *testing.T) {
	t.Parallel()
	capture := func(filters int) wirerecord.Capture {
		subjects := make([]string, filters)
		for i := range subjects {
			subjects[i] = fmt.Sprintf("$KV.envoy_webhook_redelivery.pending.%d.>", i)
		}
		payload, _ := json.Marshal(map[string]any{"config": map[string]any{"filter_subjects": subjects}})
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{dispatchProgram: {{
			Direction: "client", Verb: "PUB", Subject: "$JS.API.CONSUMER.CREATE.KV_envoy_webhook_redelivery.x", Payload: string(payload)}}}}
	}
	if err := checkRedeliveryFilters(capture(86), capture(86)); err != nil {
		t.Fatalf("equal filter counts were refused: %v", err)
	}
	if err := checkRedeliveryFilters(capture(27), capture(86)); err == nil {
		t.Fatal("27 against 86 filters was not refused")
	}
}
