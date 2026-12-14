package wirecapture

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

// listenerRoundTrip is the round trip every stack's listener proxy adds (testnats.ProxyLatency, half
// each way). The listener stamps each record one request writes with its own read of the
// millisecond clock, made after the PubAck or the read answer that follows the record before it,
// so a round trip of more than a millisecond keeps two such records out of one millisecond however
// fast the runner is. Without it two records shared a millisecond on one side only, and the
// comparison, which keeps a time two operations share as a relationship, refused the run.
const listenerRoundTrip = 2 * time.Millisecond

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

// Dispatch sweeps webhook redeliveries under a lease once per period of
// duty.LeasePeriod(redeliveryInterval), counted from the Unix epoch, and records in its database the
// period its pass served (duty.Exclusive). A restart on that database skips its boot sweep inside
// that period and sweeps in any later one, so the base restart, on the copy, and the head restart,
// on the original, make the same pass only where both boot Dispatch in the period the base run
// swept in.
const (
	// redeliveryInterval is the DISPATCH_TEST_REDELIVERY_INTERVAL both builds get.
	redeliveryInterval = time.Hour
	// restartsAfterBase are the stacks that start again on the base run's stopped state: the base
	// restart on its copy and then the head restart on it, each at the slot after the one before.
	restartsAfterBase = 2
)

// redeliveryLeaseOf is the start of the redelivery lease period at falls in.
func redeliveryLeaseOf(at time.Time) time.Time {
	period, ns := int64(duty.LeasePeriod(redeliveryInterval)), at.UnixNano()
	return time.Unix(0, ns-ns%period).UTC()
}

// restartsKeepRedeliveryLease reports whether a stack started at start and the restarts that
// follow it, each planned at the first slot after the one before, all boot Dispatch in start's
// redelivery lease period.
func restartsKeepRedeliveryLease(start time.Time, phase time.Duration, restarts int) bool {
	if restarts == 0 {
		return true
	}
	last := start
	for range restarts {
		last = planSweepAlignment(last, phase, 0).StartAt
	}
	return redeliveryLeaseOf(start).Equal(redeliveryLeaseOf(last.Add(redeliveryBootWindow)))
}

// bootsInRedeliveryLease refuses a restart planned at start unless its Dispatch boots in lease, the
// redelivery lease period its database records the base run's pass in.
func bootsInRedeliveryLease(start, lease time.Time) error {
	if !redeliveryLeaseOf(start).Equal(lease) || !redeliveryLeaseOf(start.Add(redeliveryBootWindow)).Equal(lease) {
		return fmt.Errorf("INVALID FIXTURE: a restart planned at %s can boot Dispatch outside the webhook-redelivery lease period from %s that its database records a pass in, and would then sweep where the other restart does not",
			start.Format(time.RFC3339), lease.Format(time.RFC3339))
	}
	return nil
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
	planned := planSweepAlignment(now, 52*time.Second, 0)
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

// capturedAt is a time on the day of the captures at ed32e53d, in UTC.
func capturedAt(hour, minute, second int) time.Time {
	return time.Date(2026, 12, 14, hour, minute, second, 0, time.UTC)
}

// The captures at ed32e53d started the base run at 07:41:17, in the lease period from 06:54, and its
// restarts at 07:46:17 and 07:51:17, so only the head restart booted in the period from 07:48 and
// swept. The planner moves such a base run to 07:51:17, where it and both restarts boot in the
// period from 07:48, and leaves a stack no restart follows where it was.
func TestTheBaseRunAndItsRestartsBootDispatchInOneRedeliveryLease(t *testing.T) {
	t.Parallel()
	at := capturedAt
	now, phase := at(7, 40, 0), time.Duration(at(7, 42, 32).UnixNano()%int64(keptSweepInterval))
	if alone := planSweepAlignment(now, phase, 0); !alone.StartAt.Equal(at(7, 41, 17)) || !alone.RedeliveryLease.Equal(at(6, 54, 0)) {
		t.Fatalf("a stack no restart follows was planned at %s in the lease period from %s, want 07:41:17 in the one from 06:54", alone.StartAt, alone.RedeliveryLease)
	}
	planned := planSweepAlignment(now, phase, restartsAfterBase)
	if !planned.StartAt.Equal(at(7, 51, 17)) || planned.SweepAt.Sub(planned.StartAt) != keptSweepLead || !planned.RedeliveryLease.Equal(at(7, 48, 0)) {
		t.Fatalf("the base run was planned at %s, its sweep at %s, in the lease period from %s; want 07:51:17 in the one from 07:48", planned.StartAt, planned.SweepAt, planned.RedeliveryLease)
	}
	start := planned.StartAt
	for restart := range restartsAfterBase {
		start = planSweepAlignment(start, phase, 0).StartAt
		if err := bootsInRedeliveryLease(start, planned.RedeliveryLease); err != nil {
			t.Errorf("restart %d at %s: %v", restart+1, start, err)
		}
	}
}

func TestARestartThatCanBootInAnotherRedeliveryLeaseIsAnInvalidFixture(t *testing.T) {
	t.Parallel()
	at := capturedAt
	lease := at(6, 54, 0)
	if err := bootsInRedeliveryLease(at(7, 46, 17), lease); err != nil {
		t.Fatalf("a restart booting inside the lease period was refused: %v", err)
	}
	for _, start := range []time.Time{at(7, 51, 17), at(7, 46, 31)} {
		if err := bootsInRedeliveryLease(start, lease); err == nil || !strings.Contains(err.Error(), "INVALID FIXTURE") {
			t.Errorf("a restart at %s, whose boot can reach the lease period from 07:48, was answered %v", start, err)
		}
	}
}
