//go:build testhooks

package access_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestNoReferenceReadNamesAnAgentThatItsReaderMayNotSee: an issue, a comment and two documents, one of them deleted, cite
// an issue in the open, and one agent made and changed each of them. Every read of these links names the agent to each
// reader while everything is public. Once the agent's project is private, only a reader of that project gets the name.
//
// Control: answer the stored actors.
func TestNoReferenceReadNamesAnAgentThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const inside, outside, limited = apitest.BrokerTestPerson, "bob", "carol"
	rig := newAgentAuthorRig(t)
	apitest.PlaceSession(t, rig.Database, agentOfHidden, apitest.PrivateTestProject, inside)
	cited := "dispatch://" + rig.issue
	author := `{"kind":"session","id":"` + agentOfHidden + `"}`

	citing := rig.Issue(t, apitest.BrokerTestProject, "Cites the other", nil)
	comment := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+citing+"/comments",
		map[string]any{"body": "See " + cited + " first."}))
	document := func(name string) string {
		t.Helper()
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/projects/"+apitest.BrokerTestProject+"/artifacts",
			map[string]any{"name": name, "content": "# Notes\n\nThis rests on " + cited + ".\n"})
		apitest.RequireTaken(t, "write "+name, response, http.StatusCreated)
		return apitest.DecodeBody[struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}](t, response).Artifact.ID
	}
	standing, deleted := document("standing.md"), document("deleted.md")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	for what, write := range map[string]struct {
		statement string
		args      []any
	}{
		"filed the issue":   {`update issues set created_by = $2::jsonb where key = $1`, []any{citing, author}},
		"wrote the comment": {`update comments set author = $2::jsonb where id = $1::uuid`, []any{comment, author}},
		"made the documents": {`update artifacts set created_by = $3::jsonb where id in ($1::uuid, $2::uuid)`,
			[]any{standing, deleted, author}},
		"changed the documents": {`update artifact_versions set authors = jsonb_build_array($3::jsonb) where artifact_id in ($1::uuid, $2::uuid)`,
			[]any{standing, deleted, author}},
		"deleted a document": {`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), $2::jsonb, 1)`, []any{deleted, author}},
	} {
		apitest.SeedExec(t, rig.Database, "the agent "+what, write.statement, write.args...)
	}

	to, own := url.QueryEscape(cited), url.QueryEscape("dispatch://"+citing+"/comment/"+comment)
	paths := []string{
		"/api/v1/references?to=" + to,
		"/api/v2/references?to=" + to,
		"/api/v1/references?from=" + own,
		"/api/v2/references?from=" + own,
		"/api/v1/issues/" + rig.issue + "/references",
		"/api/v2/issues/" + rig.issue + "/references?relation=linked_from",
		"/api/v1/reference-targets?ref=" + own,
		"/api/v2/reference-targets?ref=" + own,
	}
	for _, surface := range []string{"header", "details"} {
		query := apitest.ReferenceRowsQuery(cited, surface).Encode()
		paths = append(paths, "/api/v1/reference-rows?"+query, "/api/v2/reference-rows?"+query)
	}
	read := func(when, login, path string, names bool) {
		t.Helper()
		response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login})
		if response.Code != http.StatusOK {
			t.Errorf("%s, GET %s as %s is %d %s, want 200", when, path, login, response.Code, response.Body)
			return
		}
		if got := strings.Contains(response.Body.String(), agentOfHidden); got != names {
			t.Errorf("%s, GET %s as %s names the agent: %t, want %t: %s", when, path, login, got, names, response.Body)
		}
	}
	for _, path := range paths {
		for _, login := range []string{inside, outside, limited} {
			read("while everything is public", login, path, true)
		}
	}
	rig.MakePrivate(t)
	for _, path := range paths {
		read("once the project is private", inside, path, true)
		for _, login := range []string{outside, limited} {
			read("once the project is private", login, path, false)
		}
	}
}
