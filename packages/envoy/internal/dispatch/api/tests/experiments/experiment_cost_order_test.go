//go:build testhooks

package experiments_test

import (
	"maps"
	"math"
	"math/big"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
)

// The cost and order cases both servers share (packages/activity/shared/cost-order-parity.json),
// in one place. Each session has one model call, given by its float64 bits; the store prices it in
// whole pico-dollars, and a cost Dispatch sends is rounded once, from its own exact sum, half away
// from zero, to whole micro-dollars.
type costOrderSession struct {
	id   string
	bits uint64
	pico int64
	usd  string
}

var costOrderSessions = []costOrderSession{
	{"session-1", 0x3e7ad7f29abcaf48, 100_000, "0"},
	{"session-2", 0x3ec421f5f40d8376, 2_400_000, "0.000002"},
	// Less than half a pico-dollar under the half micro-dollar: the call costs exactly the half,
	// which rounds up, where rounding the float64 gives 1.000002.
	{"session-3", 0x3ff000029f16b11b, 1_000_002_500_000, "1.000003"},
	// A whole pico-dollar under the half micro-dollar rounds down.
	{"session-4", 0x3ff000029f169f85, 1_000_002_499_999, "1.000002"},
}

// costOrderTotal is the cost of sessions 1 and 2 together: 2,500,000 pico-dollars, exactly half a
// micro-dollar over two, which gives 0.000003. Their float64 sum gives 0.000002, and so do their
// sent costs added up.
const costOrderTotal, costOrderTotalPico = "0.000003", 2_500_000

// costOrderRoles is the shared roles, each with its work in nanoseconds (nil is unknown), and
// costOrderRoleOrder their order as sent: prover's one more nanosecond puts it before the tie; B
// (U+0042) comes before a (U+0061) by code point; U+E000 comes before U+10000 by code point, which
// is UTF-8 byte order, where UTF-16 code units put U+10000 first.
var costOrderRoles = []struct {
	role string
	work *uint64
}{
	{"a", new(uint64(3_600_000_000_000))},
	{"\U00010000", nil},
	{"zeta", new(uint64(7_200_000_000_000))},
	{"B", new(uint64(3_600_000_000_000))},
	{"\ue000", nil},
	{"prover", new(uint64(3_600_000_000_001))},
}

var costOrderRoleOrder = []string{"zeta", "prover", "B", "a", "\ue000", "\U00010000"}

