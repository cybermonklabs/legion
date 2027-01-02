//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheListOfAsksGoesOnBehindTheLastActivity reads asks by next, one to a page, while a thread gets a reply
// behind the first page. The newest first leaves the moved ask out, and a new first page has it. The longest
// ago first gives it a second time. A document's asks have the order too, and a request that the order does not
// fit is refused by the name of its parameter.
func TestTheListOfAsksGoesOnBehindTheLastActivity(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	threads, asker, alice := newAskThreads(t, handler), apitest.OutsideSession("session-asks-threads"), apitest.OutsidePerson("alice")
	first, second, third := threads.open(t, asker, "The first?"), threads.open(t, asker, "The second?"), threads.open(t, asker, "The third?")
	walk := func(sort string, behindTheFirst func()) []string {
		t.Helper()
		ids, target := []string{}, "/api/v2/asks?issue="+threads.issue+"&limit=1&sort="+sort
		for {
			page := apitest.OutsideRead[askroutes.AskListV2](t, handler, target)
			for _, ask := range page.Items {
				ids = append(ids, ask.ID)
			}
			if page.Next == nil {
				return ids
			}
			if target = *page.Next.Address; len(ids) == 1 {
				behindTheFirst()
			}
		}
	}
	for _, step := range []struct {
		sort, replied string
		want          []string
	}{
		{"-last_activity_at", first, []string{third, second}},
		{"-last_activity_at", "", []string{first, third, second}},
		{"last_activity_at", second, []string{second, third, first, second}},
	} {
		if walked := walk(step.sort, func() {
			if step.replied != "" {
				threads.reply(t, alice, step.replied, "Written between two pages.")
			}
		}); !slices.Equal(walked, step.want) {
			t.Errorf("sort=%s with a reply to %q behind the first page gives %v, want %v", step.sort, step.replied, walked, step.want)
		}
	}

	document := testserver.CreateProjectDocument(t, handler, "THREADS", "plan.md", "# Plan\n").ID
	asked := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks",
		map[string]any{"question": "Which colour?", "asked_of": "alice"}, "alice")).ID
	for query, want := range map[string][]string{"": {asked}, "&author=alice": {asked}, "&author=bob": {}} {
		page := apitest.OutsideRead[askroutes.AskListV2](t, handler, "/api/v2/asks?artifact="+document+"&sort=last_activity_at"+query)
		if len(page.Items) != len(want) || page.Total != len(want) || len(want) == 1 && (page.Items[0].ID != asked || page.Items[0].LastActivityAt == "") {
			t.Errorf("artifact= by the last activity with %q lists %+v of %d, want %v, each with its time", query, page.Items, page.Total, want)
		}
	}

	issue := "issue=" + threads.issue
	for query, named := range map[string]string{
		"sort=last_activity_at": "sort", "project=THREADS&sort=-last_activity_at": "sort", "ids=" + first + "&sort=last_activity_at": "sort",
		"author=alice": "author", issue + "&author=alice": "author", issue + "&sort=-created_at&author=alice": "author", issue + "&sort=last_activity_at&author=": "author",
	} {
		t.Run(query, func(t *testing.T) {
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?"+query, nil, "alice"), http.StatusBadRequest, "INVALID_INPUT", named)
		})
	}
}
