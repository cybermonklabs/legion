//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestTheReadersOfASelectedPlansDocumentReadWhatIsWrongInIt(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	holder := testserver.DefaultDependencyIssue(t, rig.RouteTour)
	plan := testserver.CreateIssueDocument(t, rig.Handler, holder.Issue.Key, "plan.md", ":::plan_task{#aimed}\nImplement the change.\n:::\n")
	apitest.WantStatus(t, "import the plan", rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": uuid.NewString(),
		"plan": map[string]any{"id": uuid.NewString(), "source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{{"id": "aimed", "block_id": plan.RefKey + "#aimed@1", "role": "implementer", "merges": true}}},
	}), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "hold the plan's tasks until the spec is approved",
		`insert into design_gates (issue, step, artifact_id, holds) values ($1, 'spec', $2, true)`, rig.Issue.Key, rig.Issue.Document)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "verification.md", apitest.CheckStatesBlock("reviewed", "", "The reviewer runs this one."))
	apitest.WriteHeadOf(t, rig.Database, "acme/widgets", 7, rig.Issue.Key, apitest.PrEventOf("opened", apitest.FormerA, 0))
	recorded := apitest.RecordBranchResultAsPerson(t, rig.Handler, rig.Issue.Key, "alice", apitest.ResultBody("reviewed", "pass", apitest.FormerA,
		map[string]any{"run": "bash reviewed.sh", "run_branch": "main", "surface": "cli"}))
	apitest.SeedExec(t, rig.Database, "record the pass as a reviewer's over a check whose job did not run",
		`update check_results set role = 'reviewer', ci_absent = true where id = $1`, recorded.ID)
	testserver.MakeProjectPrivate(t, rig.Database, *api.ServerDepsForTest(rig.Served), core.LegionProjectOfForTest(holder.Issue.Key))

	readers := []struct {
		login string
		sees  bool
	}{{"alice", true}, {"bob", false}}
	for _, reader := range readers {
		for _, path := range []string{"/workflow", "/checks"} {
			apitest.WantStatus(t, reader.login+" reads "+path+" over a sound plan", rig.Call(t, http.MethodGet, path, testserver.TourPerson(reader.login), nil), http.StatusOK)
		}
		status := http.StatusOK
		if !reader.sees {
			status = http.StatusNotFound
		}
		apitest.WantStatus(t, reader.login+" reads the plan's document",
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/artifacts/"+plan.ID, nil, reader.login), status)
	}

	const unseen = "it is the selected plan of an issue, and you cannot read it"
	for _, fault := range []struct {
		name, text, code string
		told             []string
		withheld         string
	}{
		{"outside the schema", ":::plan_task{#aimed needs=\"bad\"}\nImplement the change.\n:::\n", "DOC_SCHEMA",
			[]string{"block aimed: ", `attribute "needs"`}, "document is outside the Proof schema: " + unseen + ". "},
		{"an element of a newer build", apitest.DeclaredNewerElement, "DOC_NEWER_CONTENT",
			[]string{docs.UnknownElementForTest}, docs.ErrDocNewerContent.Error() + " (" + unseen + ")"},
	} {
		apitest.SeedExec(t, rig.Database, fault.name, `update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.ID, fault.text)
		for _, path := range []string{"/workflow", "/checks"} {
			for _, reader := range readers {
				t.Run(fault.name+path+" as "+reader.login, func(t *testing.T) {
					answer := rig.Call(t, http.MethodGet, path, testserver.TourPerson(reader.login), nil)
					code, words := testserver.RefusalOf(t, answer)
					if answer.Code != http.StatusConflict || code != fault.code {
						t.Fatalf("answered %d %s, want 409 %s", answer.Code, answer.Body, fault.code)
					}
					if reader.sees {
						for _, told := range fault.told {
							if !strings.Contains(words, told) {
								t.Errorf("answered %q, want %q in it", words, told)
							}
						}
						return
					}
					if !strings.HasPrefix(words, fault.withheld) {
						t.Errorf("answered %q, want %q", words, fault.withheld)
					}
					for _, named := range append([]string{plan.ID, plan.RefKey, holder.Issue.Key, "aimed", "version"}, fault.told...) {
						if strings.Contains(answer.Body.String(), named) {
							t.Errorf("answered %s, want no %q in it", answer.Body, named)
						}
					}
				})
			}
		}
	}
}
