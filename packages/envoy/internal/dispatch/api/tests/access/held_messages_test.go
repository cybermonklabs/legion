//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	heldSession = "ses_held_reporter"
	heldIdle    = "ses_held_idle"
	heldOther   = "ses_held_other"
	heldPath    = "/api/v2/agents/" + heldSession
)

type heldAnswer struct {
	Outcome      string             `json:"outcome"`
	HeldMessages *core.HeldMessages `json:"held_messages"`
}

func heldText(count *int, reason *string) string {
	switch {
	case count == nil && reason == nil:
		return "nothing"
	case count == nil || reason == nil:
		return fmt.Sprintf("the count %v with the reason %v", count, reason)
	}
	return fmt.Sprintf("%d %s", *count, *reason)
}

type heldRig struct {
	*testserver.BrokerTokenRig
	reporter apitest.Sender
}

func newHeldRig(t *testing.T) heldRig {
	t.Helper()
	return newHeldRigWith(t, envoy.StateLive)
}

func newHeldRigWith(t *testing.T, reporterState string) heldRig {
	t.Helper()
	reporter := apitest.StatesSession(heldSession, apitest.StatesSeen)
	reporter["state"] = reporterState
	listenerURL, _ := testserver.NewFakeListener(t, nil, []map[string]any{
		reporter, apitest.StatesSession(heldIdle, apitest.StatesSeen),
	})
	rig := heldRig{BrokerTokenRig: testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})}
	apitest.CreateTestProject(t, rig.Handler, apitest.BrokerTestProject)
	rig.reporter = rig.Agent(t, heldSession, apitest.BrokerTestPerson, "the-reporter's-token")
	rig.report(t, "the reporter's first use", rig.reporter, 0, "")
	rig.Agent(t, heldIdle, apitest.BrokerTestPerson, "the-idle-session's-token")(http.MethodPatch, "/api/v2/agents/"+heldIdle, heldReport(0, ""))
	return rig
}

func heldReport(count int, reason string) map[string]any {
	held := map[string]any{"count": count}
	if reason != "" {
		held["reason"] = reason
	}
	return map[string]any{"held_messages": held}
}

func (rig heldRig) report(t *testing.T, what string, as apitest.Sender, count int, reason string) heldAnswer {
	t.Helper()
	response := as(http.MethodPatch, heldPath, heldReport(count, reason))
	apitest.RequireTaken(t, what, response, http.StatusOK)
	return apitest.DecodeBody[heldAnswer](t, response)
}

func (rig heldRig) stored(t *testing.T) (held string, version int64) {
	t.Helper()
	var count *int
	var reason *string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select held_count, held_reason, xmin::text::bigint from agent_sessions where id = $1`, heldSession).
		Scan(&count, &reason, &version); err != nil {
		t.Fatalf("read what the session holds: %v", err)
	}
	return heldText(count, reason), version
}

func (rig heldRig) storedTurn(t *testing.T) (held string, version int64) {
	t.Helper()
	var count *int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select held_turn_count, xmin::text::bigint from agent_sessions where id = $1`, heldSession).
		Scan(&count, &version); err != nil {
		t.Fatalf("read what the session holds in a turn: %v", err)
	}
	if count == nil {
		return "nothing", version
	}
	return strconv.Itoa(*count), version
}

func (rig heldRig) requireHeld(t *testing.T, what, unsaved, turn string) {
	t.Helper()
	if held, _ := rig.stored(t); held != unsaved {
		t.Errorf("%s: the session holds %s for its unsaved record, want %s", what, held, unsaved)
	}
	if held, _ := rig.storedTurn(t); held != turn {
		t.Errorf("%s: the session holds %s in a turn, want %s", what, held, turn)
	}
}

var heldReads = []string{
	"/api/v1/agents/states?id=" + heldSession + "&id=" + heldIdle,
	"/api/v2/agents/states?id=" + heldSession + "&id=" + heldIdle,
	"/api/v1/agents",
	"/api/v2/agents",
}

