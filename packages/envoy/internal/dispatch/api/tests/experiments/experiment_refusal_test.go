//go:build testhooks

package experiments_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

func experimentDecoded(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	return answer
}

// experimentAt is the member of answer at the dotted path, or nil.
func experimentAt(answer map[string]any, path string) any {
	var at any = answer
	for _, key := range strings.Split(path, ".") {
		object, ok := at.(map[string]any)
		if !ok {
			return nil
		}
		at = object[key]
	}
	return at
}

// experimentNumbersUnder lists each number in the answer's members, by its path, under each of
// tops; an empty list means every member there is null, text or a list of none.
func experimentNumbersUnder(answer map[string]any, tops ...string) []string {
	var numbers []string
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case float64:
			numbers = append(numbers, path)
		case map[string]any:
			for key, member := range value {
				walk(path+"."+key, member)
			}
		case []any:
			for _, member := range value {
				walk(path+"[]", member)
			}
		}
	}
	for _, top := range tops {
		walk(top, answer[top])
	}
	return numbers
}

// TestAStoreThatRefusesTheSessionsReadGivesNullNeverZero distinguishes a denied hours read from a
// denied ties page after successful rank discovery.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAStoreThatRefusesTheSessionsReadGivesNullNeverZero(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	label, _ := storeSplitFixture(t, rig)
	query := experimentDayWindow()
	query.Set("include", "sessions")
	counted := []string{"total.sessions", "total.hours", "total.unmeasured", "cost.model_calls", "cost.unpriced", "cost.uncosted", "others.sessions"}
	_, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
	before := experimentDecoded(t, body)
	for _, path := range counted {
		if _, number := experimentAt(before, path).(float64); !number {
			t.Fatalf("UNKNOWN: the control read gives %s as %v, not a number, so the refused read's nulls prove nothing",
				path, experimentAt(before, path))
		}
	}
	checkCollection := func() {
		t.Helper()
		listed := experimentList(t, rig.handler, "alice", "SBX", experimentDayWindow())
		requireConfigured(t, "collection", listed.Telemetry)
		if len(listed.Items) != 1 || listed.Items[0].Label != "experiment:exp-xb" || listed.Items[0].Issues != 3 ||
			experimentN(listed.Items[0].SessionCount) != 3 || listed.Items[0].SessionCountUnknown != nil {
			t.Fatalf("collection = %s, want experiment:exp-xb with three issues and three authorized sessions", experimentJSON(t, listed))
		}
	}
	checkCollection()

	revoke := func(ctx context.Context, view string) error {
		statement := "REVOKE ON CLUSTER events SELECT ON " + view + " FROM " + telemetry.RoleDispatchReader
		return rig.events.Client(telemetrytest.Schema).Exec(ctx, statement)
	}
	requireStoreRefusal := func(sent []experimentSent, kind string) {
		t.Helper()
		var rankOK bool
		for _, read := range sent {
			switch experimentStatementKind(read) {
			case "rank":
				rankOK = rankOK || read.status == http.StatusOK
			case kind:
				if rankOK && read.status == http.StatusForbidden && read.exception == "497" {
					return
				}
			}
		}
		t.Fatalf("UNKNOWN: no HTTP 403 with exception 497 for %s after successful rank discovery", kind)
	}
	if err := revoke(t.Context(), experimenttest.HoursView); err != nil {
		t.Fatal(err)
	}
	start := len(rig.proxy.statements())
	refused, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
	requireStoreRefusal(rig.proxy.statements()[start:], "hours")
	const hoursReason = "could not read the session hours: clickhouse answered 403 (exception 497)"
	if refused.Telemetry.State != core.TelemetryFailed || core.Deref(refused.Telemetry.Note) != "telemetry read failed: "+hoursReason {
		t.Fatalf("telemetry = %s, want the hours refusal", experimentJSON(t, refused.Telemetry))
	}
	answer := experimentDecoded(t, body)
	if numbers := experimentNumbersUnder(answer, "cost"); len(numbers) > 0 {
		t.Errorf("the refused hours read sends cost numbers at %v", numbers)
	}
	for _, reason := range []string{"total.hours_unknown", "total.open_ms_unknown", "total.tools_unknown", "cost.usd_unknown", "cost.calls_unknown"} {
		if got := experimentAt(answer, reason); got != hoursReason {
			t.Errorf("%s = %v, want %q", reason, got, hoursReason)
		}
	}
	if experimentN(refused.Total.Sessions) != 3 || refused.Total.SessionsUnknown != nil || refused.Total.Hours != nil ||
		refused.Sessions == nil || len(*refused.Sessions) != 3 || len(refused.Roles) != 2 {
		t.Fatalf("hours refusal did not retain three known ties and two roles: %s", body)
	}
	for role, count := range map[string]int64{"architect": 1, "implementer": 2} {
		row := experimentRoleOf(t, refused, role)
		if experimentN(row.Sessions) != count || row.SessionsUnknown != nil || row.Hours != nil || core.Deref(row.HoursUnknown) != hoursReason {
			t.Errorf("role %s = %s, want its known ties and the hours refusal", role, experimentJSON(t, row))
		}
	}
	for _, row := range *refused.Sessions {
		if row.Hours != nil || core.Deref(row.HoursUnknown) != hoursReason {
			t.Errorf("session %s = %s, want the hours refusal", row.SessionID, experimentJSON(t, row))
		}
	}

	start = len(rig.proxy.statements())
	checkCollection()
	sent := rig.proxy.statements()[start:]
	checkExperimentPageStatements(t, sent, "", "", "rank", "ties")
	checkExperimentActivityStatementCount(t, sent, 2)

	ties := rig.proxy.holdPages("ties", 1, nil, func(ctx context.Context) error {
		return revoke(ctx, experimenttest.TiesView)
	})
	start = len(rig.proxy.statements())
	tieRefused, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
	ties.requireMade(t, "ties grant revoked after rank discovery")
	requireStoreRefusal(rig.proxy.statements()[start:], "ties")
	const tieReason = "could not read the session ties: clickhouse answered 403 (exception 497)"
	if tieRefused.Telemetry.State != core.TelemetryFailed || tieRefused.Total.Sessions != nil || core.Deref(tieRefused.Total.SessionsUnknown) != tieReason ||
		tieRefused.Sessions == nil || len(*tieRefused.Sessions) != 0 || len(tieRefused.Roles) != 0 {
		t.Fatalf("ties refusal = %s, want unknown membership and no rows", body)
	}
	if err := rig.events.Client(telemetrytest.Schema).Exec(t.Context(),
		"GRANT ON CLUSTER events SELECT ON "+experimenttest.TiesView+" TO "+telemetry.RoleDispatchReader); err != nil {
		t.Fatal(err)
	}
	collectionTies := rig.proxy.holdPages("ties", 1, nil, func(ctx context.Context) error {
		return revoke(ctx, experimenttest.TiesView)
	})
	start = len(rig.proxy.statements())
	listed := experimentList(t, rig.handler, "alice", "SBX", experimentDayWindow())
	collectionTies.requireMade(t, "collection ties grant revoked after rank discovery")
	requireStoreRefusal(rig.proxy.statements()[start:], "ties")
	if listed.Telemetry.State != core.TelemetryFailed || core.Deref(listed.Telemetry.Note) != "telemetry read failed: "+tieReason ||
		len(listed.Items) != 0 || listed.Total != nil || listed.TotalUnknown == nil ||
		listed.TotalUnknown.Reason != "membership_refused" || listed.TotalUnknown.Detail != tieReason {
		t.Fatalf("collection = %s, want no confirmed experiments and null total beside the tie-page refusal", experimentJSON(t, listed))
	}
}
