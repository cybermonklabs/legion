//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// Each row leaves the child's spec, or an approved version that it is judged by, in a state that no
// approval can be recorded of. The refusal says which, and what the architect does next.
func TestAParentApprovalThatRecordsNothingSaysTheReasonAndTheNextStep(t *testing.T) {
	t.Parallel()
	const (
		saveNew   = "Save a new version of it as Markdown, then review and approve that version."
		askPerson = "Ask a person to approve a version of it that Dispatch can read, with dispatch request-approval. Then send this approval again."
	)
	f := testserver.NewParentApprovalFixture(t)
	seed := func(t *testing.T, what, query string, args ...any) {
		t.Helper()
		apitest.SeedExec(t, f.Rig.Database, what, query, args...)
	}
	stores := func(text string) func(t *testing.T, id string) {
		return func(t *testing.T, id string) {
			t.Helper()
			seed(t, "a stored text", `update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, id, text)
		}
	}
	deep := stores(strings.Repeat("> ", 1000) + "deep\n")
	newer := func(t *testing.T, id string) {
		t.Helper()
		apitest.StoreDeclaredVersion(t, f.Rig.Database, id, 1, apitest.DeclaredVariant{Name: "stored spec from a newer build", Unknown: true})
	}
	for _, row := range []struct {
		name string
		of   string
		make func(t *testing.T, id string)
		code apicode.Code
		says []string
	}{
		{"the child has no spec", "child", func(t *testing.T, id string) {
			seed(t, "a removed spec", `update artifacts set deleted_at = now() where id = $1::uuid`, id)
		}, apicode.ArtifactNotFound, []string{"has no spec document to review", "Write spec.md and review it first, or leave out spec_version."}},
		{"the child's spec has no stored version", "child", func(t *testing.T, id string) {
			seed(t, "a spec with no version", `delete from artifact_versions where artifact_id = $1::uuid`, id)
		}, apicode.NoVersion, []string{"has no stored version", "Write it, then review and approve the version that Dispatch stores."}},
		{"the child's version is damaged", "child", func(t *testing.T, id string) {
			seed(t, "a version stored as the change of a version that is gone", `
				with form as (
					insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
					select id, 2, 2, '[]'::jsonb, sha256(''), 0 from artifact_versions where artifact_id = $1::uuid and number = 1
					on conflict (version_id) do update set text_form = excluded.text_form, delta_base = excluded.delta_base,
						delta = excluded.delta, text_sha256 = excluded.text_sha256, text_length = excluded.text_length
					returning version_id)
				update artifact_versions v set markdown = null from form where v.id = form.version_id`, id)
		}, apicode.DocumentUnloadable, []string{"version 1", "the stored version cannot be read.", saveNew}},
		{"the child's version is a file", "child", func(t *testing.T, id string) {
			seed(t, "a version stored as a file", `
				update artifact_versions set markdown = null, content = 'a', mime = 'text/plain', size = 1, sha256 = encode(sha256('a'), 'hex')
				where artifact_id = $1::uuid and number = 1`, id)
		}, apicode.NotDocument, []string{"version 1", "the stored version has no Markdown.", saveNew}},
		{"the child's version is outside the schema", "child", deep,
			apicode.DocSchema, []string{"version 1", "outside the schema", saveNew}},
		{"the child's version holds one block ID twice", "child", stores(strings.Repeat(":::requirement{#read-title}\nRead the title.\n:::\n\n", 2)),
			apicode.DocSchema, []string{"version 1", "each requirement needs a distinct block ID.", saveNew}},
		{"the child's version comes from a newer build", "child", newer,
			apicode.DocNewerContent, []string{"version 1", "Send the approval again in a minute."}},
		{"the child's approved version is outside the schema", "approved child", deep,
			apicode.DocSchema, []string{"version 1", "outside the schema", askPerson}},
		{"the parent's approved version comes from a newer build", "parent", newer,
			apicode.DocNewerContent, []string{"version 1", "Send the approval again in a minute."}},
		{"the parent's approved version is outside the schema", "parent", deep,
			apicode.DocSchema, []string{"version 1", "outside the schema", askPerson}},
	} {
		t.Run(row.name, func(t *testing.T) {
			child := f.Child(t, f.ParentRequirementRef())
			testserver.AwaitSettled(t, f.Rig.Database, child.PrimaryArtifactID)
			damaged, version, reviews := child.PrimaryArtifactID, 1, 0
			switch row.of {
			case "parent":
				damaged = f.Parent.PrimaryArtifactID
			case "approved child":
				apitest.ReviewDocument(t, f.Rig.Handler, damaged, "alice", "approved", "")
				version, reviews = apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+child.Key, "spec.md",
					"# Title\n\n"+fmt.Sprintf(":::requirement{#read-title}\nRead a title. [Parent requirement](%s)\n:::\n", f.ParentRequirementRef())).Version.Number, 1
			}
			input := map[string]any{"spec_version": version, "divides": map[string]string{"read-title": f.ParentRequirementRef()}}
			if row.make(t, damaged); row.code != apicode.ArtifactNotFound {
				row.says = append(row.says, damaged)
			}
			requireUnrecordedParentApproval(t, f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), row.code, row.says...)
			var stored int
			if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select count(*) from artifact_reviews where artifact_id = $1::uuid`, child.PrimaryArtifactID).Scan(&stored); err != nil || stored != reviews {
				t.Fatalf("the refused approval left %d reviews of the child's spec, %v, want %d", stored, err, reviews)
			}
		})
	}
}

