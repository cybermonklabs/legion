//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnUploadBesideAHiddenFileTakesTheNextAddress: the conversation of a limited member's agent holds a colleague's
// file, which the member does not see. The member's upload under the same name becomes a file of its own at the next free
// address, which store.OwnerAllocatesArtifactAddress finds. While the member sees the colleague's file, an upload under
// its name is its next version.
func TestAnUploadBesideAHiddenFileTakesTheNextAddress(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	storetest.CompleteSessionHistory(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.MentionBob, "full", "")
	upload := func(login, name, words string) core.ArtifactUploadResponseForTest {
		t.Helper()
		response := apitest.MultipartRequest(t, rig.Handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts",
			map[string]string{"name": name}, name, "text/plain", []byte(words), login)
		apitest.RequireTaken(t, "upload "+name+" as "+login, response, http.StatusCreated)
		return apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, response)
	}
	seen := upload(apitest.BrokerTestPerson, "seen.txt", "The colleague's words.")
	if next := upload(apitest.MentionBob, "seen.txt", "The member's words."); next.Artifact.ID != seen.Artifact.ID || next.Version.Number != 2 {
		t.Fatalf("an upload under the name of a file that its writer sees = %s version %d, want version 2 of %s",
			next.Artifact.ID, next.Version.Number, seen.Artifact.ID)
	}

	hidden := upload(apitest.BrokerTestPerson, "notes.txt", "The colleague's words.")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.MentionBob, "restricted", apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "the member's own agent in their project", `
		insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, $3)
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true, person = excluded.person
	`, apitest.AgentSession, apitest.BrokerTestProject, apitest.MentionBob)
	apitest.SeedExec(t, rig.Database, "tie the agent to the member alone", `insert into session_owners (session_id, login) values ($1, $2)`, apitest.AgentSession, apitest.MentionBob)
	var role string
	var sees bool
	if err := rig.Served.Deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: apitest.MentionBob, Sees: []string{apitest.BrokerTestProject}}),
		`select current_user::text, exists (select from artifacts where id = $1)`, hidden.Artifact.ID).Scan(&role, &sees); err != nil {
		t.Fatalf("read whether the member sees the colleague's file: %v", err)
	}
	if role != store.RequestRole || sees {
		t.Fatalf("the limited member as %s sees the colleague's file: %t, want %s and false", role, sees, store.RequestRole)
	}

	own := upload(apitest.MentionBob, "notes.txt", "The member's words.")
	if own.Artifact.ID == hidden.Artifact.ID || own.Version.Number != 1 || own.Artifact.Slug != hidden.Artifact.Slug+"-2" {
		t.Errorf("the upload = %s at %s version %d, want a new file at %s-2", own.Artifact.ID, own.Artifact.Slug, own.Version.Number, hidden.Artifact.Slug)
	}
	if held := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where artifact_id = $1`, hidden.Artifact.ID); held != 1 {
		t.Errorf("the colleague's file has %d versions after the upload, want its one", held)
	}
}
