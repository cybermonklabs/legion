//go:build testhooks

package experiments_test

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
)

// The reason each cost gives when one of its hours has a model cost too large to count exactly:
// the store's pusd_overflow, in the words of the window, a role, a session and the other sessions.
const (
	windowCostTooLarge  = "The window has an hour with a model cost too large to count exactly, so the model cost is unknown."
	roleCostTooLarge    = "this role has an hour with a model cost too large to count exactly"
	sessionCostTooLarge = "this session has an hour with a model cost too large to count exactly"
	othersCostTooLarge  = "the other sessions have an hour with a model cost too large to count exactly"
)

// costSignalAnswer is the sessions, roles, cost, total and others Dispatch sends for three
// sessions without a store: large and fits of role prover, other of role worker, whose hours cost
// 1, 2 and 3 micro-dollars, with 3, 1 and 2 model calls and none unpriced. mark, where not nil,
// changes large's sum, as an hour of the store's would: pusd_overflow, or an hour whose priced_usd
// is not finite or whose priced_pusd is NULL beside priced calls. Either way the 1 micro-dollar is
// only the hours whose cost is known.
func costSignalAnswer(t *testing.T, mark func(*telemetry.ExperimentSessionSum)) (sessions, roles []experimentWire, cost, total, others experimentWire) {
	t.Helper()
	tie := func(id, role string) telemetry.ExperimentSessionTie {
		return telemetry.ExperimentSessionTie{IssueKey: "SBX-1", Host: "box-1", SessionID: id, WorkerRole: role}
	}
	sum := func(id string, pico int64, calls uint64) telemetry.ExperimentSessionSum {
		return telemetry.ExperimentSessionSum{IssueKey: "SBX-1", Host: "box-1", SessionID: id, Hours: 2, OpenMS: 7_200_000,
			States: []telemetry.ExperimentStateTime{{State: "model", MS: 600_000}}, ModelCalls: calls, PricedPUSD: big.NewInt(pico)}
	}
	large := sum("large", 1_000_000, 3)
	if mark != nil {
		mark(&large)
	}
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		Ties: []telemetry.ExperimentSessionTie{tie("large", "prover"), tie("fits", "prover"), tie("other", "worker")},
		Sums: []telemetry.ExperimentSessionSum{large, sum("fits", 2_000_000, 1), sum("other", 3_000_000, 2)},
	})
	sums := api.ExperimentSumsOfForTest(read)
	totalRead, costRead, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(sums), nil)
	othersRead, _ := api.ExperimentOthersOfForTest([]string{"box-1"}, read, nil)
	wire := func(value any) []byte { return []byte(experimentJSON(t, value)) }
	return experimentWireAs[[]experimentWire](t, wire(api.ExperimentSumsSessionReadsForTest(sums, api.ExperimentSumsOrderForTest(sums)))),
		experimentWireAs[[]experimentWire](t, wire(api.ExperimentSumsRoleReadsForTest(sums, nil, nil))),
		experimentWireAs[experimentWire](t, wire(costRead)), experimentWireAs[experimentWire](t, wire(totalRead)),
		experimentWireAs[experimentWire](t, wire(othersRead))
}

