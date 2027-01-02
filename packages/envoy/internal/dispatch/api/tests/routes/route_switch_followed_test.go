//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	v2routes "github.com/sjawhar/envoy/internal/dispatch/routes/v2"
)

type followedNote struct {
	Text string `json:"text"`
}

type followedNotePost struct {
	Kind  string `json:"kind" enum:"note"`
	Issue string `json:"issue"`
	followedNote
}

type followedVotePost struct {
	Kind  string `json:"kind" enum:"vote"`
	Issue string `json:"issue"`
	followedNote
}

type followedQuery struct {
	Kind  *string `query:"kind" enum:"note,vote"`
	Issue *string `query:"issue"`
}

func followedRows(pattern string) []core.RouteRowForTest {
	ofIssue := map[string]string{"key": "issue"}
	cases := func(method string, body any, change func(*core.RouteRowForTest)) core.Cases {
		note, vote := faultEntry(method, "/issues/{key}/comments", body), faultEntry(method, "/issues/{key}/asks", body)
		change(&note)
		change(&vote)
		note.Handler, vote.Handler = echoed, echoed
		return core.Cases{"note": {Entry: note, Path: ofIssue}, "vote": {Entry: vote, Path: ofIssue}}
	}
	shape := testserver.MadeUpRow().Shape
	return []core.RouteRowForTest{{
		Method: http.MethodPost, Pattern: pattern, Versions: core.OnlyV2ForAPI, Shape: shape,
		Body: core.RequestBodyForAPI{Kind: core.BodyKindUnionForAPI, Arms: map[string]reflect.Type{
			"note": reflect.TypeFor[followedNotePost](), "vote": reflect.TypeFor[followedVotePost](),
		}},
		By: core.CaseChoice{Value: "kind"}, Cases: cases(http.MethodPost, followedNote{}, func(*core.RouteRowForTest) {}),
	}, {
		Method: http.MethodGet, Pattern: pattern, Versions: core.OnlyV2ForAPI, Query: followedQuery{}, Shape: shape,
		By: core.CaseChoice{Value: "kind"}, Cases: cases(http.MethodGet, nil, func(row *core.RouteRowForTest) { row.Read.AsOf = core.AsOfAnswersForTest }),
	}}
}

func addressRefusedInOldCodes(t *testing.T) string {
	t.Helper()
	listed := v2routes.RefusalFaults()
	for _, route := range slices.Sorted(maps.Keys(listed)) {
		pattern, read := strings.CutPrefix(route, http.MethodGet+" /api/v2")
		if _, written := listed[http.MethodPost+" /api/v2"+pattern]; read && written && !strings.Contains(pattern, "{") {
			return pattern
		}
	}
	t.Fatal("no address without a parameter is refused in the older codes at both GET and POST: delete the half of this test that asks one")
	return ""
}

