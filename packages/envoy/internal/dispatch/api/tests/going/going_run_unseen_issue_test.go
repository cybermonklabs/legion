//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

// TestARunStartsFromThePageOfAnIssueThatItsCallerCannotRead starts a command bar run for each kind of caller. The server
// records the issue that a page names without looking it up, so a hidden issue and a missing one give one answer.
func TestARunStartsFromThePageOfAnIssueThatItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden from most callers", nil)
	rig.MakePrivate(t)
	const outsider, limited = "full-member@example.com", "limited-member@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)

	for _, caller := range []struct{ name, login string }{
		{"a person who sees every project", apitest.BrokerTestPerson},
		{"a full member outside the project", outsider},
		{"a limited member", limited},
	} {
		t.Run(caller.name, func(t *testing.T) {
			send := func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), caller.login))
			}
			answers := func(issue string) string {
				t.Helper()
				started := send(http.MethodPost, apitest.CommandBarRuns, map[string]any{
					"words": "Which way now?", "context": map[string]string{"path": "/issues/" + issue, "issue": issue},
				})
				apitest.RequireTaken(t, "start a run from the page of "+issue, started, http.StatusCreated)
				run := apitest.DecodeBody[goingrun.Run](t, started)
				read := send(http.MethodGet, apitest.CommandBarRuns+"/"+run.ID, nil)
				apitest.RequireTaken(t, "read the run from the page of "+issue, read, http.StatusOK)
				created, err := json.Marshal(run.CreatedAt)
				if err != nil {
					t.Fatal(err)
				}
				return strings.NewReplacer(run.ID, "<run>", string(created), `"<time>"`).Replace(started.Body.String() + read.Body.String())
			}
			if unseen, missing := answers(hidden), answers(apitest.MissingIssue); unseen != missing {
				t.Errorf("a run from the page of the private issue answers\n%s\nand one from the page of a missing issue\n%s", unseen, missing)
			}
		})
	}
}
