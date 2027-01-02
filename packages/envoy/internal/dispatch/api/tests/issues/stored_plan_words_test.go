//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	storedPlanPointerFault = ":::plan_task{#default serves=\"bad\"}\nReview the check.\n:::\n"
	storedPlanWithoutWords = "A stored plan could not be read."
	storedPlanNoDocument   = "A document that the checks of this issue rest on is no valid document. "
	storedPlanRead         = "from artifact_versions v\n\t\t where v.artifact_id = $1::uuid and v.number = $2"
)

func storedPlanWords(issue string, version int) string {
	return fmt.Sprintf("The stored plan of %s at version %d could not be read.", issue, version)
}

type storedPlan struct {
	id, recorder, result string
	database             *store.Store
}

func seedStoredPlan(t *testing.T, handler http.Handler, database *store.Store, issue, recorder, project, verdict string) storedPlan {
	t.Helper()
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.CheckStatesBlock("k1", "", "The reviewer runs it."))
	id := testserver.CreateIssueDocument(t, handler, recorder, "planted78plan.md",
		":::plan_task{#default steps=\"implementer reviewer acceptance:owner\"}\nReview the check.\n:::\n").ID
	apitest.PutPlanRecordOK(t, handler, recorder, uuid.NewString(), map[string]any{
		"actor": apitest.DaemonSessionOf(project), "generation": 1, "source": "owner", "artifact_id": id, "version": 1,
		"tasks": []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}},
	})
	result := apitest.RecordBranchResultAsPerson(t, handler, recorder, "alice", apitest.ResultBody(
		"dispatch://"+issue+"/artifact/verification-md#b-k1", verdict, apitest.HeadCommit, map[string]any{"run_branch": "main"})).ID
	apitest.SeedExec(t, database, "the reviewer's result of an absent job", `
		update check_results set ci_absent = true, role = 'reviewer' where check_issue_key = $1`, issue)
	return storedPlan{id: id, recorder: recorder, result: result, database: database}
}

func (plan storedPlan) setText(t *testing.T, text string) {
	t.Helper()
	apitest.SeedExec(t, plan.database, "the text of the stored plan", `
		update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.id, text)
}

func (plan storedPlan) setNewerSchema(t *testing.T) {
	t.Helper()
	plan.setSchema(t, pmdoc.SchemaVersion()+1)
}

func (plan storedPlan) setSchema(t *testing.T, version int) {
	t.Helper()
	apitest.SeedExec(t, plan.database, "the schema of the stored plan", `
		insert into artifact_version_forms (version_id, schema_version)
		select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
		on conflict (version_id) do update set schema_version = excluded.schema_version`, plan.id, version)
}

func (plan storedPlan) selectAbsentVersion(t *testing.T) {
	t.Helper()
	plan.selectVersion(t, 9)
}

func (plan storedPlan) selectVersion(t *testing.T, version int) {
	t.Helper()
	apitest.SeedExec(t, plan.database, "the version that the selected plan names", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb($2::integer)) where kind = 'plan' and attributes->>'artifact_id' = $1`, plan.id, version)
}

func (plan storedPlan) requireCauseUntold(t *testing.T, response *httptest.ResponseRecorder, also ...string) {
	t.Helper()
	for _, word := range append([]string{
		plan.id, "planted78plan", "selected plan", "plan_task", "serves", "pointer", "nested", "line 1", "schema version",
		"build", "delete_count", "another issue",
	}, also...) {
		if strings.Contains(response.Body.String(), word) {
			t.Errorf("the answer names %q: %d %s", word, response.Code, response.Body.String())
		}
	}
}

type storedPlanRig struct {
	*routedrives.SightFixture
	storedPlan
	issue string
}

func newStoredPlanRig(t *testing.T, recorders, verdict string) *storedPlanRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	stored := &storedPlanRig{}
	stored.SightFixture = routedrives.SightFixtureOn(t, rig, func(*routedrives.SightFixture) {
		file := func(project, title, parent string) string {
			body := map[string]any{"project": project, "title": title, "force": true}
			if parent != "" {
				body["parent"] = parent
			}
			return apitest.CreatedIssue(t, title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		stored.issue = file(apitest.SightSeen, "Holds the check", "")
		recorder := file(recorders, "Reviews it planted77title", stored.issue)
		stored.storedPlan = seedStoredPlan(t, rig.Handler, rig.Database, stored.issue, recorder, recorders, verdict)
	})
	return stored
}

func (stored *storedPlanRig) send(t *testing.T, method, path, login string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, stored.Rig.Handler, method, path, body, login)
}