func (rig heldRig) read(t *testing.T, target string) (*httptest.ResponseRecorder, map[string]map[string]any) {
	t.Helper()
	response := testserver.ListRead(t, rig.Handler, target, apitest.ListReadOptions{})
	apitest.ListETagOf(t, response, "GET "+target)
	var items []map[string]any
	if bytes.HasPrefix(response.Body.Bytes(), []byte("[")) {
		items = apitest.DecodeBody[[]map[string]any](t, response)
	} else {
		items = apitest.DecodeBody[core.Page[map[string]any]](t, response).Items
	}
	byID := map[string]map[string]any{}
	for _, item := range items {
		byID[item["session_id"].(string)] = item
	}
	if !slices.Equal(slices.Sorted(maps.Keys(byID)), []string{heldIdle, heldSession}) {
		t.Fatalf("GET %s lists %v, want both sessions", target, slices.Sorted(maps.Keys(byID)))
	}
	return response, byID
}

func (rig heldRig) requireShown(t *testing.T, what string, count int) {
	t.Helper()
	rig.requireShownAs(t, what, count, model.HeldRecordUnsaved)
}

func (rig heldRig) requireShownAs(t *testing.T, what string, count int, reason string) {
	t.Helper()
	for _, target := range heldReads {
		_, items := rig.read(t, target)
		var want any
		if count > 0 {
			want = map[string]any{"count": float64(count), "reason": reason}
		}
		if got := items[heldSession]["held_messages"]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: GET %s shows held_messages %v for the reporter, want %v", what, target, got, want)
		}
		if value, shown := items[heldIdle]["held_messages"]; shown {
			t.Errorf("%s: GET %s shows held_messages %v for the session that holds nothing", what, target, value)
		}
	}
}

func TestASessionReportsTheMessagesItHoldsAndTheListsShowThem(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	before := map[string]*httptest.ResponseRecorder{}
	for _, target := range heldReads {
		response, items := rig.read(t, target)
		before[target] = response
		for id, item := range items {
			if value, shown := item["held_messages"]; shown {
				t.Errorf("GET %s shows held_messages %v for %s, which holds nothing", target, value, id)
			}
		}
	}

	reported := rig.report(t, "the report", rig.reporter, 2, model.HeldRecordUnsaved)
	if want := (heldAnswer{Outcome: "set", HeldMessages: &core.HeldMessages{Count: 2, Reason: model.HeldRecordUnsaved}}); !reflect.DeepEqual(reported, want) {
		t.Errorf("the report answered %+v, want %+v", reported, want)
	}
	held, version := rig.stored(t)
	if held != "2 "+model.HeldRecordUnsaved {
		t.Fatalf("the session holds %s after the report, want 2 %s", held, model.HeldRecordUnsaved)
	}
	rig.requireShown(t, "after the report", 2)

	rig.report(t, "the same report again", rig.reporter, 2, model.HeldRecordUnsaved)
	if again, repeated := rig.stored(t); again != held || repeated != version {
		t.Errorf("the same report again left %s at version %d, want %s at version %d: it wrote the row", again, repeated, held, version)
	}

	rig.report(t, "a changed report", rig.reporter, 3, model.HeldRecordUnsaved)
	if changed, _ := rig.stored(t); changed != "3 "+model.HeldRecordUnsaved {
		t.Errorf("the session holds %s after the changed report, want 3 %s", changed, model.HeldRecordUnsaved)
	}
	rig.requireShown(t, "after the change", 3)

	cleared := rig.report(t, "the clear", rig.reporter, 0, "")
	if want := (heldAnswer{Outcome: "set", HeldMessages: &core.HeldMessages{}}); !reflect.DeepEqual(cleared, want) {
		t.Errorf("the clear answered %+v, want %+v", cleared, want)
	}
	if left, _ := rig.stored(t); left != "nothing" {
		t.Errorf("the session holds %s after the clear, want nothing", left)
	}
	for _, target := range heldReads {
		after, _ := rig.read(t, target)
		if !bytes.Equal(after.Body.Bytes(), before[target].Body.Bytes()) {
			t.Errorf("GET %s after the clear: %s", target, apitest.WhereTheAnswerMoved(before[target].Body.Bytes(), after.Body.Bytes()))
		}
		if tag, was := after.Header().Get("ETag"), before[target].Header().Get("ETag"); tag != was {
			t.Errorf("GET %s after the clear has the ETag %s, want %s as before the report", target, tag, was)
		}
	}
}