// TestEveryCostThatHoldsAnHourTooLargeToCountIsUnknown holds each cost that includes an hour the
// store flags with pusd_overflow to null beside a reason that says a model cost is too large to
// count, in its own words: the session's, its role's, the window's and the other sessions'. None
// is 0 or the other hours' 1 micro-dollar, and each figure that is not a cost keeps its value: the
// calls and the open time. The costs that do not include the hour stay known. An hour with the
// flag whose priced_usd is also not finite, as the store answers for a NaN call beside one too
// large to count, keeps the flag's reason. The control is the same sessions with no flag, where
// every cost is known, so each null is the flag's.
func TestEveryCostThatHoldsAnHourTooLargeToCountIsUnknown(t *testing.T) {
	t.Parallel()
	sessions, roles, cost, _, others := costSignalAnswer(t, nil)
	requireExperimentFields(t, "control session large", experimentWireRow(t, sessions, "session_id", "large"),
		map[string]string{"usd": "0.000001", "usd_unknown": "null"})
	requireExperimentFields(t, "control role prover", experimentWireRow(t, roles, "role", "prover"),
		map[string]string{"usd": "0.000003", "usd_unknown": "null"})
	requireExperimentFields(t, "control cost", cost, map[string]string{"usd": "0.000006", "usd_unknown": "null"})
	requireExperimentFields(t, "control others", others, map[string]string{"usd": "0.000006", "usd_unknown": "null"})

	for _, both := range []bool{false, true} {
		sessions, roles, cost, total, others := costSignalAnswer(t, func(sum *telemetry.ExperimentSessionSum) {
			sum.PUSDOverflow = true
			if both {
				sum.NonFiniteHours = 1
			}
		})
		name := map[bool]string{false: "overflow", true: "overflow and not finite"}[both]
		requireExperimentFields(t, name+" session large", experimentWireRow(t, sessions, "session_id", "large"), map[string]string{
			"usd": "null", "usd_unknown": strconv.Quote(sessionCostTooLarge), "model_calls": "3", "calls_unknown": "null", "open_ms": "7200000",
		})
		requireExperimentFields(t, name+" session fits", experimentWireRow(t, sessions, "session_id", "fits"),
			map[string]string{"usd": "0.000002", "usd_unknown": "null"})
		requireExperimentFields(t, name+" session other", experimentWireRow(t, sessions, "session_id", "other"),
			map[string]string{"usd": "0.000003", "usd_unknown": "null"})
		requireExperimentFields(t, name+" role prover", experimentWireRow(t, roles, "role", "prover"), map[string]string{
			"usd": "null", "usd_unknown": strconv.Quote(roleCostTooLarge), "model_calls": "4", "calls_unknown": "null",
		})
		requireExperimentFields(t, name+" role worker", experimentWireRow(t, roles, "role", "worker"),
			map[string]string{"usd": "0.000003", "usd_unknown": "null"})
		requireExperimentFields(t, name+" cost", cost, map[string]string{
			"usd": "null", "usd_unknown": strconv.Quote(windowCostTooLarge), "model_calls": "6", "calls_unknown": "null",
		})
		requireExperimentFields(t, name+" total", total, map[string]string{"sessions": "3", "open_ms": "21600000"})
		requireExperimentFields(t, name+" others", others, map[string]string{"usd": "null", "usd_unknown": strconv.Quote(othersCostTooLarge), "sessions": "3"})
	}
}

// noKnownCost is the reason a cost gives when count of its sessions has a model call the store has
// no price for, with no other cause.
func noKnownCost(count, sessions int) string {
	return strconv.Quote(fmt.Sprintf("%d of %d sessions have no known cost (%d with a model call the store has no price for), "+
		"so the cost is unknown, not lower", count, sessions, count))
}

