package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("access", accessTourSteps) }

func accessTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := tourMissing{Param: "key", Value: "NO-ACCESS-PROJECT", Code: apicode.ProjectNotFound}
	groupMissing := tourMissing{Param: "name", Value: "missing-access-group", Code: apicode.GroupNotFound}
	project := func(t *testing.T, tour *routeTour) tourRequest {
		return tourRequest{Path: map[string]string{"key": tour.project(t)}, As: alice}
	}
	projectPerson := func(t *testing.T, tour *routeTour) tourRequest {
		request := project(t, tour)
		request.Path["email"] = "member@example.com"
		return request
	}
	personRemoval := func(t *testing.T, tour *routeTour) tourRequest {
		request := projectPerson(t, tour)
		tourAccessSetup(t, tour, http.MethodPut, fmt.Sprintf("/api/v1/projects/%s/access/people/%s", request.Path["key"], request.Path["email"]), nil)
		return request
	}
	projectGroup := func(t *testing.T, tour *routeTour) tourRequest {
		request := project(t, tour)
		request.Path["name"] = tourAccessGroup(t, tour)
		return request
	}
	groupRemoval := func(t *testing.T, tour *routeTour) tourRequest {
		request := projectGroup(t, tour)
		tourAccessSetup(t, tour, http.MethodPut, fmt.Sprintf("/api/v1/projects/%s/access/groups/%s", request.Path["key"], request.Path["name"]), nil)
		return request
	}
	service := func(_ *testing.T, tour *routeTour) tourRequest {
		return tourRequest{As: tourBearer(tour.accessToken), Query: url.Values{"person": {"alice"}}}
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/access-groups", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} }},
		{Method: http.MethodPut, Pattern: "/access-groups/{name}", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{As: alice, Path: map[string]string{"name": uuid.NewString()}, Body: map[string]any{"members": []string{}}}
			}},
		{Method: http.MethodDelete, Pattern: "/access-groups/{name}", Status: http.StatusNoContent, Missing: []tourMissing{groupMissing},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{As: alice, Path: map[string]string{"name": tourAccessGroup(t, tour)}}
			}},
		{Method: http.MethodGet, Pattern: "/access/person", Status: http.StatusOK, Setup: service},
		{Method: http.MethodGet, Pattern: "/access-answers/{key}", Status: http.StatusOK, Missing: []tourMissing{projectMissing},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := service(t, tour)
				request.Path = map[string]string{"key": tour.project(t)}
				return request
			}},
		{Method: http.MethodGet, Pattern: "/members", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} }},
		{Method: http.MethodPut, Pattern: "/members/{email}", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{As: alice, Path: map[string]string{"email": uuid.NewString() + "@example.com"}, Body: map[string]any{"member_kind": "limited"}}
			}},
		{Method: http.MethodDelete, Pattern: "/members/{email}", Status: http.StatusNoContent,
			Missing: []tourMissing{{Param: "email", Value: "never-registered@example.com", Code: apicode.MemberNotRegistered}},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				email := uuid.NewString() + "@example.com"
				tourAccessSetup(t, tour, http.MethodPut, "/api/v1/members/"+email, map[string]any{"member_kind": "limited"})
				return tourRequest{As: alice, Path: map[string]string{"email": email}}
			}},
		{Method: http.MethodPost, Pattern: "/members/{email}/passkey-link", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{As: alice, Path: map[string]string{"email": accessTourRegistered(t, tour)}}
			}},
		{Method: http.MethodDelete, Pattern: "/members/{email}/passkeys", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{As: alice, Path: map[string]string{"email": accessTourRegistered(t, tour)}}
			}},
		{Method: http.MethodGet, Pattern: "/projects/{key}/access", Status: http.StatusOK, Setup: project, Missing: []tourMissing{projectMissing}},
		{Method: http.MethodPut, Pattern: "/projects/{key}/access", Status: http.StatusOK, Missing: []tourMissing{projectMissing},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := project(t, tour)
				request.Body = map[string]any{"visibility": "public"}
				return request
			}},
		{Method: http.MethodPut, Pattern: "/projects/{key}/access/groups/{name}", Status: http.StatusOK, Setup: projectGroup, Missing: []tourMissing{projectMissing, groupMissing}},
		{Method: http.MethodDelete, Pattern: "/projects/{key}/access/groups/{name}", Status: http.StatusOK, Setup: groupRemoval, Missing: []tourMissing{projectMissing}},
		{Method: http.MethodPut, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK, Setup: projectPerson, Missing: []tourMissing{projectMissing}},
		{Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK, Setup: personRemoval, Missing: []tourMissing{projectMissing}},
		{Method: http.MethodGet, Pattern: "/projects/{key}/access/tokens", Status: http.StatusOK, Setup: project, Missing: []tourMissing{projectMissing}},
		{Method: http.MethodDelete, Pattern: "/projects/{key}/access/tokens/{id}", Status: http.StatusNoContent,
			Missing: []tourMissing{projectMissing, {Param: "id", Value: "00000000-0000-4000-8000-000000000001", Code: apicode.ProjectTokenNotFound}},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := project(t, tour)
				mint := tourAccessSetup(t, tour, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
					"name": "tour project token", "projects": []string{request.Path["key"]},
				})
				request.Path["id"] = decodeBody[createAgentTokenResponse](t, mint).ID
				return request
			}},
	}
}

