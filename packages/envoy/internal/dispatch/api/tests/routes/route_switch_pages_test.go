//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func pagedEventsRow(s *core.Server) core.RouteRow {
	whole := testserver.RegisteredRow(s, http.MethodGet, "/events")
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/made-up-events", Versions: core.OnlyV2ForAPI, Description: "Page one of several logs.",
		Resource: whole.Resource, Kind: whole.Kind, Position: whole.Position, Shape: whole.Shape, RefusalForm: core.RefusalProblem,
		Query: testserver.WithParameters(core.OwnerEventsV2Query{}, "issue", "artifact"), By: core.CaseChoice{Sent: []string{"issue", "artifact"}, None: "all"},
		Cases: core.Cases{
			"all":      {Entry: whole},
			"issue":    {Entry: testserver.RegisteredRow(s, http.MethodGet, "/issues/{key}/events"), Path: map[string]string{"key": "issue"}},
			"artifact": {Entry: testserver.RegisteredRow(s, http.MethodGet, "/artifacts/{id}/events"), Path: map[string]string{"id": "artifact"}},
		},
	}
}

// A case keeps the page of its entry: as many rows for a request that names no limit, and the same
// largest limit, also where another case of the address has a longer page. The document of the API
// states the bounds of each case, also in the words on the parameter limit, and of the address the
// longest page and no default.
func TestACaseKeepsTheBoundsOfThePageOfItsEntry(t *testing.T) {
	t.Parallel()
	rig := newSwitchRigOn(t, registering(testserver.RegistriesWithRows(pagedEventsRow)))
	read := func(target string) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, target, nil), apitest.BrokerTestPerson))
	}
	type page struct {
		Limit  int    `json:"limit"`
		Detail string `json:"detail"`
	}
	for _, log := range []struct {
		name, at, own string
		most          int
	}{
		{"all", "/api/v2/made-up-events?", "/api/v2/events?", core.MaxEventReplay},
		{"issue", "/api/v2/made-up-events?issue=" + rig.issue + "&", "/api/v2/issues/" + rig.issue + "/events?", core.MaxEventPage},
	} {
		most := strconv.Itoa(log.most)
		for asked, want := range map[string]struct {
			status int
			page   page
		}{
			"":                                  {http.StatusOK, page{Limit: log.most}},
			"limit=" + most:                     {http.StatusOK, page{Limit: log.most}},
			"limit=" + strconv.Itoa(log.most+1): {http.StatusBadRequest, page{Detail: "limit must be one integer from 1 to " + most}},
		} {
			for _, target := range []string{log.at + asked, log.own + asked} {
				var got page
				answer := read(target)
				if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || answer.Code != want.status || got != want.page {
					t.Errorf("GET %s: answered %d %+v (%v), want %d %+v", target, answer.Code, got, err, want.status, want.page)
				}
			}
		}
	}

	type operation struct {
		Parameters []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			Schema      map[string]any `json:"schema"`
		} `json:"parameters"`
		List  map[string]any `json:"x-list"`
		Cases map[string]struct {
			List map[string]any `json:"x-list"`
		} `json:"x-cases"`
	}
	var document struct {
		Paths map[string]map[string]operation `json:"paths"`
	}
	if err := json.Unmarshal(read("/api/v2/openapi").Body.Bytes(), &document); err != nil {
		t.Fatalf("read the document of the API: %v", err)
	}
	stated := document.Paths["/api/v2/made-up-events"]["get"]
	whole, owned := float64(core.MaxEventReplay), float64(core.MaxEventPage)
	require := func(what string, got, want map[string]any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the document gives %s the bounds %v, want %v", what, got, want)
		}
	}
	for name, most := range map[string]float64{"all": whole, "issue": owned, "artifact": owned} {
		require("the case "+name, stated.Cases[name].List, map[string]any{"default_limit": most, "max_limit": most, "min_limit": 1.0})
	}
	require("the address", stated.List, map[string]any{"default_limit": nil, "max_limit": whole, "min_limit": 1.0})
	var limit map[string]any
	var said string
	for _, parameter := range stated.Parameters {
		if parameter.Name == "limit" {
			limit, said = parameter.Schema, parameter.Description
		}
	}
	require("the parameter limit", limit, map[string]any{"type": "integer", "minimum": 1.0, "maximum": whole})
	if want := "Each case has bounds of its own: 1 to 1000 (default 1000) for all; 1 to 200 (default 200) for artifact, issue."; said != want {
		t.Errorf("the document says of the parameter limit %q, want %q", said, want)
	}
}