// TestEveryCostThatHoldsAnHourWhoseCostIsNotFiniteIsUnknown holds each cost that includes an hour
// whose priced_usd is a NaN or an infinity to null beside the reason Dispatch gives for a model
// call the store has no price for: the store counts such a call as priced, not in unpriced, so the
// hour's priced_usd is the only sign, and its priced_pusd adds nothing to the sum. The session's,
// its role's, the window's and the other sessions' costs are null, never 0 or the other hours' 1
// micro-dollar, each reason counts the session among those with no known cost, and unpriced keeps
// the store's 0. The calls and the open time keep their values, and the costs that do not include
// the hour stay known. The control is the same sessions with no such hour, where every cost is
// known, so each null is the hour's. Each of the two signals alone gives the same answer: the
// count of hours whose priced_usd is not finite, and the count of hours whose priced_pusd is NULL
// beside priced calls, which the store gives for the same call.
func TestEveryCostThatHoldsAnHourWhoseCostIsNotFiniteIsUnknown(t *testing.T) {
	t.Parallel()
	sessions, _, cost, _, _ := costSignalAnswer(t, nil)
	requireExperimentFields(t, "control session large", experimentWireRow(t, sessions, "session_id", "large"),
		map[string]string{"usd": "0.000001", "usd_unknown": "null", "unpriced": "0"})
	requireExperimentFields(t, "control cost", cost, map[string]string{"usd": "0.000006", "usd_unknown": "null", "unpriced": "0"})

	for _, signal := range []struct {
		name string
		mark func(*telemetry.ExperimentSessionSum)
	}{
		{"not finite", func(sum *telemetry.ExperimentSessionSum) { sum.NonFiniteHours = 1 }},
		{"null cost", func(sum *telemetry.ExperimentSessionSum) { sum.NullPUSDHours = 1 }},
		{"both", func(sum *telemetry.ExperimentSessionSum) { sum.NonFiniteHours, sum.NullPUSDHours = 1, 1 }},
	} {
		sessions, roles, cost, total, others := costSignalAnswer(t, signal.mark)
		requireExperimentFields(t, signal.name+" session large", experimentWireRow(t, sessions, "session_id", "large"), map[string]string{
			"usd": "null", "usd_unknown": noKnownCost(1, 1), "model_calls": "3", "unpriced": "0", "calls_unknown": "null", "open_ms": "7200000",
		})
		requireExperimentFields(t, signal.name+" session fits", experimentWireRow(t, sessions, "session_id", "fits"),
			map[string]string{"usd": "0.000002", "usd_unknown": "null"})
		requireExperimentFields(t, signal.name+" session other", experimentWireRow(t, sessions, "session_id", "other"),
			map[string]string{"usd": "0.000003", "usd_unknown": "null"})
		requireExperimentFields(t, signal.name+" role prover", experimentWireRow(t, roles, "role", "prover"), map[string]string{
			"usd": "null", "usd_unknown": noKnownCost(1, 2), "model_calls": "4", "unpriced": "0", "calls_unknown": "null",
		})
		requireExperimentFields(t, signal.name+" role worker", experimentWireRow(t, roles, "role", "worker"),
			map[string]string{"usd": "0.000003", "usd_unknown": "null"})
		requireExperimentFields(t, signal.name+" cost", cost, map[string]string{
			"usd": "null", "usd_unknown": noKnownCost(1, 3), "model_calls": "6", "unpriced": "0", "calls_unknown": "null",
		})
		requireExperimentFields(t, signal.name+" total", total, map[string]string{"sessions": "3", "open_ms": "21600000"})
		requireExperimentFields(t, signal.name+" others", others, map[string]string{"usd": "null", "usd_unknown": noKnownCost(1, 3), "sessions": "3"})
	}
}