// The item route rounds each cost it sends once, from its own exact sum of the hours' pico-dollars:
// a session's, a role's and the experiment's, on the shared cases. It never adds rounded parts and
// never rounds a float64 sum. The stand-in hours view prices each call by the store's rule
// (experimenttest.UseTimedCalls). A second experiment holds the shared role ties at whole
// milliseconds, which the hours carry: zeta's two hours first, then B before a at equal work, then
// the two roles with no hour row, U+E000 before U+10000.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheExperimentRouteRoundsEachCostOnceAndOrdersRolesByWork(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	experimenttest.UseTimedCalls(t, rig.events)
	const host = "box-1"
	hour := func(session string, at int, work uint64, calls ...uint64) experimenttest.Hour {
		start := experimentDay.Add(time.Duration(at) * time.Hour)
		facts := make([]experimenttest.ModelCall, len(calls))
		for index, bits := range calls {
			facts[index] = experimenttest.ModelCall{At: start.Add(time.Duration(index+1) * time.Minute), USD: math.Float64frombits(bits)}
		}
		return experimenttest.Hour{
			Host: host, SessionID: session, HourUTC: start, OpenMS: uint64(time.Hour / time.Millisecond),
			States:       []experimenttest.StateTime{{State: "model", MS: work}},
			SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1, PublishedAt: experimentPublished, ModelFacts: facts,
		}
	}
	const costLabel, orderLabel = "experiment:cost-order", "experiment:role-order"
	costIssue := experimentIssue(t, rig.handler, "SBX", costLabel)
	orderIssue := experimentIssue(t, rig.handler, "SBX", orderLabel)
	const hourMS = uint64(time.Hour / time.Millisecond)
	for index, session := range costOrderSessions[:2] {
		experimenttest.WriteTies(t, rig.events, experimentTie(costIssue, host, session.id, "a"))
		experimenttest.WriteHours(t, rig.events, hour(session.id, index+2, hourMS/2, session.bits))
	}
	experimenttest.WriteTies(t, rig.events,
		experimentTie(orderIssue, host, costOrderSessions[2].id, "B"), experimentTie(orderIssue, host, costOrderSessions[3].id, "a"),
		experimentTie(orderIssue, host, "session-5", "\ue000"), experimentTie(orderIssue, host, "session-6", "\U00010000"),
		experimentTie(orderIssue, host, "session-7", "zeta"))
	experimenttest.WriteHours(t, rig.events,
		hour(costOrderSessions[2].id, 2, hourMS, costOrderSessions[2].bits), hour(costOrderSessions[3].id, 3, hourMS, costOrderSessions[3].bits),
		hour("session-7", 4, hourMS, 0), hour("session-7", 5, hourMS))

	read := func(label string) (experimentWire, []experimentWire, []experimentWire) {
		t.Helper()
		query := experimentDayWindow()
		query.Set("include", "sessions")
		answer, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
		requireConfigured(t, label+"'s read", answer.Telemetry)
		wire := experimentWireAs[experimentWire](t, body)
		return wire, experimentWireAs[[]experimentWire](t, wire["sessions"]), experimentWireAs[[]experimentWire](t, wire["roles"])
	}
	wire, sessions, roles := read(costLabel)
	if len(sessions) != 2 || len(roles) != 1 {
		t.Fatalf("UNKNOWN: %s answered %d sessions and %d roles, want 2 and 1", costLabel, len(sessions), len(roles))
	}
	for _, session := range costOrderSessions[:2] {
		requireExperimentFields(t, "session "+session.id, experimentWireRow(t, sessions, "session_id", session.id),
			map[string]string{"usd": session.usd, "usd_unknown": "null", "model_calls": "1"})
	}
	requireExperimentFields(t, "role a", roles[0], map[string]string{"usd": costOrderTotal, "usd_unknown": "null"})
	requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]), map[string]string{"usd": costOrderTotal, "usd_unknown": "null"})

	_, sessions, roles = read(orderLabel)
	for _, session := range costOrderSessions[2:] {
		requireExperimentFields(t, "session "+session.id, experimentWireRow(t, sessions, "session_id", session.id),
			map[string]string{"usd": session.usd, "usd_unknown": "null", "model_calls": "1"})
	}
	want := []string{"zeta", "B", "a", "\ue000", "\U00010000"}
	works := map[string]string{"zeta": "7200000", "B": "3600000", "a": "3600000", "\ue000": "null", "\U00010000": "null"}
	order := make([]string, len(roles))
	for index, role := range roles {
		order[index] = experimentWireAs[string](t, role["role"])
		requireExperimentFields(t, "role "+strconv.QuoteToASCII(order[index])+" parts", experimentWireAs[experimentWire](t, role["parts"]),
			map[string]string{"work": works[order[index]]})
	}
	if !slices.Equal(order, want) {
		t.Errorf("roles come in the order %+q, want %+q: by work, largest first, then by name in code-point order", order, want)
	}
}

