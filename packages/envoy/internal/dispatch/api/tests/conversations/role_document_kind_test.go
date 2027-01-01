//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type roleArtifactRead struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Role string `json:"role"`
}

func TestARolesDocumentIsAlwaysADocument(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			api := "/api/" + version
			t.Run("a file or an image under a role's name is refused, with a file store", func(t *testing.T) {
				refuseFilesUnderRoleNames(t, api, filestest.NewMemory())
			})
			t.Run("a file or an image under a role's name is refused, with no file store", func(t *testing.T) {
				refuseFilesUnderRoleNames(t, api, nil)
			})
			t.Run("a plan stored as a file becomes a document", func(t *testing.T) {
				convertAPlanStoredAsAFile(t, api)
			})
			t.Run("a Verification document stored as a picture becomes a document", func(t *testing.T) {
				convertAVerificationDocumentStoredAsAPicture(t, api)
			})
		})
	}
}

// refuseFilesUnderRoleNames uploads a file or an image under names and slugs of an issue's role
func refuseFilesUnderRoleNames(t *testing.T, api string, memory *filestest.Memory) {
	t.Helper()
	options := testserver.TestServerOptions{}
	if memory != nil {
		options.Files = memory
	}
	handler, database, _ := testserver.NewTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "Role documents", apitest.RoleDocumentSpec)
	uploads := api + "/issues/" + issue.Key + "/artifacts"
	text := []byte("A plan, typed in an editor and saved as a text file.\n")
	for _, upload := range []struct {
		name, filename, contentType string
		content                     []byte
	}{
		{"plan.md", "plan.txt", "text/plain", text},
		{"plan-md", "plan.txt", "text/plain", text},
		{"verification.md", "verification.txt", "text/plain", text},
		{"plan.md", "plan.png", "image/png", apitest.PngBytes("a plan, drawn")},
	} {
		response := apitest.MultipartRequest(t, handler, uploads, map[string]string{"name": upload.name}, upload.filename, upload.contentType, upload.content, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "ARTIFACT_ROLE_NAME" {
			t.Errorf("a %s upload under %q: status=%d body=%s; want 400 ARTIFACT_ROLE_NAME",
				upload.contentType, upload.name, response.Code, response.Body.String())
		}
	}
	var stored int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from artifacts where issue_key = $1 and not is_primary`, issue.Key).Scan(&stored); err != nil {
		t.Fatalf("count the issue's artifacts: %v", err)
	}
	if stored != 0 {
		t.Errorf("the issue holds %d artifacts besides its spec after the refused uploads, want none", stored)
	}
	if memory != nil && memory.Len() != 0 {
		t.Errorf("the file store holds %d objects after the refused uploads, want none", memory.Len())
	}

	for _, control := range []struct{ owner, name string }{
		{api + "/issues/" + issue.Key, "notes.txt"},
		{api + "/projects/ROLE", "plan.md"},
	} {
		response := apitest.MultipartRequest(t, handler, control.owner+"/artifacts", map[string]string{"name": control.name}, "upload.txt", "text/plain", text, "alice")
		answer := apitest.DecodeBody[struct {
			Artifact roleArtifactRead `json:"artifact"`
		}](t, response)
		if response.Code != http.StatusCreated || answer.Artifact.Kind != "file" || answer.Artifact.Role != "" {
			t.Errorf("a text/plain upload under %q to %s: status=%d body=%s; want 201 a file that plays no role",
				control.name, control.owner, response.Code, response.Body.String())
		}
	}
}

func convertAPlanStoredAsAFile(t *testing.T, api string) {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "A plan stored as a file", apitest.RoleDocumentSpec)
	uploads := api + "/issues/" + issue.Key + "/artifacts"
	planText := []byte("The plan, typed in an editor and saved as plan.txt.\n")
	const planType = "text/plain; charset=utf-8"
	plan := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, "plan.md", "file", planType, planText)
	approveTheFileByPlanReview(t, database, deps, plan)

	reviews := api + "/artifacts/" + plan + "/plan-reviews"
	refused := apitest.SessionRequest(t, handler, http.MethodPost, reviews, map[string]any{"actor": apitest.SessionActor(), "version": 1})
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "NOT_PLAN_DOCUMENT" {
		t.Errorf("a plan review of the plan stored as a file: status=%d body=%s; want 409 NOT_PLAN_DOCUMENT",
			refused.Code, refused.Body.String())
	}

	markdown := "# Plan\n\n" + apitest.PlanTaskServing("t1", "dispatch://"+issue.Key+"/spec#b-r1")
	converted := apitest.DispatchRequest(t, handler, http.MethodPost, uploads, map[string]string{
		"name": "plan.md", "content": markdown, "summary": "The plan as Markdown",
	}, "alice")
	if converted.Code != http.StatusCreated {
		t.Fatalf("a Markdown upload under plan.md onto the plan stored as a file: status=%d body=%s; want 201", converted.Code, converted.Body.String())
	}
	answer := apitest.DecodeBody[struct {
		Artifact roleArtifactRead `json:"artifact"`
		Version  model.Version    `json:"version"`
	}](t, converted)
	if answer.Artifact.ID != plan || answer.Artifact.Kind != "doc" || answer.Artifact.Role != model.ArtifactRolePlan || answer.Version.Number != 2 {
		t.Fatalf("the Markdown upload answered artifact %+v version %d; want %s as the issue's plan document, version 2",
			answer.Artifact, answer.Version.Number, plan)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, api+"/artifacts/"+plan, nil, "alice")
	if artifact := apitest.DecodeBody[roleArtifactRead](t, read); read.Code != http.StatusOK || artifact.Kind != "doc" || artifact.Role != model.ArtifactRolePlan {
		t.Fatalf("the plan reads status=%d body=%s; want kind doc and role plan", read.Code, read.Body.String())
	}
	if api == "/api/v2" {
		facts := apitest.NewestVersionFactsOf(t, apitest.DecodeBody[map[string]json.RawMessage](t, read))
		if facts.Number == nil || *facts.Number != 2 || facts.Count == nil || *facts.Count != 2 || facts.Size == nil || answer.Version.Size == nil ||
			*facts.Size != *answer.Version.Size || facts.At == nil || !facts.At.Equal(answer.Version.CreatedAt) {
			t.Fatalf("the plan's row is %s; want version 2 of 2 in latest_version, version_count, latest_version_size and "+
				"latest_version_at, written at %s storing the upload's bytes (%s)", read.Body.String(), answer.Version.CreatedAt, converted.Body.String())
		}
	}
	requireEarlierFileVersion(t, handler, plan, issue.Key, "plan-md", planType, planText)
	for _, route := range []string{"/api/v1/artifacts/" + plan, "/api/v2/artifacts/" + plan, "/api/v1/issues/" + issue.Key + "/artifacts/plan-md"} {
		second := apitest.DispatchRequest(t, handler, http.MethodGet, route+"/versions/2", nil, "alice")
		if text := apitest.DecodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, second).Markdown; second.Code != http.StatusOK || !strings.Contains(text, "plan_task") || !strings.Contains(text, "Do the work.") {
			t.Fatalf("version 2 at %s: status=%d body=%s; want the plan's Markdown", route, second.Code, second.Body.String())
		}
	}

	fileReview := apitest.SessionRequest(t, handler, http.MethodPost, reviews, map[string]any{"actor": apitest.SessionActor(), "version": 1})
	if fileReview.Code != http.StatusCreated || apitest.DecodeBody[model.ArtifactReview](t, fileReview).Version != 1 {
		t.Fatalf("a plan review of the converted plan's version 1: status=%d body=%s; want 201 a review of version 1",
			fileReview.Code, fileReview.Body.String())
	}

	if again := apitest.DispatchRequest(t, handler, http.MethodPost, uploads, map[string]any{
		"name": "plan.md", "content": markdown + "\nThe plan's second draft.\n",
		"precondition": apitest.UploadBase(t, handler, plan),
	}, "alice"); again.Code != http.StatusCreated || apitest.DecodeBody[apitest.UploadedArtifact](t, again).Version.Number != 3 {
		t.Fatalf("a later Markdown upload under plan.md: status=%d body=%s; want 201 version 3", again.Code, again.Body.String())
	}
	edited := apitest.SessionRequest(t, handler, http.MethodPost, api+"/artifacts/"+plan+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{apitest.ReplaceOp("Do the work.", "Do the work, then check it.")},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("an edit of the converted plan: status=%d body=%s; want 200", edited.Code, edited.Body.String())
	}
	apitest.WaitForArtifactVersion(t, handler, plan, 4)
	if planReviews := apitest.ListReviews(t, handler, plan); len(planReviews) != 2 ||
		slices.ContainsFunc(planReviews, func(review model.ArtifactReview) bool { return review.Version != 1 }) {
		t.Fatalf("the plan's reviews after the later writes = %+v; want the two of version 1, the approval of the file carrying nothing", planReviews)
	}
	if read := apitest.ReadApproval(t, handler, plan); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != 4 {
		t.Fatalf("the plan's approval after the later writes = %+v; want the approval of the file stale at version 4", read.Approval)
	}
	if reviewed := apitest.SessionRequest(t, handler, http.MethodPost, reviews, map[string]any{"actor": apitest.SessionActor(), "version": 2}); reviewed.Code != http.StatusCreated {
		t.Fatalf("a plan review of the converted plan's version 2: status=%d body=%s; want 201", reviewed.Code, reviewed.Body.String())
	}

	coverageRead := apitest.DispatchRequest(t, handler, http.MethodGet, api+"/issues/"+issue.Key+"/coverage", nil, "alice")
	if coverageRead.Code != http.StatusOK {
		t.Fatalf("read the coverage: status=%d body=%s", coverageRead.Code, coverageRead.Body.String())
	}
	coverage := apitest.DecodeBody[displaymodel.IssueCoverage](t, coverageRead)
	if requirement := apitest.RequirementOf(t, coverage, "r1"); !coverage.HasPlan || requirement.PlanTasks != 1 || slices.Contains(coverage.Gaps, "r1 "+documentkit.NoPlanTaskReasonForTest) {
		t.Fatalf("the coverage reads has_plan %t, r1 %+v and gaps %q; want the plan task of the plan's Markdown counted",
			coverage.HasPlan, requirement, coverage.Gaps)
	}

	file := apitest.MultipartRequest(t, handler, uploads, map[string]string{"name": "plan.md"}, "plan.txt", "text/plain", planText, "alice")
	if code, _ := testserver.RefusalOf(t, file); file.Code != http.StatusBadRequest || code != "ARTIFACT_ROLE_NAME" {
		t.Fatalf("a text/plain file under plan.md once plan-md is a document: status=%d body=%s; want 400 ARTIFACT_ROLE_NAME", file.Code, file.Body.String())
	}
}

func convertAVerificationDocumentStoredAsAPicture(t *testing.T, api string) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "A Verification document stored as a picture", apitest.RoleDocumentSpec)
	picture := apitest.PngBytes("the Verification document, drawn")
	verification := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, "verification.md", "image", "image/png", picture)

	converted := apitest.DispatchRequest(t, handler, http.MethodPost, api+"/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "verification.md", "content": apitest.CheckServing("k1", "dispatch://"+issue.Key+"/spec#b-r1"),
	}, "alice")
	answer := apitest.DecodeBody[struct {
		Artifact roleArtifactRead `json:"artifact"`
		Version  model.Version    `json:"version"`
	}](t, converted)
	if converted.Code != http.StatusCreated || answer.Artifact.ID != verification || answer.Artifact.Kind != "doc" ||
		answer.Artifact.Role != model.ArtifactRoleVerification || answer.Version.Number != 2 {
		t.Fatalf("a Markdown upload under verification.md onto the picture: status=%d body=%s; want 201 version 2 of %s, "+
			"the issue's Verification document", converted.Code, converted.Body.String(), verification)
	}
	requireEarlierFileVersion(t, handler, verification, issue.Key, "verification-md", "image/png", picture)
}

func requireEarlierFileVersion(t *testing.T, handler http.Handler, artifactID, issueKey, slug, contentType string, content []byte) {
	t.Helper()
	for _, route := range []string{"/api/v1/artifacts/" + artifactID, "/api/v2/artifacts/" + artifactID, "/api/v1/issues/" + issueKey + "/artifacts/" + slug} {
		first := apitest.DispatchRequest(t, handler, http.MethodGet, route+"/versions/1", nil, "alice")
		if first.Code != http.StatusOK || first.Header().Get("Content-Type") != contentType || !bytes.Equal(first.Body.Bytes(), content) {
			t.Fatalf("version 1 at %s: status=%d Content-Type=%q body=%q; want the %q bytes it was stored as",
				route, first.Code, first.Header().Get("Content-Type"), first.Body.String(), contentType)
		}
	}
}

func approveTheFileByPlanReview(t *testing.T, database *store.Store, deps core.Deps, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan review: %v", err)
	}
	defer tx.Rollback(ctx)
	artifact, err := core.LoadArtifactRowByIDForTest(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the plan: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return new(docs.Ledger).QueueReview(b, deps.Events, artifact, 1, "approved", docs.ReviewKindPlanReview,
			model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil, nil, func(model.ArtifactReview, model.Event) {})
	}); err != nil {
		t.Fatalf("record the plan review of the file: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the plan review: %v", err)
	}
}

func TestOnlyARoleFilesConversionNamesNoVersion(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
			issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "Role documents stored as files", apitest.RoleDocumentSpec)
			requirement := "dispatch://" + issue.Key + "/spec#b-r1"
			for _, role := range []struct{ name, markdown string }{
				{"plan.md", "# Plan\n\n" + apitest.PlanTaskServing("t1", requirement)},
				{"verification.md", "# Verification\n\n" + apitest.CheckServing("k1", requirement)},
			} {
				t.Run(role.name, func(t *testing.T) {
					file := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, role.name, "file", "text/plain; charset=utf-8", []byte("Typed in an editor.\n"))
					upload := func(markdown string) *httptest.ResponseRecorder {
						t.Helper()
						return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/artifacts",
							map[string]any{"name": role.name, "content": markdown}, "alice")
					}
					converted := upload(role.markdown)
					if converted.Code != http.StatusCreated {
						t.Fatalf("the conversion of %s, stored as a file, into a document: status=%d body=%s; want 201", role.name, converted.Code, converted.Body.String())
					}
					if answer := apitest.DecodeBody[apitest.UploadedArtifact](t, converted); answer.Artifact.ID != file || answer.Artifact.Kind != "doc" || answer.Version.Number != 2 {
						t.Fatalf("the conversion of %s answered %s; want version 2 of %s, a document", role.name, converted.Body.String(), file)
					}
					replaced := upload(role.markdown + "\nThe second draft.\n")
					want := apitest.PreconditionRequiredStatus(version)
					if code, _ := testserver.RefusalOf(t, replaced); replaced.Code != want || code != "PRECONDITION_REQUIRED" {
						t.Fatalf("a replacement of the converted %s that names no version: status=%d body=%s; want %d PRECONDITION_REQUIRED", role.name, replaced.Code, replaced.Body.String(), want)
					}
				})
			}
		})
	}
}
