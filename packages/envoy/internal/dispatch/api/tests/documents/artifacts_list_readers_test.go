//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func (world artifactListAccess) listedFor(t *testing.T, login, query string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, world.reader, http.MethodGet, "/api/v2/artifacts?"+query, nil, login)
}

// The file of a conversation that its reader does not see answers as a file that nobody stored: by the
// conversation and by its id, now and at a past time. What the list does not serve at a past time it refuses
// alike for that conversation and for one that does not exist.
func TestAConversationsFileIsListedForThoseWhoSeeTheConversation(t *testing.T) {
	t.Parallel()
	const unknown, limited, file = "7c2d90b1-a3e5-4f0e-9d3b-0c51a1f5b6d2", "dave@example.com", "&slug=log-txt"
	world := newArtifactListAccess(t, "no statement")
	held, absent := world.upload(t, "agents/"+artifactsSession, "log.txt", "text/plain", "log"), uuid.NewString()
	testserver.SeedMember(t, world.database, world.deps, limited, "restricted", "")
	testserver.MakeProjectPrivate(t, world.database, world.deps, accessProject)
	past := "&as_of=" + databaseTime(t, world.database)

	for hidden, missing := range map[string]string{
		"agent=" + artifactsSession + file:        "agent=" + unknown + file,
		"agent=" + artifactsSession + file + past: "agent=" + unknown + file + past,
		"ids=" + held:        "ids=" + absent,
		"ids=" + held + past: "ids=" + absent + past,
	} {
		bob, nothing := world.listedFor(t, "bob", hidden), world.listedFor(t, "bob", missing)
		if listed := apitest.DecodeBody[artifactsListed](t, bob); bob.Code != http.StatusOK || listed.Total != 0 || len(listed.Items) != 0 || bob.Body.String() != nothing.Body.String() {
			t.Errorf("%s: Bob is answered %d %s, want the empty page of %s: %d %s", hidden, bob.Code, bob.Body, missing, nothing.Code, nothing.Body)
		}
		owner := world.listedFor(t, "alice", hidden)
		if listed := apitest.DecodeBody[artifactsListed](t, owner); owner.Code != http.StatusOK || listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].ID != held {
			t.Errorf("%s: the project's owner is answered %d %s, want the file", hidden, owner.Code, owner.Body)
		}
	}
	apitest.RequireRefused(t, world.listedFor(t, limited, "agent="+artifactsSession+file+past), http.StatusForbidden, "RESTRICTED_MEMBER")

	whole, nothing := world.listedFor(t, "bob", "agent="+artifactsSession+past), world.listedFor(t, "bob", "agent="+unknown+past)
	apitest.RequireRefused(t, whole, http.StatusBadRequest, "AS_OF_NOT_SERVED")
	if whole.Code != nothing.Code || whole.Body.String() != nothing.Body.String() {
		t.Errorf("the whole conversation at a past time: answered %d %s, want what one that does not exist answers: %d %s", whole.Code, whole.Body, nothing.Code, nothing.Body)
	}
}

// An agent of a private project made two documents of a public one and deleted one of them. The list names it
// to a reader who sees its project, and to no other.
func TestAListedRowNamesTheAuthorsThatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	const public, agent = "OPEN", "session-of-the-private-project"
	world := newArtifactListAccess(t, "no statement")
	apitest.CreateTestProject(t, world.writer, public)
	stands := world.upload(t, "projects/"+public, "stands.md", "text/markdown", "# Stands\n")
	gone := world.upload(t, "projects/"+public, "gone.md", "text/markdown", "# Gone\n")
	testserver.AwaitSettledDocuments(t, world.database)
	apitest.MarkDeleted(t, world.database, gone, 1)
	actor := fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, agent, accessProject)
	apitest.SeedExec(t, world.database, "the agent that made both", `update artifacts set created_by = $2::jsonb where id = any($1::uuid[])`, []string{stands, gone}, actor)
	apitest.SeedExec(t, world.database, "the agent that deleted one", `
		with event as (update events set actor = $2::jsonb where type = 'artifact.removed' and payload->'artifact'->>'id' = ($1::uuid)::text)
		update artifact_deletions set deleted_by = $2::jsonb where artifact_id = $1::uuid`, gone, actor)
	testserver.MakeProjectPrivate(t, world.database, world.deps, accessProject)

	past := "&as_of=" + databaseTime(t, world.database)
	for _, owner := range []string{"project=" + public, "ids=" + stands + "," + gone} {
		for _, query := range []string{owner + "&include_deleted=true", owner + "&include_deleted=true" + past} {
			for login, names := range map[string]int{"bob": 0, "alice": 3} {
				answer := world.listedFor(t, login, query)
				listed := apitest.DecodeBody[artifactsListed](t, answer)
				if answer.Code != http.StatusOK || listed.Total != 2 || len(listed.Items) != 2 || strings.Count(answer.Body.String(), agent) != names {
					t.Errorf("%s: %s is answered %d %s, want both rows, which name the agent %d times", query, login, answer.Code, answer.Body, names)
				}
			}
		}
	}
}