// A case is refused in the codes of the address that the request called, by the route with cases and
// by the layers of the case, whatever the case's own address answers. Both cases here have the
// address of an old route.
func TestACaseIsRefusedInTheCodesOfTheAddressCalled(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	const follows = "/handoffs"
	old := addressRefusedInOldCodes(t)
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, slices.Concat(followedRows(follows), followedRows(old))...)
	ofIssue := `,"issue":"` + rig.issue + `"`
	for _, refusal := range []struct {
		name, method, query, body string
		before                    apicode.Code
		input                     string
	}{
		{"a kind that is none", http.MethodPost, "", `{"kind":"burnt"` + ofIssue + `}`, apicode.InvalidKind, "kind"},
		{"a body that is no JSON", http.MethodPost, "", `{`, apicode.InvalidJSON, ""},
		{"a member that the case takes of another type", http.MethodPost, "", `{"kind":"note","text":7` + ofIssue + `}`, apicode.InvalidJSON, "text"},
		{"a NUL character in a member of the case", http.MethodPost, "", `{"kind":"note","text":"\u0000"` + ofIssue + `}`, apicode.NULCharacter, "text"},
		{"two sessions", http.MethodGet, "kind=note&issue=" + rig.issue + "&session=a&session=b", "", apicode.InvalidQuery, "session"},
		{"a past time that does not decode", http.MethodGet, "kind=note&issue=" + rig.issue + "&as_of=%zz", "", apicode.InvalidAsOf, "as_of"},
		{"a past time that is none", http.MethodGet, "kind=note&issue=" + rig.issue + "&as_of=yesterday", "", apicode.InvalidAsOf, "as_of"},
	} {
		for pattern, code := range map[string]apicode.Code{follows: apicode.InvalidInput, old: refusal.before} {
			request := httptest.NewRequest(refusal.method, "/api/v2"+pattern+"?"+refusal.query, strings.NewReader(refusal.body))
			request.Header.Set("Content-Type", "application/json")
			answer := rig.Serve(apitest.WithPerson(request, apitest.BrokerTestPerson))
			member := ""
			if refusal.input != "" && pattern == follows {
				member = fmt.Sprintf(`"input":%q`, refusal.input)
			}
			requireRefused(t, refusal.name+" at "+pattern, answer, http.StatusBadRequest, code.Name(), member)
			if pattern == old && strings.Contains(answer.Body.String(), `"input"`) {
				t.Errorf("%s at an old address: answered %s, want no member input", refusal.name, answer.Body)
			}
		}
	}

	for _, row := range slices.Concat(followedRows(follows), followedRows(old)) {
		route := requestkit.MountRowForTest(row)[0]
		names := map[string]bool{}
		for _, code := range api.CodesWithCasesForTest(route) {
			names[code.Name()] = true
		}
		at := row.Pattern == follows
		if names["INVALID_INPUT"] != (at || route.ReadsStrictly()) || names["INVALID_QUERY"] == at || names["NUL_CHARACTER"] == at || names["INVALID_KIND"] == at {
			t.Errorf("the document names for %s %s: INVALID_INPUT %t, INVALID_QUERY %t, NUL_CHARACTER %t, INVALID_KIND %t; the address follows the cases: %t", row.Method, row.Pattern,
				names["INVALID_INPUT"], names["INVALID_QUERY"], names["NUL_CHARACTER"], names["INVALID_KIND"], at)
		}
	}
}

// A single read with cases inside a read of several records is refused in the codes of its own
// address, not in those of the read that carries it nor of its case. The case is an old route's.
func TestASingleReadWithCasesIsRefusedInTheCodesOfItsOwnAddress(t *testing.T) {
	t.Parallel()
	rig := newSwitchRigOn(t, registering(testserver.RegistriesWithRows(func(s *core.Server) core.RouteRow {
		followers := testserver.RegisteredRow(s, http.MethodGet, "/comments/{id}/followers")
		return core.RouteRow{
			Method: http.MethodGet, Pattern: "/asks/{id}", Versions: core.OnlyV2ForAPI, Query: followers.Query, Shape: followers.Shape, List: followers.List,
			Description: "A made-up read.", Resource: "asks", Kind: followers.Kind,
			By: core.CaseChoice{Fields: []string{"id"}, Names: []string{"followers"}, Pick: func(*http.Request, *core.CaseFields, func() (model.Viewer, error)) (string, error) {
				return "followers", nil
			}},
			Cases: core.Cases{"followers": {Entry: followers}},
		}
	})))
	query := url.Values{"read": {"/api/v2/asks/none?session=a&session=b"}}
	answer := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, "/api/v2/reference-reads?"+query.Encode(), nil), apitest.BrokerTestPerson))
	items := apitest.DecodeBody[struct {
		Items []graph.ReferenceRead `json:"items"`
	}](t, answer).Items
	want := problemText(t, apicode.InvalidInput, "session is given 2 times; it names one session", "input", "session")
	if len(items) != 1 || string(items[0].Body)+"\n" != want {
		t.Errorf("the single read answered %d %s, want %s", answer.Code, answer.Body, want)
	}
}
