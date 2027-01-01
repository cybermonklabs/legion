//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestIssueDocumentsTakeTheirRoleFromTheirName(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "Roles", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key

	verification := apitest.UploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")
	plan := apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nOne.\n")
	notes := apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nOne.\n")
	if verification.Artifact.Role != "verification" || plan.Artifact.Role != "plan" || notes.Artifact.Role != "" {
		t.Fatalf("roles = %q, %q, %q; want verification, plan and none",
			verification.Artifact.Role, plan.Artifact.Role, notes.Artifact.Role)
	}
	if again := apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nTwo.\n"); again.Artifact.ID != plan.Artifact.ID || again.Artifact.Role != "plan" || again.Version.Number != 2 {
		t.Fatalf("second upload of plan.md = %#v version %d, want version 2 of the plan", again.Artifact, again.Version.Number)
	}

	spec := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice")
	if spec.Code != http.StatusOK {
		t.Fatalf("read the spec: status=%d body=%s", spec.Code, spec.Body.String())
	}
	if read := apitest.DecodeBody[model.Artifact](t, spec); !read.Primary || read.Role != "" {
		t.Fatalf("spec = primary %v role %q, want the primary document with no role", read.Primary, read.Role)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, owner, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", read.Code, read.Body.String())
	}
	detail := apitest.DecodeBody[struct {
		PrimaryArtifactID      string `json:"primary_artifact_id"`
		VerificationArtifactID string `json:"verification_artifact_id"`
		PlanArtifactID         string `json:"plan_artifact_id"`
	}](t, read)
	if detail.PrimaryArtifactID != issue.PrimaryArtifactID ||
		detail.VerificationArtifactID != verification.Artifact.ID ||
		detail.PlanArtifactID != plan.Artifact.ID {
		t.Fatalf("issue read = %#v, want the spec, the Verification document and the plan", detail)
	}

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "ROLE", "title": "A second issue", "spec": "Another spec\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a second issue: status=%d body=%s", created.Code, created.Body.String())
	}
	other := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if second := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other.Key, "plan.md", "# Plan\n\nOne.\n"); second.Artifact.Role != "plan" {
		t.Fatalf("the second issue's plan = %#v, want its own plan role", second.Artifact)
	}

	if project := apitest.UploadDocument(t, handler, "/api/v1/projects/ROLE", "plan.md", "# Plan\n\nOne.\n"); project.Artifact.Role != "" {
		t.Fatalf("project document = %#v, want no role", project.Artifact)
	}
}

