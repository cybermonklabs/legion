//go:build testhooks

package sight_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// TestAProjectsDaemonReadsWhoOfItsHiddenProjectWroteAVersion: a token bound to a private project may
// stand for a person who does not see that project. The daemon's own still reads which agent of the
// project wrote a version of a public document; an agent's token that only names the project does not,
// and the person does not.
func TestAProjectsDaemonReadsWhoOfItsHiddenProjectWroteAVersion(t *testing.T) {
	t.Parallel()
	sight := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Files: filestest.NewMemory()}), nil)
	picture := apitest.UploadImage(t, sight.Rig.Handler, sight.Seen.Issue, "map.png", "pixels").Artifact.ID
	apitest.SeedExec(t, sight.Rig.Database, "the versions that an agent of the hidden project wrote",
		`update artifact_versions set authors = jsonb_build_array($3::jsonb) where artifact_id in ($1::uuid, $2::uuid)`, sight.Seen.Document, picture,
		fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, sight.HiddenSession, apitest.SightHidden))

	caller := testserver.NewBrokerCaller(t)
	daemon, agent := testserver.LiveDaemonTokenOf(caller.Jkt, apitest.SightHidden), apitest.LiveNamedToken(caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{apitest.SightHidden}
	const daemonToken, agentToken = "the-daemon-of-the-hidden-project", "an-outsiders-agent-that-names-it"
	sight.Rig.Broker.Says(daemonToken, daemon)
	sight.Rig.Broker.Says(agentToken, agent)
	past := "as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	document, file := "/api/v2/artifacts/"+sight.Seen.Document, "/api/v2/artifacts/"+picture
	for _, read := range []struct{ name, target string }{
		{"document versions", document + "/versions"},
		{"document version=1", document + "?version=1"},
		{"document version=1 in the past", document + "?version=1&include=text,blocks&" + past},
		{"document versions/1", document + "/versions/1"},
		{"document versions/1 in the past", document + "/versions/1?include=blocks&" + past},
		{"picture version=1", file + "?version=1"},
		{"picture version=1 in the past", file + "?version=1&" + past},
	} {
		for _, reader := range []struct {
			token string
			sees  bool
		}{{daemonToken, true}, {agentToken, false}, {"", false}} {
			request := apitest.NewDispatchRequest(t, http.MethodGet, read.target, nil, apitest.SightOutsider)
			if reader.token != "" {
				request = caller.Presenting(t, http.MethodGet, read.target, reader.token, nil)
			}
			answer := sight.Rig.Serve(request)
			apitest.RequireTaken(t, read.name+" with "+reader.token, answer, http.StatusOK)
			if body := answer.Body.String(); strings.Contains(body, sight.HiddenSession) != reader.sees {
				t.Errorf("%s with the token %q names the version's author: %t, want %t: %.600s", read.name, reader.token, !reader.sees, reader.sees, body)
			}
		}
	}
}