func TestTheTwoReasonsAreCountedApartAndTheListsShowTheUnsavedRecordFirst(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)

	reported := rig.report(t, "the bridge's report", rig.reporter, 3, model.HeldTurnRunning)
	if want := (heldAnswer{Outcome: "set", HeldMessages: &core.HeldMessages{Count: 3, Reason: model.HeldTurnRunning}}); !reflect.DeepEqual(reported, want) {
		t.Errorf("the bridge's report answered %+v, want %+v", reported, want)
	}
	rig.requireHeld(t, "after the bridge's report", "nothing", "3")
	rig.requireShownAs(t, "after the bridge's report", 3, model.HeldTurnRunning)

	turn, version := rig.storedTurn(t)
	rig.report(t, "the bridge's report again", rig.reporter, 3, model.HeldTurnRunning)
	if again, repeated := rig.storedTurn(t); again != turn || repeated != version {
		t.Errorf("the bridge's report again left %s at version %d, want %s at version %d: it wrote the row", again, repeated, turn, version)
	}

	rig.report(t, "the plugin's report", rig.reporter, 2, model.HeldRecordUnsaved)
	rig.requireHeld(t, "after both reports", "2 "+model.HeldRecordUnsaved, "3")
	rig.requireShownAs(t, "after both reports", 2, model.HeldRecordUnsaved)

	rig.report(t, "the plugin's clear, which names no reason", rig.reporter, 0, "")
	rig.requireHeld(t, "after the plugin's clear", "nothing", "3")
	rig.requireShownAs(t, "after the plugin's clear", 3, model.HeldTurnRunning)

	rig.report(t, "the plugin's report once more", rig.reporter, 2, model.HeldRecordUnsaved)
	cleared := rig.report(t, "the bridge's clear", rig.reporter, 0, model.HeldTurnRunning)
	if want := (heldAnswer{Outcome: "set", HeldMessages: &core.HeldMessages{Reason: model.HeldTurnRunning}}); !reflect.DeepEqual(cleared, want) {
		t.Errorf("the bridge's clear answered %+v, want %+v", cleared, want)
	}
	rig.requireHeld(t, "after the bridge's clear", "2 "+model.HeldRecordUnsaved, "nothing")
	rig.requireShownAs(t, "after the bridge's clear", 2, model.HeldRecordUnsaved)

	rig.report(t, "the plugin's clear that names its reason", rig.reporter, 0, model.HeldRecordUnsaved)
	rig.requireHeld(t, "after both clears", "nothing", "nothing")
	rig.requireShownAs(t, "after both clears", 0, "")
}

func TestTheListsShowNoHeldMessagesOfASessionThatIsNotLive(t *testing.T) {
	t.Parallel()
	rig := newHeldRigWith(t, envoy.StateUnresponsive)
	rig.report(t, "the report", rig.reporter, 2, model.HeldRecordUnsaved)
	rig.report(t, "the bridge's report", rig.reporter, 3, model.HeldTurnRunning)
	rig.requireHeld(t, "after both reports", "2 "+model.HeldRecordUnsaved, "3")
	for _, target := range heldReads {
		if _, items := rig.read(t, target); items[heldSession]["held_messages"] != nil {
			t.Errorf("GET %s shows held_messages %v for the reporter, which is %s", target, items[heldSession]["held_messages"], envoy.StateUnresponsive)
		}
	}
}

