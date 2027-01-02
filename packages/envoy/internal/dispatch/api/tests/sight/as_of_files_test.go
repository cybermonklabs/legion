//go:build testhooks

package sight_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

func TestAVersionNamesTheAuthorsThatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	sight := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Files: filestest.NewMemory()}), nil)
	apitest.SeedExec(t, sight.Rig.Database, "the agent that wrote it", `update artifact_versions set authors = jsonb_build_array($2::jsonb) where artifact_id = $1::uuid`,
		sight.Seen.Document, fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, sight.HiddenSession, apitest.SightHidden))
	version := "/api/v2/artifacts/" + sight.Seen.Document + "/versions/1"
	for when, target := range map[string]string{"now": version, "at a past time": testserver.WithAsOfValue(t, version, time.Now().UTC().Format(time.RFC3339Nano))} {
		for login, sees := range map[string]bool{apitest.SightControl: true, apitest.SightOutsider: false, apitest.SightRestricted: false} {
			answer := sight.Rig.Serve(apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login))
			apitest.RequireTaken(t, login+" reads the version "+when, answer, http.StatusOK)
			if strings.Contains(answer.Body.String(), sight.HiddenSession) != sees {
				t.Errorf("%s reads the version's author %s: %t, want %t: %s", login, when, !sees, sees, answer.Body)
			}
		}
	}
}

func TestAConversationsFileAtAPastTimeIsReadByWhoMaySeeItNow(t *testing.T) {
	t.Parallel()
	const session, unknown, name, limited = "session-with-a-file", "session-with-no-file", "map.png", "carol@example.com"
	c := newArtifactAccess(t)
	c.seed("the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	c.seed("the project that it works in", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, firstProject)
	c.seed("a limited member", `insert into people (email, member_kind) values ($1, 'restricted')`, limited)
	uploaded := apitest.MultipartRequest(t, c.writer, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": name}, name, "image/png", apitest.PngBytes("pixels"), "alice")
	apitest.RequireTaken(t, "upload the file", uploaded, http.StatusCreated)
	file := apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded).Artifact
	present := func() asof.Cut {
		cut := apitest.DatabaseCut(t, c.database)
		apitest.AwaitDatabasePast(t, c.database, cut.Time())
		return cut
	}
	before := present()
	c.makePrivate(firstProject)
	for when, cut := range map[string]asof.Cut{"before the change": before, "after the change": present()} {
		read := func(login, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, c.reader, http.MethodGet, testserver.WithAsOf(t, path, cut), nil, login)
		}
		files := func(session string) string { return "/api/v2/agents/" + session + "/artifacts" }
		bySlug, version := "?slug="+file.Slug, "/versions/1"
		for _, path := range []string{files(session) + bySlug, "/api/v2/artifacts/" + file.ID + version} {
			apitest.RequireTaken(t, "alice reads "+path+" "+when, read("alice", path), http.StatusOK)
		}
		if listed := read("alice", files(session)+bySlug); !strings.Contains(listed.Body.String(), file.ID) {
			t.Errorf("alice reads no file in the list %s: %s", when, listed.Body)
		}
		none, missing, whole := read("bob", files(unknown)+bySlug), read("bob", "/api/v2/artifacts/"+apitest.MissingDocument+version), read("bob", files(unknown))
		apitest.RequireTaken(t, "the list of no file "+when, none, http.StatusOK)
		apitest.RequireRefused(t, missing, http.StatusNotFound, "ARTIFACT_NOT_FOUND")
		apitest.RequireRefused(t, whole, http.StatusBadRequest, "AS_OF_NOT_SERVED")
		c.requireSame("the list by slug "+when, read("bob", files(session)+bySlug), none)
		c.requireSame("the version "+when, read("bob", "/api/v2/artifacts/"+file.ID+version), missing)
		c.requireSame("the whole list "+when, read("bob", files(session)), whole)
		for _, session := range []string{session, unknown} {
			apitest.RequireRefused(t, read(limited, files(session)+bySlug), http.StatusForbidden, "RESTRICTED_MEMBER")
		}
	}
}