// TestAStoredPlanOfAnotherProjectsDocumentIsNotNamed: a plan of a visible issue can name a document that
// the reader does not see.
func TestAStoredPlanOfAnotherProjectsDocumentIsNotNamed(t *testing.T) {
	t.Parallel()
	stored := newStoredPlanRig(t, apitest.SightSeen, "pass")
	hidden := testserver.CreateIssueDocument(t, stored.Rig.Handler, stored.Hidden.Issue, "planted78plan.md", ":::plan_task{#default}\nReview the check.\n:::\n").ID
	apitest.SeedExec(t, stored.database, "the plan names the hidden document", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{artifact_id}', to_jsonb($2::text)) where kind = 'plan' and attributes->>'artifact_id' = $1`,
		stored.id, hidden)
	stored.id = hidden
	stored.setText(t, storedPlanPointerFault)
	for _, path := range []string{"/api/v1/issues/" + stored.issue + "/results", "/api/v2/issues/" + stored.issue + "/checks"} {
		response := stored.send(t, http.MethodGet, path, apitest.SightOutsider, nil)
		if refusal := apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_MARKDOWN"); refusal.Error != storedPlanWords(stored.recorder, 1) {
			t.Errorf("%s: the refusal is %q, want %q", path, refusal.Error, storedPlanWords(stored.recorder, 1))
		}
		stored.requireCauseUntold(t, response, stored.Hidden.Issue)
	}
}

// TestAKeptRefusalOfAStoredPlanKeepsItsCauseUntold: a repeat under the request's key, sent once the caller
// left the project of the plan's issue.
func TestAKeptRefusalOfAStoredPlanKeepsItsCauseUntold(t *testing.T) {
	t.Parallel()
	stored := newStoredPlanRig(t, apitest.SightHidden, "pass")
	apitest.WriteKnownMergeOnBase(t, stored.database, "acme/widgets", 31, apitest.HeadCommit, stored.issue, "main", apitest.MergeCommit)
	apitest.WantStatus(t, "close the plan's issue", stored.send(t, http.MethodPatch, "/api/v1/issues/"+stored.recorder, "alice", map[string]any{"status": "done"}), http.StatusOK)
	stored.setText(t, storedPlanPointerFault)
	v1, v2 := "/api/v1/issues/"+stored.issue, "/api/v2/issues/"+stored.issue
	writes := []struct {
		method, path, member, key string
		runsAgain                 bool
	}{
		{http.MethodPatch, v1, "status", uuid.NewString(), false},
		{http.MethodPost, apitest.LegionStatusChangePath(stored.issue), "status", uuid.NewString(), false},
		{http.MethodPatch, v2, "status", uuid.NewString(), true},
		{http.MethodPut, v2 + "/state", "state", uuid.NewString(), false},
	}
	send := func(n int) *httptest.ResponseRecorder {
		write := writes[n]
		return apitest.KeyedRequest(t, stored.Rig.Handler, write.method, write.path, map[string]any{write.member: "done"}, apitest.SightControl, write.key)
	}
	for n, write := range writes {
		status, code, words := http.StatusBadRequest, "INVALID_MARKDOWN", storedPlanWords(stored.recorder, 1)
		if write.runsAgain {
			status, code, words = http.StatusConflict, "DOC_SCHEMA", storedPlanNoDocument+words
		}
		if refusal := apitest.RequireRefused(t, send(n), status, code); refusal.Error != words {
			t.Errorf("%s %s: the refusal is %q, want %q", write.method, write.path, refusal.Error, words)
		}
	}
	stored.setText(t, ":::plan_task{#default steps=\"implementer reviewer acceptance:owner\"}\nReview the check.\n:::\n")
	apitest.AccessWrite(t, stored.database, "take the reader off HIDDEN's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, stored.Rig.Deps.Events, apitest.SightHidden, access.PrincipalPerson, apitest.SightControl, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	for n, write := range writes {
		repeat := send(n)
		if write.runsAgain {
			apitest.WantStatus(t, "the repeat under the key that the refusal left free", repeat, http.StatusOK)
			for _, untold := range []string{stored.recorder, stored.id, "planted77title", "planted78plan"} {
				if strings.Contains(repeat.Body.String(), untold) {
					t.Errorf("%s %s: the repeat names %q: %s", write.method, write.path, untold, repeat.Body.String())
				}
			}
			continue
		}
		if repeat.Code != http.StatusBadRequest || repeat.Header().Get("Idempotency-Replayed") != "?1" {
			t.Errorf("%s %s: the repeat answers %d, replayed %q, want the kept 400: %s", write.method, write.path, repeat.Code, repeat.Header().Get("Idempotency-Replayed"), repeat.Body.String())
		}
		stored.requireCauseUntold(t, repeat, "planted77title")
	}
}

