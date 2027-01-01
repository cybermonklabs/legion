//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type doorQuery struct {
	Kind  *string `query:"kind" enum:"a,b,c"`
	Issue *string `query:"issue"`
}

type doorTargets struct {
	Issue *string `query:"issue"`
	Other *string `query:"other"`
}

type doorPost struct {
	Kind  string `json:"kind" enum:"a,b,c"`
	Issue string `json:"issue"`
	faultNote
}

func entryRefusingAt(place string) core.RouteRowForTest {
	entry := faultEntry(http.MethodPost, "/issues/{key}/made-up-"+place, faultNote{})
	entry.ResultsScope = place != "limits"
	switch place {
	case "person":
		entry.Caller.Kind = routing.CallerPerson
	case "settings":
		entry.Caller.Kind = routing.CallerSettings
	}
	return entry
}

func doorOf(inQuery bool, places []string) []core.RouteRowForTest {
	row := core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-doors", Versions: routing.OnlyV2, Shape: testserver.MadeUpRow().Shape,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: doorPost{}}, By: core.CaseChoice{Value: "kind"}, Cases: core.Cases{},
	}
	if inQuery {
		row.Query, row.Body.Type = doorQuery{}, faultNote{}
	}
	rows := []core.RouteRowForTest{}
	for index, name := range []string{"a", "b", "c"} {
		entry := entryRefusingAt(places[index])
		row.Cases[name], rows = core.Case{Entry: entry, Path: map[string]string{"key": "issue"}}, append(rows, entry)
	}
	return append(rows, row)
}

func doorBySent() []core.RouteRowForTest {
	none, issue, other := entryRefusingAt("limits"), entryRefusingAt("login"), entryRefusingAt("person")
	none.Pattern, none.ProjectOf = "/made-up-limits", routing.ProjectPathNone
	return []core.RouteRowForTest{none, issue, other, {
		Method: http.MethodPost, Pattern: "/made-up-doors", Versions: routing.OnlyV2, Shape: none.Shape, Query: doorTargets{}, Body: none.Body,
		By: core.CaseChoice{Sent: []string{"issue", "other"}, None: "none"},
		Cases: core.Cases{
			"none": {Entry: none}, "issue": {Entry: issue, Path: map[string]string{"key": "issue"}}, "other": {Entry: other, Path: map[string]string{"key": "other"}},
		},
	}}
}

type doorAnswer struct {
	status                int
	code, challenge, body string
}

func answersAtTheDoor(t *testing.T, rig *switchRig, rows []core.RouteRowForTest) func(target string, body map[string]any) doorAnswer {
	t.Helper()
	handler := testserver.BesideRows(rig.Served, rig.Handler, rows...)
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	rig.Broker.Says(token, apitest.ResultsOnlyToken(caller.Jkt, repeatsOpen))
	return func(target string, body map[string]any) doorAnswer {
		t.Helper()
		request := caller.Presenting(t, http.MethodPost, target, token, body)
		request.Header.Set(contracts.DispatchLoginHeader, "bob")
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return doorAnswer{answer.Code, apitest.RefusalCode(answer.Body.Bytes()), answer.Header().Get("WWW-Authenticate"), answer.Body.String()}
	}
}

// Where every case refuses the caller and only the body says which one is asked for, the answer is
// that of the case which let the caller furthest in, whatever the names of the cases are. Cases that
// refuse at one place answer with the first of them by name.
func TestAClosedDoorAnswersForTheCaseThatLetTheCallerFurthestIn(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	for _, closed := range []struct {
		places   []string
		furthest string
		status   int
		code     string
	}{
		{[]string{"limits", "person", "login"}, "login", http.StatusConflict, "LOGIN_CHANGED"},
		{[]string{"person", "login", "limits"}, "login", http.StatusConflict, "LOGIN_CHANGED"},
		{[]string{"login", "limits", "person"}, "login", http.StatusConflict, "LOGIN_CHANGED"},
		{[]string{"limits", "person", "settings"}, "person", http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"},
		{[]string{"settings", "limits", "person"}, "settings", http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"},
	} {
		send := answersAtTheDoor(t, rig, doorOf(false, closed.places))
		own := send("/api/v2/issues/"+rig.issue+"/made-up-"+closed.furthest, map[string]any{"text": "Hello."})
		if own.status != closed.status || own.code != closed.code || (own.challenge != "") != (closed.code == "OAUTH_SCOPE_REQUIRED") {
			t.Errorf("the address of the case %s: answered %+v, want %d %s", closed.furthest, own, closed.status, closed.code)
		}
		for _, kind := range []string{"a", "b", "c"} {
			if answer := send("/api/v2/made-up-doors", map[string]any{"kind": kind, "issue": rig.issue, "text": "Hello."}); answer != own {
				t.Errorf("the cases closed at %v, asked for %s: answered %+v\nwant the answer of the case %s: %+v", closed.places, kind, answer, closed.furthest, own)
			}
		}
	}
}

// A case that the query names answers for itself, by the value of a field, by the one field that is
// sent or by none that is. A query that names none, or more than one, says no more than a body that
// nobody has read yet.
func TestAClosedDoorAnswersForTheCaseThatTheQueryNames(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	byValue := answersAtTheDoor(t, rig, doorOf(true, []string{"limits", "person", "login"}))
	bySent := answersAtTheDoor(t, rig, doorBySent())
	ofIssue, text := "/issues/"+rig.issue+"/made-up-", map[string]any{"text": "Hello."}
	for _, sent := range []struct {
		name             string
		send             func(string, map[string]any) doorAnswer
		query, own, code string
	}{
		{"the value of the first case", byValue, "?kind=a&issue=" + rig.issue, ofIssue + "limits", "RESULTS_ONLY_TOKEN"},
		{"the value of the second", byValue, "?kind=b&issue=" + rig.issue, ofIssue + "person", "OAUTH_SCOPE_REQUIRED"},
		{"the value of the third", byValue, "?kind=c&issue=" + rig.issue, ofIssue + "login", "LOGIN_CHANGED"},
		{"no value", byValue, "?issue=" + rig.issue, ofIssue + "login", "LOGIN_CHANGED"},
		{"the value of no case", byValue, "?kind=d&issue=" + rig.issue, ofIssue + "login", "LOGIN_CHANGED"},
		{"two values", byValue, "?kind=a&kind=b&issue=" + rig.issue, ofIssue + "login", "LOGIN_CHANGED"},
		{"one field", bySent, "?issue=" + rig.issue, ofIssue + "login", "LOGIN_CHANGED"},
		{"the other field", bySent, "?other=" + rig.issue, ofIssue + "person", "OAUTH_SCOPE_REQUIRED"},
		{"both fields", bySent, "?issue=" + rig.issue + "&other=" + rig.issue, ofIssue + "login", "LOGIN_CHANGED"},
		{"neither field", bySent, "", "/made-up-limits", "RESULTS_ONLY_TOKEN"},
	} {
		own := sent.send("/api/v2"+sent.own, text)
		if answer := sent.send("/api/v2/made-up-doors"+sent.query, text); answer != own || answer.code != sent.code {
			t.Errorf("%s in the query: answered %+v\nwant %s, the answer of %s: %+v", sent.name, answer, sent.code, sent.own, own)
		}
	}
}