func TestOnlyTheSessionItselfReportsWhatItHolds(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	rig.report(t, "the report", rig.reporter, 2, model.HeldRecordUnsaved)
	held, _ := rig.stored(t)
	other := rig.Agent(t, heldOther, apitest.BrokerTestPerson, "another session's token")
	agent := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "an agent token that proves no session", nil).Token
	apitest.SeedExec(t, rig.Database, "hold the token to the session's project", `update agent_tokens set projects = array[$1::text] where owner = $2`,
		apitest.BrokerTestProject, apitest.BrokerTestPerson)
	unprovenAs := func(session string) apitest.Sender {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			body.(map[string]any)["actor"] = model.Actor{Kind: "session", ID: session}
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+agent, ""))
		}
	}
	unproven := unprovenAs(heldSession)
	person := func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, path, body, apitest.BrokerTestPerson)
	}
	proof := func(on bool) {
		apitest.RequireTaken(t, "set proven_sessions", rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+apitest.BrokerTestProject,
			map[string]any{"proven_sessions": on}), http.StatusOK)
	}

	for _, refused := range []struct {
		name     string
		as       apitest.Sender
		isProven bool
	}{
		{"another session", other, true},
		{"a person", person, true},
		{"a credential that proves no session, where the project requires proven sessions", unproven, true},
		{"a credential that proves no session and names another one, where the project does not require proof", unprovenAs(heldOther), false},
	} {
		proof(refused.isProven)
		response := refused.as(http.MethodPatch, heldPath, heldReport(5, model.HeldRecordUnsaved))
		if code := apitest.DecodeBody[apitest.RefusedWrite](t, response).Code; response.Code != http.StatusForbidden || code != "SESSION_SCOPE" {
			t.Errorf("%s: the report answered %d %s, want 403 SESSION_SCOPE", refused.name, response.Code, response.Body.String())
		}
		if after, _ := rig.stored(t); after != held {
			t.Errorf("%s: the refused report left the session holding %s, want %s", refused.name, after, held)
		}
		response = refused.as(http.MethodPatch, heldPath, heldReport(5, model.HeldTurnRunning))
		if code := apitest.DecodeBody[apitest.RefusedWrite](t, response).Code; response.Code != http.StatusForbidden || code != "SESSION_SCOPE" {
			t.Errorf("%s: the bridge's report answered %d %s, want 403 SESSION_SCOPE", refused.name, response.Code, response.Body.String())
		}
		if after, _ := rig.storedTurn(t); after != "nothing" {
			t.Errorf("%s: the refused report of the bridge left the session holding %s in a turn, want nothing", refused.name, after)
		}
	}

	rig.report(t, "a credential that proves no session, where the project does not require proof", unproven, 5, model.HeldRecordUnsaved)
	if after, _ := rig.stored(t); after != "5 "+model.HeldRecordUnsaved {
		t.Errorf("the accepted report left %s, want 5 %s", after, model.HeldRecordUnsaved)
	}
}

func TestAHeldReportOfAnUnknownValueIsRefused(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	rig.report(t, "the report", rig.reporter, 2, model.HeldRecordUnsaved)
	held, _ := rig.stored(t)
	for _, refused := range []struct {
		name string
		body map[string]any
	}{
		{"no change", map[string]any{}},
		{"a null change", map[string]any{"held_messages": nil}},
		{"a member the route does not take", map[string]any{"held_messages": map[string]any{"count": 0}, "zz_unknown": 1}},
		{"a member held_messages does not take", map[string]any{"held_messages": map[string]any{"count": 0, "since": 1}}},
		{"an unknown reason", map[string]any{"held_messages": map[string]any{"count": 1, "reason": "full_disk"}}},
		{"an unknown reason for nothing held", map[string]any{"held_messages": map[string]any{"count": 0, "reason": "full_disk"}}},
		{"an empty reason", map[string]any{"held_messages": map[string]any{"count": 1, "reason": ""}}},
		{"a count without a reason", map[string]any{"held_messages": map[string]any{"count": 1}}},
		{"a reason without a count", map[string]any{"held_messages": map[string]any{"reason": model.HeldRecordUnsaved}}},
		{"a null count", map[string]any{"held_messages": map[string]any{"count": nil}}},
		{"a negative count", map[string]any{"held_messages": map[string]any{"count": -1, "reason": model.HeldRecordUnsaved}}},
		{"a count too large for the column", map[string]any{"held_messages": map[string]any{"count": int64(1) << 31, "reason": model.HeldRecordUnsaved}}},
	} {
		response := rig.reporter(http.MethodPatch, heldPath, refused.body)
		if code := apitest.DecodeBody[apitest.RefusedWrite](t, response).Code; response.Code != http.StatusBadRequest || code != "INVALID_BODY" {
			t.Errorf("%s: the report answered %d %s, want 400 INVALID_BODY", refused.name, response.Code, response.Body.String())
		}
		if after, _ := rig.stored(t); after != held {
			t.Errorf("%s: the refused report left the session holding %s, want %s", refused.name, after, held)
		}
	}
}

