package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("access", accessTourSteps) }

// tourAccessAccount is the subject of the service-account token the tour's server lists in
// DISPATCH_ACCESS_ACCOUNTS (newRouteTour), the secrets broker's account that reads the access
// answers.
const tourAccessAccount = "system:serviceaccount:agent-secrets:broker"

// accessTourSteps are the route tour's steps of who may see a project and who changes that: a
// project's access record, read and written by alice, the tour's administrator (newRouteTour); the
// members, which alice lists and marks; and the secrets broker's access answers, which the tour's
// access account reads.
func accessTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(path map[string]string, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			values := map[string]string{"key": tour.project(t)}
			for name, value := range path {
				values[name] = value
			}
			return tourRequest{Path: values, Body: body, As: alice}
		}
	}
	const listed = "listed@example.com"
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			// Public: the route refuses a switch to private in this release, 409
			// PRIVATE_SWITCH_UNAVAILABLE (TestTheSwitchToPrivateIsNotYetAvailable holds that).
			Method: http.MethodPut, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, map[string]any{"visibility": model.ProjectPublic}), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			// A person the list does not name leaves it as it was.
			Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/members", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			// A full member marked full is answered as they are. The route refuses the kind restricted
			// in this release, 409 RESTRICTED_MEMBER_UNAVAILABLE (TestMakingARestrictedMemberIsNotYetAvailable
			// holds that).
			Method: http.MethodPut, Pattern: "/members/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				seedMember(t, tour.database, tour.served.deps, "member@example.com", "full", "")
				return tourRequest{Path: map[string]string{"email": "member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: alice}
			},
			Missing: []tourMissing{{Param: "email", Value: "nobody@example.com", Code: apicode.MemberNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/access/person", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"person": {listed}}, As: tourBearer(tour.serviceTokens.mintAs(t, tourAccessAccount))}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/membership", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)}, Query: url.Values{"person": {listed}},
					As: tourBearer(tour.serviceTokens.mintAs(t, tourAccessAccount)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					As:   tourBearer(tour.serviceTokens.mintAs(t, privacyTestStoreSubject)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key := tour.project(t)
				seedPrivacyPreparation(t, accessFixture{database: tour.database}, key, "preparing", 1)
				return tourRequest{
					Path: map[string]string{"key": key, "store": "archive"},
					Body: map[string]any{"revision": 1, "held": "held"},
					As:   tourBearer(tour.serviceTokens.mintAs(t, privacyTestStoreSubject)),
				}
			},
			Missing: []tourMissing{
				{Param: "key", Value: "NOPE", Code: apicode.PrivacyRevisionStale},
				{Param: "store", Value: "unlisted", Code: apicode.PrivacyStoreRequired},
			},
		},
	}
}
