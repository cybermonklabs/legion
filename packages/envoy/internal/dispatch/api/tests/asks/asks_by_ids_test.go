//go:build testhooks

package asks_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

// TestTheListOfAsksKeepsTheAsksThatIDsNames reads asks by their ids: the oldest first, in every state, each
// once. An id that names no ask of the caller, and a text that is no id, are left out and change no count. An
// ask that the caller may not read is answered as one that does not exist.
func TestTheListOfAsksKeepsTheAsksThatIDsNames(t *testing.T) {
	t.Parallel()
	const here, elsewhere, session, inside = "IDHERE", "IDELSE", "ses_ebebebebebeb", apitest.AccessRestricted
	world, takeCut := testserver.NewAsOfThreadWorld(t, here)
	deps := *api.ServerDepsForTest(world.Served)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": elsewhere, "name": "Another project"}, "alice")
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v2/projects/"+elsewhere, map[string]any{"default_assignee": "alice"}, "alice")
	other := apitest.AsOfIssue(t, world.Handler, map[string]any{"project": elsewhere, "title": "Work of another project"}).Key
	first := testserver.OpenAskAs(t, world.Handler, world.Issue, session, "Which day?")
	second := testserver.OpenAskAs(t, world.Handler, world.Issue, session, "Which hour?")
	testserver.OpenAskAs(t, world.Handler, world.Issue, session, "Which room?")
	hidden := testserver.OpenAskAs(t, world.Handler, other, session, "Which colour?")
	cut := takeCut()
	apitest.AnswerAskV2(t, world.Handler, second, "alice", map[string]any{"text": "Ten."})
	apitest.SeedExec(t, deps.Store, "the issue closed under its open ask", `update issues set status = 'done', closed_at = now() where key = $1`, world.Issue)
	testserver.SeedMember(t, deps.Store, deps, inside, "restricted", here)
	testserver.MakeProjectPrivate(t, deps.Store, deps, elsewhere)
	missing := apitest.MissingDocument
	ids := "ids=" + strings.Join([]string{second, hidden, "no-id", missing, strings.ToUpper(first), second}, ",")
	for query, want := range map[string][]string{
		ids: {first, second}, ids + "&sort=-created_at": {second, first}, ids + "&state=open": {first}, ids + "&state=answered": {second},
		"ids=" + hidden: {}, "ids=no-id": {},
		ids + "&state=open&as_of=" + cut.String(): {first, second},
	} {
		answer := apitest.DispatchRequest(t, world.Handler, http.MethodGet, "/api/v2/asks?"+query, nil, inside)
		apitest.RequireTaken(t, "GET /api/v2/asks?"+query, answer, http.StatusOK)
		page, listed := apitest.DecodeBody[askroutes.AskListV2](t, answer), []string{}
		for _, ask := range page.Items {
			listed = append(listed, ask.ID)
		}
		if !slices.Equal(listed, want) || page.Total != len(want) || !strings.Contains(answer.Body.String(), `"next":null`) {
			t.Errorf("?%s lists %v of %d, want %v and a next of null: %s", query, listed, page.Total, want, apitest.CutBody(answer.Body.String()))
		}
	}
	alone := func(id string) askroutes.AskListV2 {
		t.Helper()
		answer := apitest.DispatchRequest(t, world.Handler, http.MethodGet, "/api/v2/asks?ids="+id, nil, inside)
		apitest.RequireTaken(t, "ids="+id, answer, http.StatusOK)
		page := apitest.DecodeBody[askroutes.AskListV2](t, answer)
		page.AsOf = ""
		return page
	}
	if unread, none := alone(hidden), alone(missing); !reflect.DeepEqual(unread, none) {
		t.Errorf("ids= answers %+v for an ask that the caller may not read, and %+v for one that does not exist, want the same", unread, none)
	}
	most := "ids=" + strings.Repeat(first+",", 99) + first
	apitest.RequireTaken(t, "100 ids", apitest.DispatchRequest(t, world.Handler, http.MethodGet, "/api/v2/asks?"+most, nil, inside), http.StatusOK)
	apitest.RequireRefused(t, apitest.DispatchRequest(t, world.Handler, http.MethodGet, "/api/v2/asks?"+most+","+second, nil, inside), http.StatusBadRequest, "INVALID_INPUT", "ids")
}
