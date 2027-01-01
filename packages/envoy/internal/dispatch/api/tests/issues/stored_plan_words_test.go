//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	storedPlanPointerFault = ":::plan_task{#default serves=\"bad\"}\nReview the check.\n:::\n"
	storedPlanWithoutWords = "A stored plan could not be read."
)

type storedPlan struct {
	id, recorder string
	database     *store.Store
}

func seedStoredPlan(t *testing.T, handler http.Handler, database *store.Store, issue, recorder, project string) storedPlan {
	t.Helper()
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.CheckStatesBlock("k1", "", "The reviewer runs it."))
	id := testserver.CreateIssueDocument(t, handler, recorder, "planted78plan.md",
		":::plan_task{#default steps=\"implementer reviewer acceptance:owner\"}\nReview the check.\n:::\n").ID
	apitest.PutPlanRecordOK(t, handler, recorder, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf(project), "generation": 1, "source": "owner", "artifact_id": id, "version": 1,
		"tasks": []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}},
	})
	apitest.RecordBranchResultAsPerson(t, handler, recorder, "alice", apitest.ResultBody(
		"dispatch://"+issue+"/artifact/verification-md#b-k1", "pass", apitest.HeadCommit, map[string]any{"run_branch": "main"}))
	apitest.SeedExec(t, database, "the reviewer's result of an absent job", `
		update check_results set ci_absent = true, role = 'reviewer' where check_issue_key = $1`, issue)
	return storedPlan{id: id, recorder: recorder, database: database}
}

func (plan storedPlan) setText(t *testing.T, text string) {
	t.Helper()
	apitest.SeedExec(t, plan.database, "the text of the stored plan", `
		update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.id, text)
}

func (plan storedPlan) setNewerSchema(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, plan.database, "the newer schema of the stored plan", `
		insert into artifact_version_forms (version_id, schema_version)
		select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
		on conflict (version_id) do update set schema_version = excluded.schema_version`, plan.id, pmdoc.SchemaVersion()+1)
}

func (plan storedPlan) selectAbsentVersion(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, plan.database, "the selected plan names a version that is not there", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{version}', '9') where kind = 'plan' and attributes->>'artifact_id' = $1`, plan.id)
}

func (plan storedPlan) requireNotNamed(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	for _, word := range []string{
		plan.id, plan.recorder, "planted77title", "planted78plan", "selected plan", "version 1", "version 9",
		"plan_task", "serves", "pointer", "nested", "line 1", "schema version", "build", "delete_count", "another issue",
	} {
		if strings.Contains(response.Body.String(), word) {
			t.Errorf("the answer names %q: %d %s", word, response.Code, response.Body.String())
		}
	}
}

type storedPlanRig struct {
	*testserver.SightFixture
	storedPlan
	issue string
}

func newStoredPlanRig(t *testing.T) *storedPlanRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	stored := &storedPlanRig{}
	stored.SightFixture = testserver.SightFixtureOn(t, rig, func(*testserver.SightFixture) {
		file := func(project, title, parent string) string {
			body := map[string]any{"project": project, "title": title, "force": true}
			if parent != "" {
				body["parent"] = parent
			}
			return apitest.CreatedIssue(t, title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		stored.issue = file(apitest.SightSeen, "Holds the check", "")
		recorder := file(apitest.SightHidden, "Reviews it planted77title", stored.issue)
		stored.storedPlan = seedStoredPlan(t, rig.Handler, rig.Database, stored.issue, recorder, apitest.SightHidden)
	})
	return stored
}

func (stored *storedPlanRig) send(t *testing.T, method, path, login string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, stored.Rig.Handler, method, path, body, login)
}

func TestAStoredPlanThatIsNoValidDocumentKeepsItsDetailsOutOfAnIssuesChecks(t *testing.T) {
	t.Parallel()
	stored := newStoredPlanRig(t)
	apitest.WriteKnownMergeOnBase(t, stored.database, "acme/widgets", 31, apitest.HeadCommit, stored.issue, "main", apitest.MergeCommit)
	done := func(member string) func() any { return func() any { return map[string]any{member: "done"} } }
	nothing := func() any { return nil }
	v1, v2 := "/api/v1/issues/"+stored.issue, "/api/v2/issues/"+stored.issue
	routes := []struct {
		name, method, path string
		body               func() any
	}{
		{"v1 results", http.MethodGet, v1 + "/results", nothing},
		{"v1 standing results", http.MethodGet, v1 + "/results?results=standing", nothing},
		{"v2 checks", http.MethodGet, v2 + "/checks", nothing},
		{"v2 close", http.MethodGet, v2 + "/close", nothing},
		{"v1 patch to done", http.MethodPatch, v1, done("status")},
		{"v1 status change", http.MethodPost, apitest.LegionStatusChangePath(stored.issue), done("status")},
		{"v2 patch to done", http.MethodPatch, v2, done("status")},
		{"v2 state done", http.MethodPut, v2 + "/state", done("state")},
		{"v2 verified close", http.MethodPost, v2 + "/close", func() any {
			return map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, stored.database, stored.issue)}
		}},
	}
	for _, route := range routes {
		if route.method == http.MethodGet {
			for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
				apitest.WantStatus(t, route.name+" with a valid plan as "+login, stored.send(t, route.method, route.path, login, route.body()), http.StatusOK)
			}
		}
	}

	stored.setText(t, storedPlanPointerFault)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			response := stored.send(t, route.method, route.path, apitest.SightOutsider, route.body())
			if refusal := apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_MARKDOWN"); refusal.Error != storedPlanWithoutWords {
				t.Errorf("the refusal is %q, want %q", refusal.Error, storedPlanWithoutWords)
			}
			stored.requireNotNamed(t, response)
			apitest.RequireRefused(t, stored.send(t, route.method, route.path, apitest.SightControl, route.body()),
				http.StatusBadRequest, "INVALID_MARKDOWN", "read roles of the selected plan "+stored.id+" at version 1: ", "serves")
		})
	}
	for _, fault := range []struct {
		name   string
		set    func(*testing.T)
		status int
	}{
		{"more nested blocks than a document holds", func(t *testing.T) { stored.setText(t, strings.Repeat("> ", 1000)+"deep\n") }, http.StatusInternalServerError},
		{"a newer schema", stored.setNewerSchema, http.StatusInternalServerError},
		{"a version that is not there", stored.selectAbsentVersion, http.StatusNotFound},
	} {
		t.Run(fault.name, func(t *testing.T) {
			fault.set(t)
			for _, route := range routes[:4] {
				response := stored.send(t, route.method, route.path, apitest.SightOutsider, route.body())
				if response.Code != fault.status {
					t.Errorf("%s: status=%d body=%s, want %d", route.name, response.Code, response.Body.String(), fault.status)
				}
				stored.requireNotNamed(t, response)
			}
		})
	}
}