// Where an issue's published design gate is its spec alone, an approval of its Verification
// document, a request for one and a parent's approval each read the requirements that the tasks of
// its selected plan name. A stored plan this build cannot read (unreadablePlans) refuses each as a
// problem, and none leaves a review.
func TestAnApprovalOverAnUnreadableSelectedPlanIsRefused(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, f.Check("carried", apitest.ParentApprovalReadCheck)).Artifact.ID
	plan := testserver.CreateIssueDocument(t, f.Rig.Handler, child.Key, "plan.md",
		fmt.Sprintf(":::plan_task{#work role=\"implementer\" serves=\"dispatch://%s/spec#b-read-title\"}\nRead the title.\n:::\n", child.Key))
	f.SelectPlan(t, child.Key, plan.ID, "work")
	apitest.SeedExec(t, f.Rig.Database, "the child's published design gate is its spec", `
		insert into design_gates (issue, step, artifact_id) values ($1, 'spec', $2)`, child.Key, child.PrimaryArtifactID)
	document := "/api/v2/artifacts/" + verification
	approvals := []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{"a person's approval", func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, document+"/reviews", map[string]any{"state": "approved"}, "alice")
		}},
		{"a request for approval", func() *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, f.Rig.Handler, http.MethodPost, document+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
		}},
		{"a parent's approval", func() *httptest.ResponseRecorder {
			return f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
				"spec_version": 1, "verification_version": 1,
				"divides": map[string]string{"read-title": f.ParentRequirementRef()},
				"carries": map[string]string{"carried": f.ParentCheckRef()},
			})
		}},
	}
	for _, unreadable := range unreadablePlans {
		apitest.SeedExec(t, f.Rig.Database, "the stored plan "+unreadable.detail, `
			update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.ID, unreadable.text)
		for _, approval := range approvals {
			response := approval.send()
			if code, _ := testserver.RefusalOf(t, response); response.Code != unreadable.status || code != unreadable.code.Name() ||
				response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
				t.Errorf("%s over a plan that %s: %d %s %s, want a %d %s problem", approval.name, unreadable.detail,
					response.Code, response.Header().Get("Content-Type"), response.Body, unreadable.status, unreadable.code.Name())
			}
		}
	}
	for _, artifactID := range []string{child.PrimaryArtifactID, verification} {
		if reviews := apitest.ListReviews(t, f.Rig.Handler, artifactID); len(reviews) != 0 {
			t.Errorf("a refused approval left a review of %s: %+v", artifactID, reviews)
		}
	}
}