// TestAStoredPlanWhoseReadMeetsAnotherWriteIsReadAgain: the write of a plan whose task fixes a failed
// check reads the stored plan of the failed result inside its transaction.
func TestAStoredPlanWhoseReadMeetsAnotherWriteIsReadAgain(t *testing.T) {
	t.Parallel()
	apitest.ExpectConflict(t)
	stored := newStoredPlanRig(t, apitest.SightHidden, "fail")
	daemon := testserver.NewBrokerCaller(t)
	stored.Rig.Broker.Says("the daemon of SEEN", testserver.LiveDaemonTokenOf(daemon.Jkt, apitest.SightSeen))
	for _, conflict := range []struct {
		attempts any
		status   int
		code     string
	}{
		{1, http.StatusBadRequest, "PLAN_INPUT"},
		{"every", http.StatusServiceUnavailable, "WRITE_CONFLICT"},
	} {
		path := "/api/v1/issues/" + stored.issue + "/plans/" + uuid.NewString()
		apitest.ArmConflict(t, stored.Rig.Handler, http.MethodPut, path, conflict.attempts, store.BeforeStatement, storedPlanRead)
		apitest.RequireRefused(t, stored.Rig.Serve(daemon.Presenting(t, http.MethodPut, path, "the daemon of SEEN", map[string]any{
			"actor": apitest.DaemonSessionOf(apitest.SightSeen), "generation": 1, "source": "owner",
			"tasks": []any{apitest.CloseTask("repair", map[string]any{"fixes_defect": stored.result})},
		})), conflict.status, conflict.code)
	}
}

func TestAStoredPlanThatIsNoValidDocumentKeepsItsDetailsOutOfAnIssuesChecks(t *testing.T) {
	t.Parallel()
	stored := newStoredPlanRig(t, apitest.SightHidden, "pass")
	apitest.WriteKnownMergeOnBase(t, stored.database, "acme/widgets", 31, apitest.HeadCommit, stored.issue, "main", apitest.MergeCommit)
	done := func(member string) func() any { return func() any { return map[string]any{member: "done"} } }
	nothing := func() any { return nil }
	v1, v2 := "/api/v1/issues/"+stored.issue, "/api/v2/issues/"+stored.issue
	verifiedClose := func(member, value string) func() any {
		return func() any {
			body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, stored.database, stored.issue)}
			if member != "" {
				body[member] = value
			}
			return body
		}
	}
	const final = "v2 patch"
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
		{final + " to done", http.MethodPatch, v2, done("status")},
		{final + " of the state to done", http.MethodPatch, v2, done("state")},
		{final + " to a verified close", http.MethodPatch, v2, verifiedClose("state", "done")},
		{"v2 status write", http.MethodPost, v2 + "/status-writes", func() any {
			return map[string]any{"status": "done", "write_id": uuid.NewString(), "expected_sequence": apitest.IssueLastSeq(t, stored.database, stored.issue)}
		}},
		{"v2 state done", http.MethodPut, v2 + "/state", done("state")},
		{"v2 verified close", http.MethodPost, v2 + "/close", verifiedClose("", "")},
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
			status, code, begins := http.StatusBadRequest, "INVALID_MARKDOWN", ""
			if strings.HasPrefix(route.name, final) {
				status, code, begins = http.StatusConflict, "DOC_SCHEMA", storedPlanNoDocument
			}
			for _, reader := range []struct {
				login, words string
				also         []string
			}{
				{apitest.SightOutsider, storedPlanWithoutWords, []string{stored.recorder, "planted77title", "version 1"}},
				{apitest.SightControl, storedPlanWords(stored.recorder, 1), []string{"planted77title"}},
			} {
				response := stored.send(t, route.method, route.path, reader.login, route.body())
				if refusal := apitest.RequireRefused(t, response, status, code); refusal.Error != begins+reader.words {
					t.Errorf("%s: the refusal is %q, want %q", reader.login, refusal.Error, begins+reader.words)
				}
				stored.requireCauseUntold(t, response, reader.also...)
			}
		})
	}
	for _, fault := range []struct {
		name   string
		set    func(*testing.T)
		status int
		code   string
	}{
		{"more nested blocks than a document holds", func(t *testing.T) { stored.setText(t, strings.Repeat("> ", 1000)+"deep\n") }, http.StatusInternalServerError, "INTERNAL"},
		{"a newer schema", stored.setNewerSchema, http.StatusInternalServerError, "INTERNAL"},
		{"a version that is not there", stored.selectAbsentVersion, http.StatusNotFound, "NOT_FOUND"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			fault.set(t)
			for _, route := range routes[:4] {
				response := stored.send(t, route.method, route.path, apitest.SightOutsider, route.body())
				apitest.RequireRefused(t, response, fault.status, fault.code)
				stored.requireCauseUntold(t, response, stored.recorder, "planted77title", "version 1", "version 9")
			}
		})
	}
}