func TestAHeldReportThatNamesAMemberTwiceTakesTheLastValue(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	rig.report(t, "the report", rig.reporter, 2, model.HeldRecordUnsaved)
	twice := json.RawMessage(`{"held_messages": {"count": 2, "reason": "` + model.HeldRecordUnsaved + `"}, "held_messages": {"count": 0}}`)
	apitest.RequireTaken(t, "the clear named after a report", rig.reporter(http.MethodPatch, heldPath, twice), http.StatusOK)
	if left, _ := rig.stored(t); left != "nothing" {
		t.Errorf("the session holds %s after a body whose last held_messages clears it, want nothing", left)
	}
}

func TestTheHeldColumnsHoldACountAboveZeroWithAReasonOrNeither(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	for _, broken := range []struct {
		name   string
		count  *int
		reason *string
	}{
		{"a reason with no count", nil, new(model.HeldRecordUnsaved)},
		{"a count with no reason", new(2), nil},
		{"a count of 0 with a reason", new(0), new(model.HeldRecordUnsaved)},
	} {
		_, err := rig.Database.Pool.Exec(t.Context(), `update agent_sessions set held_count = $2, held_reason = $3 where id = $1`, heldSession, broken.count, broken.reason)
		if state := store.ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "agent_sessions_held_check" {
			t.Errorf("%s: the write answered %v, want SQLSTATE %s naming agent_sessions_held_check", broken.name, err, pgerrcode.CheckViolation)
		}
	}
}

func TestTheTurnCountHoldsACountAboveZeroOrNothing(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	for _, broken := range []int{0, -1} {
		_, err := rig.Database.Pool.Exec(t.Context(), `update agent_sessions set held_turn_count = $2 where id = $1`, heldSession, broken)
		if state := store.ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "agent_sessions_held_turn_check" {
			t.Errorf("a count of %d: the write answered %v, want SQLSTATE %s naming agent_sessions_held_turn_check", broken, err, pgerrcode.CheckViolation)
		}
	}
}

func TestAHeldReportOfASessionWithNoRecordMakesNone(t *testing.T) {
	t.Parallel()
	const session = "ses_held_unrecorded"
	rig := newHeldRig(t)
	report := rig.Agent(t, session, apitest.BrokerTestPerson, "the unrecorded session's token")
	path := "/api/v2/agents/" + session
	mend := breakSessionUse(t, rig.Database, useWriteRefused, session)
	defer mend()
	response := report(http.MethodPatch, path, heldReport(1, model.HeldRecordUnsaved))
	if code := apitest.DecodeBody[apitest.RefusedWrite](t, response).Code; response.Code != http.StatusServiceUnavailable || code != "SESSION_UNRECORDED" {
		t.Errorf("the report of a session with no record answered %d %s, want 503 SESSION_UNRECORDED", response.Code, response.Body.String())
	}
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from agent_sessions where id = $1`, session); rows != 0 {
		t.Fatalf("the refused report left %d rows of the session, want none", rows)
	}
	mend()
	apitest.RequireTaken(t, "the report once the session's use is recorded", report(http.MethodPatch, path, heldReport(1, model.HeldRecordUnsaved)), http.StatusOK)
}
