//go:build testhooks

package delivery_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestALimitedMemberNamesAMovedPostsPersonThroughItsComment: a person named on a moved post of a
// private project's issue is one a limited member of the project may assign, and a listed person
// whom no post names is not. Production change that fails it: a reader of the named people that
// leaves out the comments that moved.
func TestALimitedMemberNamesAMovedPostsPersonThroughItsComment(t *testing.T) {
	t.Parallel()
	const named = "moved-named@example.com"
	const unnamed = "named-nowhere@example.com"
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	for _, person := range []string{apitest.AccessOwner, named, unnamed} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "")
	issue := f.Project(t, "MVNP")
	for _, person := range []string{apitest.AccessRestricted, named, unnamed} {
		apitest.NamedPersonStatus(t, "list "+person, f.Send(t, http.MethodPut, "/api/v2/projects/MVNP/access/persons/"+person, nil, apitest.AccessOwner), http.StatusOK)
	}
	f.MakePrivate(t, "MVNP")
	apitest.SeedExec(t, database, "the moved post naming a person", `
		with post as (
		  insert into comments (issue_key, author, body, moved)
		  values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'For the moved reader.', true) returning id
		)
		insert into item_person_mentions (comment_id, login, writer)
		select id, $3, jsonb_build_object('kind', 'user', 'id', $2::text) from post`, issue, apitest.AccessOwner, named)

	apitest.WantAccess(t, "the limited member assigns the person named on the moved post's comment", f.Send(t, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]string{"assignee": named}, apitest.AccessRestricted), http.StatusOK, apicode.Code{})
	apitest.WantAccess(t, "the limited member assigns a person whom no post names", f.Send(t, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]string{"assignee": unnamed}, apitest.AccessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
}
