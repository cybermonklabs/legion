//go:build testhooks

package issuelists_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestThePlannedOrRatedFilterKeepsTheSameIssuesInTheDeliveryOrder(t *testing.T) {
	t.Parallel()
	f := seedPlansOfTwoProjects(t)
	for login, want := range map[string][]string{
		"alice":                  {f.crossed, f.ratedNatively, f.ratedByPlace, f.plannedInVault, f.planned},
		"bob":                    {f.crossed, f.planned},
		apitest.AccessRestricted: {f.crossed, f.planned},
	} {
		send := func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, login)
		}
		for _, form := range []string{"", "&limit=1", "&limit=2&include=plan_facts"} {
			got := apitest.FollowV2IssuePages(t, send, "/api/v2/issues?status=done&sort=delivery_rank&planned_or_rated=true"+form, len(want))
			if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
				t.Errorf("sort=delivery_rank%s lists %v to %s, want %v", form, got, login, want)
			}
		}
	}
}