// TestTheSharedCostCasesAreEachRoundedOnceFromTheirOwnSum holds the shared cost cases without a
// store: each call's float64 is priced by the store's rule (experimenttest.PicoUSD) to the shared
// pico-dollars, and each session's and the two sessions' sums are sent as the shared amounts. The
// float64 path is the control: the float64 sum rounded to six places gives 0.000002 for the total
// and 1.000002 for session 3, so the check can tell the two rules apart.
func TestTheSharedCostCasesAreEachRoundedOnceFromTheirOwnSum(t *testing.T) {
	t.Parallel()
	var fields api.ExperimentReadingFieldsForTest
	for _, session := range costOrderSessions {
		if pico, priced, overflow := experimenttest.PicoUSD(math.Float64frombits(session.bits)); !priced || overflow || pico != session.pico {
			t.Errorf("session %s's call is priced at %d pico-dollars (priced %t, too large %t), want %d", session.id, pico, priced, overflow, session.pico)
		}
		fields.Ties = append(fields.Ties, telemetry.ExperimentSessionTie{IssueKey: "SBX-1", Host: "box-1", SessionID: session.id, WorkerRole: "a"})
		fields.Sums = append(fields.Sums, telemetry.ExperimentSessionSum{IssueKey: "SBX-1", Host: "box-1", SessionID: session.id,
			Hours: 1, OpenMS: 1, States: []telemetry.ExperimentStateTime{{State: "model", MS: 1}}, ModelCalls: 1, PricedPUSD: big.NewInt(session.pico)})
	}
	floatPath := func(usd float64) string { return strconv.FormatFloat(usd, 'f', 6, 64) }
	if total, third := floatPath(math.Float64frombits(costOrderSessions[0].bits)+math.Float64frombits(costOrderSessions[1].bits)),
		floatPath(math.Float64frombits(costOrderSessions[2].bits)); total != "0.000002" || third != "1.000002" {
		t.Fatalf("UNKNOWN: the float64 path gives %s for the total and %s for session 3, want 0.000002 and 1.000002, so the case cannot tell the two rules apart", total, third)
	}
	sums := api.ExperimentSumsOfForTest(*api.NewExperimentReadingForTest(fields))
	rows := api.ExperimentSumsSessionReadsForTest(sums, api.ExperimentSumsOrderForTest(sums))
	for _, session := range costOrderSessions {
		requireExperimentFields(t, "session "+session.id, experimentWireRow(t, experimentWireAs[[]experimentWire](t, []byte(experimentJSON(t, rows))), "session_id", session.id),
			map[string]string{"usd": session.usd, "usd_unknown": "null"})
	}
	if got := experimentJSON(t, api.ExperimentUSDForTest(big.NewInt(costOrderTotalPico))); got != costOrderTotal {
		t.Errorf("the two sessions' %d pico-dollars are sent as %s, want %s", costOrderTotalPico, got, costOrderTotal)
	}
}

// costOrderRoleNames is the roles' order as roleReads sends it, for sessions of a role each, one
// hour of model work each; a nil work is a tie with no hour row, so its role's work is null.
func costOrderRoleNames(t *testing.T, work map[string]*uint64) []string {
	t.Helper()
	const host = "box-1"
	var fields api.ExperimentReadingFieldsForTest
	for _, role := range slices.Sorted(maps.Keys(work)) {
		id := "s-" + role
		fields.Ties = append(fields.Ties, telemetry.ExperimentSessionTie{Host: host, SessionID: id, WorkerRole: role})
		if ms := work[role]; ms != nil {
			fields.Sums = append(fields.Sums, telemetry.ExperimentSessionSum{Host: host, SessionID: id, Hours: 1,
				States: []telemetry.ExperimentStateTime{{State: "model", MS: *ms}}})
		}
	}
	roles := api.ExperimentSumsRoleReadsForTest(api.ExperimentSumsOfForTest(*api.NewExperimentReadingForTest(fields)), nil, nil)
	names := make([]string, len(roles))
	for index, role := range roles {
		names[index] = role.Role
		if known := role.Parts.Work != nil; known != (work[role.Role] != nil) {
			t.Fatalf("UNKNOWN: role %s has work %s, want it known exactly when its session has an hour row", role.Role, experimentJSON(t, role.Parts.Work))
		}
	}
	return names
}