// TestCostsPastInt64AreSummedExactly holds the costs Dispatch adds across sessions to exact sums:
// two sessions of 2^63 - 1 pico-dollars each, which each fit an Int64, are 2^64 - 2 together,
// sent as 18,446,744.07371 USD, where an Int64 sum would wrap to -2 pico-dollars. Each session is
// sent from its own sum, 9,223,372.036855 USD. One session whose own sum is 2^64 - 2, as the store
// sums a session's hours past Int64, is sent the same 18,446,744.07371 USD, as are its role and the
// window.
func TestCostsPastInt64AreSummedExactly(t *testing.T) {
	t.Parallel()
	var fields api.ExperimentReadingFieldsForTest
	for _, id := range []string{"w1", "w2"} {
		fields.Ties = append(fields.Ties, telemetry.ExperimentSessionTie{IssueKey: "SBX-1", Host: "box-1", SessionID: id, WorkerRole: "a"})
		fields.Sums = append(fields.Sums, telemetry.ExperimentSessionSum{IssueKey: "SBX-1", Host: "box-1", SessionID: id, Hours: 1, OpenMS: 1,
			States: []telemetry.ExperimentStateTime{{State: "model", MS: 1}}, ModelCalls: 1, PricedPUSD: big.NewInt(math.MaxInt64)})
	}
	sums := api.ExperimentSumsOfForTest(*api.NewExperimentReadingForTest(fields))
	sessions := experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, api.ExperimentSumsSessionReadsForTest(sums, api.ExperimentSumsOrderForTest(sums)))))
	for _, id := range []string{"w1", "w2"} {
		requireExperimentFields(t, "session "+id, experimentWireRow(t, sessions, "session_id", id), map[string]string{"usd": "9223372.036855", "usd_unknown": "null"})
	}
	roles := experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, api.ExperimentSumsRoleReadsForTest(sums, nil, nil))))
	requireExperimentFields(t, "role a", experimentWireRow(t, roles, "role", "a"), map[string]string{"usd": "18446744.07371", "usd_unknown": "null"})
	_, cost, _ := api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(sums), nil)
	requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, []byte(experimentJSON(t, cost))), map[string]string{"usd": "18446744.07371", "usd_unknown": "null"})

	wide := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 64), big.NewInt(2))
	one := api.ExperimentSumsOfForTest(*api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		Ties: []telemetry.ExperimentSessionTie{{IssueKey: "SBX-1", Host: "box-1", SessionID: "w3", WorkerRole: "b"}},
		Sums: []telemetry.ExperimentSessionSum{{IssueKey: "SBX-1", Host: "box-1", SessionID: "w3", Hours: 2, OpenMS: 1,
			States: []telemetry.ExperimentStateTime{{State: "model", MS: 1}}, ModelCalls: 2, PricedPUSD: wide}},
	}))
	sessions = experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, api.ExperimentSumsSessionReadsForTest(one, api.ExperimentSumsOrderForTest(one)))))
	requireExperimentFields(t, "session w3", experimentWireRow(t, sessions, "session_id", "w3"), map[string]string{"usd": "18446744.07371", "usd_unknown": "null"})
	roles = experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, api.ExperimentSumsRoleReadsForTest(one, nil, nil))))
	requireExperimentFields(t, "role b", experimentWireRow(t, roles, "role", "b"), map[string]string{"usd": "18446744.07371", "usd_unknown": "null"})
	_, cost, _ = api.ExperimentTotalsOfForTest(api.ExperimentSumsTotalForTest(one), nil)
	requireExperimentFields(t, "cost of w3", experimentWireAs[experimentWire](t, []byte(experimentJSON(t, cost))), map[string]string{"usd": "18446744.07371", "usd_unknown": "null"})
}