func TestADecisionsDocumentIsRefusedByNameAndOneThatStandsTakesItsNextVersion(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "DEC", "Decisions", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key

	refused := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		body := response.Body.String()
		if response.Code != http.StatusConflict || !strings.Contains(body, apicode.DecisionsAreNodes.Name()) ||
			!strings.Contains(body, "`decision` block") || !strings.Contains(body, "spec") {
			t.Fatalf("%s: status=%d body=%s, want 409 %s saying to write a `decision` block in the spec",
				what, response.Code, body, apicode.DecisionsAreNodes.Name())
		}
	}
	for _, name := range []string{"decisions.md", "Decisions.MD", "decisions-md"} {
		refused("an upload of "+name, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts",
			map[string]string{"name": name, "content": "# Decisions\n\n## Transport\n\nHTTP it is.\n"}, "alice"))
	}
	refused("a create of decisions.md with no content",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{"name": "decisions.md"}, "alice"))

	notes := apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nOne.\n")
	if notes.Artifact.Role != "" {
		t.Fatalf("notes.md = %#v, want a document of its own name taken with no role", notes.Artifact)
	}
	refused("a rename of notes.md to decisions.md", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v2/artifacts/"+notes.Artifact.ID, map[string]string{"name": "decisions.md"}, "alice"))
	if project := apitest.UploadDocument(t, handler, "/api/v1/projects/DEC", "decisions.md", "# Decisions\n\nOne.\n"); project.Artifact.Role != "" {
		t.Fatalf("project document = %#v, want it taken with no role: the refusal is an issue's", project.Artifact)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifacts where issue_key = $1 and slug like 'decisions%'`, issue.Key).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("the refused writes stored %d decisions documents on %s (%v), want none", stored, issue.Key, err)
	}

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "DEC", "title": "Decided before the release", "spec": "Another spec\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a second issue: status=%d body=%s", created.Code, created.Body.String())
	}
	other := apitest.DecodeBody[model.Issue](t, created)
	standing := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), other.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
	if _, err := database.Pool.Exec(ctx, `update artifacts set role = null where id = $1`, standing); err != nil {
		t.Fatalf("clear the stored role: %v", err)
	}
	next := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other.Key, "decisions.md", "# Decisions\n\n## Transport\n\nHTTP/2 it is.\n")
	if next.Artifact.ID != standing || next.Version.Number != 2 || next.Artifact.Role != "" {
		t.Fatalf("an upload of decisions.md while one stands = %#v version %d, want version 2 of %s with no role written",
			next.Artifact, next.Version.Number, standing)
	}

	apitest.RetireTestDocument(t, database, standing)
	refused("an upload of decisions.md once it is retired", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/issues/"+other.Key+"/artifacts", map[string]string{"name": "decisions.md", "content": "# Decisions\n\nThree.\n"}, "alice"))
	ops := map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "Four."}}, "summary": "edit"}
	refused("an edit of the retired decisions document by its id", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+standing+"/edits", ops, "alice"))
	refused("an edit of the retired decisions document by its slug", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+other.Key+"/artifacts/decisions-md/edits", ops, "alice"))
}

func TestEachReadNamesAnIssuesVerificationAndPlan(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := t.Context()
	apitest.SeedExec(t, database, "the projects", `
		insert into projects (key, name, default_assignee) values ('NAMED', 'Named', 'alice'), ('HIDE', 'Hide', 'alice')`)

	const otherSlug = "chosen"
	type document struct {
		otherSlug, noRole, file, deleted, retired bool
	}
	const none = -1
	kinds := []struct {
		name        string
		oldestFirst []document
		named       int
	}{
		{name: "no document", named: none},
		{name: "the role", oldestFirst: []document{{}}},
		{name: "the role under another slug", oldestFirst: []document{{otherSlug: true}}},
		{name: "no role, the role's slug", oldestFirst: []document{{noRole: true}}},
		{name: "no role, another slug", oldestFirst: []document{{noRole: true, otherSlug: true}}, named: none},
		{name: "a file with no role under the role's slug", oldestFirst: []document{{noRole: true, file: true}}},
		{name: "the role, deleted", oldestFirst: []document{{deleted: true}}},
		{name: "retired", oldestFirst: []document{{noRole: true, retired: true}}, named: none},
		{name: "the role under another slug, beside a newer one with no role under the slug", oldestFirst: []document{{otherSlug: true}, {noRole: true}}},
		{name: "the role under another slug, beside an older one with no role under the slug", oldestFirst: []document{{noRole: true}, {otherSlug: true}}, named: 1},
	}
	type names struct{ verification, plan string }
	want := make([]names, len(kinds))
	for index, kind := range kinds {
		key := fmt.Sprintf("NAMED-%d", index+1)
		apitest.SeedExec(t, database, "the issue of "+kind.name, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'NAMED', $2::int, 'Issue', '{"kind":"user","id":"alice"}', 'U' || $2::int)`, key, index+1)
		for _, role := range []struct {
			name string
			want *string
		}{{model.ArtifactRoleVerification, &want[index].verification}, {model.ArtifactRolePlan, &want[index].plan}} {
			for age, held := range kind.oldestFirst {
				slug, holds, stored := model.RoleDocumentSlugs[role.name], &role.name, "doc"
				if held.otherSlug {
					slug = otherSlug + "-" + role.name
				}
				if held.noRole {
					holds = nil
				}
				if held.file {
					stored = "file"
				}
				var id string
				if err := database.Pool.QueryRow(ctx, `
					insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by, created_at)
					values ($1, 'NAMED', $2, $2, $3, $4, '{"kind":"user","id":"alice"}', timestamptz '2026-01-01T00:00:00Z' + make_interval(hours => $5::int))
					returning id::text`, key, slug, stored, holds, age).Scan(&id); err != nil {
					t.Fatalf("%s: store the %s: %v", kind.name, role.name, err)
				}
				if held.deleted {
					apitest.SeedExec(t, database, "a deletion", `
						insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
						values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, id)
				}
				if held.retired {
					apitest.SeedExec(t, database, "a retirement", `
						insert into artifact_retirements (artifact_id, retired_at, last_retired_at) values ($1, now(), now())`, id)
				}
				if age == kind.named {
					*role.want = id
				}
			}
		}
	}

	for _, private := range []bool{false, true} {
		statement := "no private project"
		if private {
			statement = "another project private"
			apitest.SeedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
			handler, _, _, served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
		}
		for index, kind := range kinds {
			key := fmt.Sprintf("NAMED-%d", index+1)
			read := apitest.ReadIssueRoleDocuments(t, handler, key)
			if got := (names{read.VerificationArtifactID, read.PlanArtifactID}); got != want[index] {
				t.Errorf("%s, %s: the issue read names %+v, want %+v", kind.name, statement, got, want[index])
			}
		}
	}

	for index, kind := range kinds {
		key := fmt.Sprintf("NAMED-%d", index+1)
		covered := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/coverage", nil, "alice")
		if covered.Code != http.StatusOK {
			t.Fatalf("%s: read the coverage: status=%d body=%s", kind.name, covered.Code, covered.Body.String())
		}
		if got := apitest.DecodeBody[displaymodel.IssueCoverage](t, covered).HasPlan; got != (want[index].plan != "") {
			t.Errorf("%s: the coverage answers has_plan %t", kind.name, got)
		}
		for reader, read := range map[string]func() (model.Artifact, bool, error){
			"the results read": func() (model.Artifact, bool, error) {
				artifact, held, _, err := api.ServerVerificationDocumentOfReadForTest(served, ctx, key)
				return artifact, held, err
			},
			"the gates' read": func() (model.Artifact, bool, error) {
				return api.ServerVerificationDocumentForTest(served, ctx, database.Pool, key, "")
			},
			"the check states' read": func() (model.Artifact, bool, error) {
				return delivery.VerificationOfForTest(ctx, database.Pool, key)
			},
		} {
			if artifact, held, err := read(); err != nil || held != (want[index].verification != "") || artifact.ID != want[index].verification {
				t.Errorf("%s: %s names %q (held %t, %v), want %q", kind.name, reader, artifact.ID, held, err, want[index].verification)
			}
		}
	}
}