// TestExperimentRolesComeByWorkLargestFirstThenByName holds the roles' order: by parts.work as
// sent, largest first; a role whose work is null after every known one; equal work, and nulls, by
// name in code-point order. Each case puts the order by work against the order by name, except
// equal work, where the two agree; the shared ties put B before a, and U+E000 before U+10000.
func TestExperimentRolesComeByWorkLargestFirstThenByName(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name string
		work map[string]*uint64
		want []string
	}{
		{"more work comes first", map[string]*uint64{"alpha": new(uint64(1000)), "zeta": new(uint64(3000))}, []string{"zeta", "alpha"}},
		{"equal work goes by name", map[string]*uint64{"zeta": new(uint64(1000)), "alpha": new(uint64(1000)), "mid": new(uint64(1000))},
			[]string{"alpha", "mid", "zeta"}},
		{"null work comes last, by name", map[string]*uint64{"aaa": nil, "zzz": nil, "mmm": new(uint64(5))}, []string{"mmm", "aaa", "zzz"}},
		{"upper case before lower at equal work", map[string]*uint64{"a": new(uint64(3_600_000)), "B": new(uint64(3_600_000))}, []string{"B", "a"}},
		{"code points, not UTF-16 units, among nulls", map[string]*uint64{"\U00010000": nil, "\ue000": nil, "x": new(uint64(1))},
			[]string{"x", "\ue000", "\U00010000"}},
	} {
		if got := costOrderRoleNames(t, check.work); !slices.Equal(got, check.want) {
			t.Errorf("%s: roles come in the order %+q, want %+q", check.name, got, check.want)
		}
	}
}

// TestExperimentRolesCompareWorkInExactNanoseconds holds the roles' order to the exact work sent,
// on the shared roles: prover's 3,600,000.000001 ms come before B's and a's 3,600,000 ms, and two
// works that are the same float64, 10,000,000,000,000.000001 and .000002 ms, still come larger
// first. A null work comes last.
func TestExperimentRolesCompareWorkInExactNanoseconds(t *testing.T) {
	t.Parallel()
	const less, more = "10000000000000.000001", "10000000000000.000002"
	l, _ := strconv.ParseFloat(less, 64)
	m, _ := strconv.ParseFloat(more, 64)
	if l != m {
		t.Fatalf("UNKNOWN: %s and %s are different float64 values, so they cannot show an exact comparison", less, more)
	}
	order := func(roles []api.ExperimentRoleReadForTest) []string {
		api.ExperimentOrderRolesForTest(roles)
		got := make([]string, len(roles))
		for index, role := range roles {
			got[index] = role.Role
		}
		return got
	}
	floats := []api.ExperimentRoleReadForTest{
		{Role: "a-null"},
		{Role: "alpha", Parts: api.ExperimentPartsReadForTest{Work: new(api.ExperimentDurationForTest(less))}},
		{Role: "beta", Parts: api.ExperimentPartsReadForTest{Work: new(api.ExperimentDurationForTest(more))}},
	}
	if got, want := order(floats), []string{"beta", "alpha", "a-null"}; !slices.Equal(got, want) {
		t.Errorf("roles come in the order %v, want %v", got, want)
	}
	shared := make([]api.ExperimentRoleReadForTest, len(costOrderRoles))
	for index, role := range costOrderRoles {
		shared[index].Role = role.role
		if role.work != nil {
			ms := strconv.FormatUint(*role.work/1_000_000, 10)
			if ns := *role.work % 1_000_000; ns != 0 {
				ms += "." + strconv.FormatUint(1_000_000+ns, 10)[1:]
			}
			shared[index].Parts.Work = new(api.ExperimentDurationForTest(ms))
		}
	}
	if got := order(shared); !slices.Equal(got, costOrderRoleOrder) {
		t.Errorf("the shared roles come in the order %+q, want %+q", got, costOrderRoleOrder)
	}
}