// The item route sends each cost that includes an hour the stand-in store flags with
// pusd_overflow as unknown, with its scope's reason, and per_proof.usd with the window's: session
// large has an hour of two calls, one of 10,000,000 USD, whose 10^19 pico-dollars an Int64 cannot
// hold, and an hour of 0.25 USD that fits. The session's, its role's, the window's and the
// per-proof cost are null, never 0.25 or 0, while the calls, the work and the per-proof work keep
// their values. Sessions fits and other, whose hours fit, keep their costs, and so does role
// worker. The stand-in prices each call by the store's rule (experimenttest.UseTimedCalls).
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheExperimentRouteSendsEachCostThatHoldsAnHourTooLargeToCountAsUnknown(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	experimenttest.UseTimedCalls(t, rig.events)
	const label, host = "experiment:too-large", "box-1"
	issue := experimentIssue(t, rig.handler, "SBX", label)
	segment := experimentSegment("too-large", "c-throughput", 4003, "example/too-large")
	experimenttest.WriteLaunch(t, rig.events, "SBX", "too-large", segment.RunKey)
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(segment, "v-too-large"))
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(segment, "v-too-large", "too-large-proof", 1, experimentDay.Add(10*time.Hour), 1, 0))
	hour := func(session string, at int, usd ...float64) experimenttest.Hour {
		start := experimentDay.Add(time.Duration(at) * time.Hour)
		calls := make([]experimenttest.ModelCall, len(usd))
		for index, cost := range usd {
			calls[index] = experimenttest.ModelCall{At: start.Add(time.Duration(index+1) * time.Minute), USD: cost}
		}
		return experimenttest.Hour{
			Host: host, SessionID: session, HourUTC: start, OpenMS: uint64(time.Hour / time.Millisecond),
			States:       []experimenttest.StateTime{{State: "model", MS: 600_000}},
			SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1, PublishedAt: experimentPublished, ModelFacts: calls,
		}
	}
	experimenttest.WriteTies(t, rig.events, experimentTie(issue, host, "large", "prover"), experimentTie(issue, host, "fits", "prover"),
		experimentTie(issue, host, "other", "worker"))
	experimenttest.WriteHours(t, rig.events, hour("large", 2, 0.5, 1e7), hour("large", 3, 0.25), hour("fits", 2, 0.000001), hour("other", 2, 0.000002))

	query := experimentDayWindow()
	query.Set("include", "sessions")
	answer, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
	requireConfigured(t, "the experiment's read", answer.Telemetry)
	wire := experimentWireAs[experimentWire](t, body)
	sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
	roles := experimentWireAs[[]experimentWire](t, wire["roles"])
	if len(sessions) != 3 || len(roles) != 2 {
		t.Fatalf("UNKNOWN: the read answered %d sessions and %d roles, want 3 and 2", len(sessions), len(roles))
	}
	requireExperimentFields(t, "session large", experimentWireRow(t, sessions, "session_id", "large"), map[string]string{
		"usd": "null", "usd_unknown": strconv.Quote(sessionCostTooLarge), "model_calls": "3", "unpriced": "0", "calls_unknown": "null",
	})
	requireExperimentFields(t, "session fits", experimentWireRow(t, sessions, "session_id", "fits"),
		map[string]string{"usd": "0.000001", "usd_unknown": "null"})
	requireExperimentFields(t, "session other", experimentWireRow(t, sessions, "session_id", "other"),
		map[string]string{"usd": "0.000002", "usd_unknown": "null"})
	requireExperimentFields(t, "role prover", experimentWireRow(t, roles, "role", "prover"), map[string]string{
		"usd": "null", "usd_unknown": strconv.Quote(roleCostTooLarge), "model_calls": "4", "calls_unknown": "null",
	})
	requireExperimentFields(t, "role worker", experimentWireRow(t, roles, "role", "worker"),
		map[string]string{"usd": "0.000002", "usd_unknown": "null"})
	requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]), map[string]string{
		"usd": "null", "usd_unknown": strconv.Quote(windowCostTooLarge), "model_calls": "5", "unpriced": "0", "calls_unknown": "null",
	})
	requireExperimentFields(t, "total parts", experimentWireAs[experimentWire](t, experimentWireAs[experimentWire](t, wire["total"])["parts"]),
		map[string]string{"work": "2400000"})
	requireExperimentFields(t, "per_proof", experimentWireAs[experimentWire](t, wire["per_proof"]), map[string]string{
		"proofs": "1", "work_ms": "2400000", "work_ms_reason": "null", "usd": "null", "usd_reason": strconv.Quote(windowCostTooLarge),
	})
}