func tourAccessGroup(t *testing.T, tour *routeTour) string {
	t.Helper()
	name := uuid.NewString()
	tourAccessSetup(t, tour, http.MethodPut, "/api/v1/access-groups/"+name, map[string]any{"members": []string{}})
	return name
}

func tourAccessSetup(t *testing.T, tour *routeTour, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, tour.handler, method, path, body, "alice")
	if response.Code >= 300 {
		t.Fatalf("seed access tour: %s %s answered %d %s", method, path, response.Code, response.Body.String())
	}
	return response
}

func accessTourOtherPerson(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.As = tourPerson("bob")
	return request
}

func accessTourPersonalToken(_ *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request.As = tourBearer(tour.personToken)
	return request
}

func accessTourLimited(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	email := uuid.NewString() + "@example.com"
	seedPeople(t, tour.database, email)
	tourAccessSetup(t, tour, http.MethodPut, "/api/v1/members/"+email, map[string]any{"member_kind": "limited"})
	request.As = tourPerson(email)
	return request
}

// accessTourRegistered is an address outside any Workspace that an administrator registered, which
// invites it: an email a passkey link may be made for.
func accessTourRegistered(t *testing.T, tour *routeTour) string {
	t.Helper()
	email := uuid.NewString() + "@outside.example"
	tourAccessSetup(t, tour, http.MethodPut, "/api/v1/members/"+email, map[string]any{"member_kind": "limited"})
	return email
}

// passkeyLinkNotInvited is the code a passkey link for an email nothing invites is refused with,
// found in apicode's declared list by its /api/v2 name: the zero Code while the list declares none.
var passkeyLinkNotInvited = declaredV2Code("PASSKEY_LINK_NOT_INVITED")

// declaredV2Code is the code apicode declares under the /api/v2 name name, or the zero Code.
func declaredV2Code(name string) apicode.Code {
	for _, code := range apicode.All() {
		if code.Name() == name {
			return code
		}
	}
	return apicode.Code{}
}

// accessTourUninvited is a tourRefusal's change that names in the path an address nothing invites.
func accessTourUninvited(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	if passkeyLinkNotInvited.IsZero() {
		t.Fatal("apicode declares no /api/v2 code PASSKEY_LINK_NOT_INVITED, the refusal of a passkey link for an email nothing invites")
	}
	return refusalPath("email", uuid.NewString()+"@outside.example")(t, tour, request)
}

func accessTourLimitedAssignee(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	limited := accessTourLimited(t, tour, request)
	return refusalBody("default_assignee", limited.As.Login)(t, tour, request)
}

func accessTourMemberOwner(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	email := uuid.NewString() + "@example.com"
	seedPeople(t, tour.database, email)
	key := tour.project(t)
	tourAccessSetup(t, tour, http.MethodPatch, "/api/v1/projects/"+key+"/access", map[string]any{"owner": email})
	return refusalPath("email", email)(t, tour, request)
}

// accessTourRegisteredOwner is a tourRefusal's change that names in the path a person an
// administrator registered, whom no sign-in stamped, and who owns a project: a removal of the
// registration would delete the row of a project's owner. The owner is written by SQL, as an older
// build's create leaves one (projects_owner_from_default gives a project its default assignee,
// whoever it names), since a write of this build gives a project only to a person who signed in.
func accessTourRegisteredOwner(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	email := uuid.NewString() + "@example.com"
	tourAccessSetup(t, tour, http.MethodPut, "/api/v1/members/"+email, map[string]any{"member_kind": "full"})
	if _, err := tour.database.Pool.Exec(t.Context(), `update projects set owner = $1 where key = $2`, email, tour.project(t)); err != nil {
		t.Fatal(err)
	}
	return refusalPath("email", email)(t, tour, request)
}

func accessTourTooManyMembers(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	members := make([]string, access.MaxGroupMembers+1)
	for i := range members {
		members[i] = fmt.Sprintf("member-%d@example.com", i)
	}
	return refusalBody("members", members)(t, tour, request)
}

func accessTourDisallowedGroupOwner(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	request = refusalPath("name", tourAccessGroup(t, tour))(t, tour, request)
	return refusalBody("owner", "unregistered@example.com")(t, tour, request)
}

func accessTourFullProjectList(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	if _, err := tour.database.Pool.Exec(t.Context(), `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select $1, 'person', 'member-' || n || '@example.com', '{"kind":"user","id":"alice"}'
		from generate_series(1, $2::int) n
	`, request.Path["key"], access.MaxPrincipals); err != nil {
		t.Fatal(err)
	}
	return request
}

func accessTourOtherGroupOwner(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	request = refusalPath("name", tourAccessGroup(t, tour))(t, tour, request)
	return accessTourOtherPerson(t, tour, request)
}
