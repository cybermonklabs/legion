//go:build testhooks

package delivery_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestALimitedMemberNamesAMovedPostsPersonThroughItsComment: a person the base names on a message
// of a private project's issue is named on the moved post's comment too, the comment_id row the
// bridge writes, and a limited member of the project may assign that person. A person named only
// on a message's row, whose comment row is taken away here, stays unnamed: the names a limited
// member reads come from the comments, which hold every moved post. Production change that fails
// it: a reader of the named people that reads the messages table and the message_id rows beside
// the comments.
func TestALimitedMemberNamesAMovedPostsPersonThroughItsComment(t *testing.T) {
	t.Parallel()
	const carried = "moved-named@example.com"
	const uncarried = "message-only@example.com"
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	for _, person := range []string{apitest.AccessOwner, carried, uncarried} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "")
	issue := f.Project(t, "MVNP")
	for _, person := range []string{apitest.AccessRestricted, carried, uncarried} {
		apitest.NamedPersonStatus(t, "list "+person, f.Send(t, http.MethodPut, "/api/v2/projects/MVNP/access/persons/"+person, nil, apitest.AccessOwner), http.StatusOK)
	}
	f.MakePrivate(t, "MVNP")
	apitest.SeedExec(t, database, "the base's message naming a person, whose comment the bridge makes", `
		with post as (
		  insert into messages (issue_key, author, body)
		  values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'For the moved reader.') returning id
		)
		insert into item_person_mentions (message_id, login, writer)
		select id, $3, jsonb_build_object('kind', 'user', 'id', $2::text) from post`, issue, apitest.AccessOwner, carried)
	apitest.SeedExec(t, database, "the base's message naming a second person", `
		with post as (
		  insert into messages (issue_key, author, body)
		  values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'For no reader.') returning id
		)
		insert into item_person_mentions (message_id, login, writer)
		select id, $3, jsonb_build_object('kind', 'user', 'id', $2::text) from post`, issue, apitest.AccessOwner, uncarried)
	apitest.SeedExec(t, database, "leave that person on the message's row alone", `
		delete from item_person_mentions where comment_id is not null and login = $1`, uncarried)

	apitest.WantAccess(t, "the limited member assigns the person named on the moved post's comment", f.Send(t, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]string{"assignee": carried}, apitest.AccessRestricted), http.StatusOK, apicode.Code{})
	apitest.WantAccess(t, "the limited member assigns a person named on a message's row alone", f.Send(t, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]string{"assignee": uncarried}, apitest.AccessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
}