// The item route sends each cost that includes an hour with a call whose cost is a NaN as unknown,
// with the reason it gives for a model call the store has no price for, and per_proof.usd with
// the window's: session nan has an hour of a 0.5 USD call and a NaN one, which the stand-in store
// prices as the store does, with priced_pusd NULL, priced_usd NaN and no call in unpriced, and an
// hour of 0.25 USD. The session's, its role's, the window's and the per-proof cost are null, never
// 0.25 or 0, the window counts one uncosted session and unpriced stays 0, while the calls, the
// work and the per-proof work keep their values. Sessions fits and other, whose costs are finite,
// keep their costs, and so does role worker.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheExperimentRouteSendsEachCostThatHoldsANaNCallCostAsUnknown(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	experimenttest.UseTimedCalls(t, rig.events)
	const label, host = "experiment:not-finite", "box-1"
	issue := experimentIssue(t, rig.handler, "SBX", label)
	segment := experimentSegment("not-finite", "c-throughput", 4004, "example/not-finite")
	experimenttest.WriteLaunch(t, rig.events, "SBX", "not-finite", segment.RunKey)
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(segment, "v-not-finite"))
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(segment, "v-not-finite", "not-finite-proof", 1, experimentDay.Add(10*time.Hour), 1, 0))
	hour := func(session string, at int, usd ...float64) experimenttest.Hour {
		start := experimentDay.Add(time.Duration(at) * time.Hour)
		calls := make([]experimenttest.ModelCall, len(usd))
		for index, cost := range usd {
			calls[index] = experimenttest.ModelCall{At: start.Add(time.Duration(index+1) * time.Minute), USD: cost}
		}
		return experimenttest.Hour{
			Host: host, SessionID: session, HourUTC: start, OpenMS: uint64(time.Hour / time.Millisecond),
			States:       []experimenttest.StateTime{{State: "model", MS: 600_000}},
			SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1, PublishedAt: experimentPublished, ModelFacts: calls,
		}
	}
	experimenttest.WriteTies(t, rig.events, experimentTie(issue, host, "nan", "prover"), experimentTie(issue, host, "fits", "prover"),
		experimentTie(issue, host, "other", "worker"))
	experimenttest.WriteHours(t, rig.events, hour("nan", 2, 0.5, math.NaN()), hour("nan", 3, 0.25), hour("fits", 2, 0.000001),
		hour("other", 2, 0.000002))

	query := experimentDayWindow()
	query.Set("include", "sessions")
	answer, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
	requireConfigured(t, "the experiment's read", answer.Telemetry)
	wire := experimentWireAs[experimentWire](t, body)
	sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
	roles := experimentWireAs[[]experimentWire](t, wire["roles"])
	if len(sessions) != 3 || len(roles) != 2 {
		t.Fatalf("UNKNOWN: the read answered %d sessions and %d roles, want 3 and 2", len(sessions), len(roles))
	}
	requireExperimentFields(t, "session nan", experimentWireRow(t, sessions, "session_id", "nan"), map[string]string{
		"usd": "null", "usd_unknown": noKnownCost(1, 1), "model_calls": "3", "unpriced": "0", "calls_unknown": "null",
	})
	requireExperimentFields(t, "session fits", experimentWireRow(t, sessions, "session_id", "fits"),
		map[string]string{"usd": "0.000001", "usd_unknown": "null"})
	requireExperimentFields(t, "session other", experimentWireRow(t, sessions, "session_id", "other"),
		map[string]string{"usd": "0.000002", "usd_unknown": "null"})
	requireExperimentFields(t, "role prover", experimentWireRow(t, roles, "role", "prover"), map[string]string{
		"usd": "null", "usd_unknown": noKnownCost(1, 2), "model_calls": "4", "unpriced": "0", "calls_unknown": "null",
	})
	requireExperimentFields(t, "role worker", experimentWireRow(t, roles, "role", "worker"),
		map[string]string{"usd": "0.000002", "usd_unknown": "null"})
	requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]), map[string]string{
		"usd": "null", "usd_unknown": noKnownCost(1, 3), "model_calls": "5", "unpriced": "0", "uncosted": "1", "calls_unknown": "null",
	})
	requireExperimentFields(t, "total parts", experimentWireAs[experimentWire](t, experimentWireAs[experimentWire](t, wire["total"])["parts"]),
		map[string]string{"work": "2400000"})
	requireExperimentFields(t, "per_proof", experimentWireAs[experimentWire](t, wire["per_proof"]), map[string]string{
		"proofs": "1", "work_ms": "2400000", "work_ms_reason": "null", "usd": "null", "usd_reason": noKnownCost(1, 3),
	})
}
