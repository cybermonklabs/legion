//go:build testhooks

package projects_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func newPeopleFixture(t *testing.T) testserver.AccessFixture {
	t.Helper()
	return testserver.NewAccessFixture(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
}

// Each write answers the project's access as it then stands, and its event names who wrote. The administrator is on no
// list of the private project.
func TestAPersonIsAddedToAProjectAndTakenOff(t *testing.T) {
	t.Parallel()
	f := newPeopleFixture(t)
	for _, key := range []string{"OPEN", "HIDDEN"} {
		f.Project(t, key)
	}
	f.MakePrivate(t, "HIDDEN")
	for _, key := range []string{"OPEN", "HIDDEN"} {
		t.Run(key, func(t *testing.T) {
			before := f.AccessChangers(t, key)
			for _, write := range []struct {
				what, method, login string
				listed              bool
				changers            []string
			}{
				{"the owner adds the person", http.MethodPut, apitest.AccessOwner, true, []string{apitest.AccessOwner}},
				{"the administrator adds the person again", http.MethodPut, apitest.AccessAdmin, true, []string{apitest.AccessOwner}},
				{"the administrator takes the person off", http.MethodDelete, apitest.AccessAdmin, false,
					[]string{apitest.AccessOwner, apitest.AccessAdmin}},
				{"the owner takes the person off again", http.MethodDelete, apitest.AccessOwner, false,
					[]string{apitest.AccessOwner, apitest.AccessAdmin, apitest.AccessOwner}},
			} {
				answer := f.Send(t, write.method, "/api/v2/projects/"+key+"/people/"+apitest.AccessRestricted, nil, write.login)
				apitest.WantAccess(t, write.what, answer, http.StatusOK, apicode.Code{})
				written := apitest.DecodeBody[model.ProjectAccess](t, answer)
				held := apitest.DecodeBody[model.ProjectAccess](t, f.Send(t, http.MethodGet, "/api/v2/projects/"+key+"/access", nil, apitest.AccessOwner))
				if written.Project != key || written.Owner != apitest.AccessOwner || written.Visibility != held.Visibility || !slices.Equal(written.People, held.People) {
					t.Errorf("%s: the answer is %+v, and the project's access is %+v", write.what, written, held)
				}
				if slices.Contains(held.People, apitest.AccessRestricted) != write.listed {
					t.Errorf("%s: the list is %q, want the person on it: %v", write.what, held.People, write.listed)
				}
				if changers := f.AccessChangers(t, key)[len(before):]; !slices.Equal(changers, write.changers) {
					t.Errorf("%s: the changes since the start are by %q, want %q", write.what, changers, write.changers)
				}
			}
		})
	}
}

func TestAnEqualPutOfAPersonOfAProjectWritesNothing(t *testing.T) {
	t.Parallel()
	f := newPeopleFixture(t)
	f.Project(t, "LISTED")
	const path = "/projects/LISTED/people/" + apitest.AccessFull
	apitest.WantAccess(t, "the owner adds the full member", f.Send(t, http.MethodPut, "/api/v2"+path, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	requireEqualPutWritesNothing(t, f, "LISTED", path, nil)
}

// A refused write of a person is refused alike at this address and under access/persons, and changes nothing.
func TestTheWritesOfAPersonAreRefusedAsUnderAccess(t *testing.T) {
	t.Parallel()
	f := newPeopleFixture(t)
	for _, key := range []string{"OPEN", "HIDDEN", "FULL"} {
		f.Project(t, key)
	}
	f.MakePrivate(t, "HIDDEN")
	apitest.SeedExec(t, f.Database, "list as many people on FULL as a list holds", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select 'FULL', 'person', 'person-' || n || '@example.com', '{"kind":"user","id":"`+apitest.AccessOwner+`"}'
		from generate_series(1, $1 - (select count(*) from project_access where project_key = 'FULL')) n
	`, access.MaxPrincipals)
	both := []string{http.MethodPut, http.MethodDelete}
	for _, refused := range []struct {
		what, project, person, login string
		methods                      []string
		status                       int
		code                         apicode.Code
	}{
		{"a full member who does not own it", "OPEN", "other@example.com", apitest.AccessFull, both, http.StatusForbidden, apicode.ProjectOwnerRequired},
		{"a full member, for an email that names nobody", "OPEN", "nobody", apitest.AccessFull, both, http.StatusForbidden, apicode.ProjectOwnerRequired},
		{"the owner, for an email that names nobody", "OPEN", "nobody", apitest.AccessOwner, both, http.StatusBadRequest, apicode.InvalidInput},
		{"a full member who cannot see it", "HIDDEN", "other@example.com", apitest.AccessFull, both, http.StatusNotFound, apicode.ProjectNotFound},
		{"the owner, for a project that does not exist", "NOPE", "other@example.com", apitest.AccessOwner, both, http.StatusNotFound, apicode.ProjectNotFound},
		{"the owner, for one person more than a list holds", "FULL", "other@example.com", apitest.AccessOwner, []string{http.MethodPut}, http.StatusConflict, apicode.AccessListFull},
	} {
		for _, method := range refused.methods {
			what := method + " by " + refused.what
			stored := storedAccess(t, f, refused.project)
			under := f.Send(t, method, "/api/v2/projects/"+refused.project+"/access/persons/"+refused.person, nil, refused.login)
			answer := f.Send(t, method, "/api/v2/projects/"+refused.project+"/people/"+refused.person, nil, refused.login)
			apitest.WantAccess(t, what, answer, refused.status, refused.code)
			if refused.code == apicode.InvalidInput {
				apitest.WantAccess(t, what+", under access", under, refused.status, apicode.ProjectAccessInput)
			} else if answer.Code != under.Code || answer.Body.String() != under.Body.String() {
				t.Errorf("%s: %d %s, and under access %d %s", what, answer.Code, answer.Body, under.Code, under.Body)
			}
			if after := storedAccess(t, f, refused.project); after != stored {
				t.Errorf("%s: it leaves\n%s\nwant what stood before it\n%s", what, after, stored)
			}
		}
	}
}
