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

// Each row leaves one document of the child, or an approved version that it is judged by, in a state that no
// approval can be recorded of. The refusal says which, and what the architect does next. A request for both
// documents is told of both, unless a person asked for changes to the other one: a person must then decide first.
func TestAParentApprovalThatRecordsNothingSaysTheReasonAndTheNextStep(t *testing.T) {
	t.Parallel()
	const (
		saveNew   = "Save a new version of it as Markdown, then review and approve that version."
		askPerson = "Ask a person to approve a version of it that Dispatch can read, with dispatch request-approval. Then send this approval again."
		later     = "Send the approval again in a minute."
		unread    = "the stored version cannot be read."
		outside   = "outside the schema"
	)
	type judged struct {
		name, block, text, without, otherWithout string
		version, links                           string
		mapped                                   map[string]string
		parent                                   string
		absent                                   apicode.Code
		saysAbsent                               []string
	}
	type damage func(t *testing.T, f *testserver.ParentApprovalFixture, issue, id string, document judged)
	seed := func(what, query string) damage {
		return func(t *testing.T, f *testserver.ParentApprovalFixture, _, id string, _ judged) {
			t.Helper()
			apitest.SeedExec(t, f.Rig.Database, what, query, id)
		}
	}
	stored := func(text func(document judged) string) damage {
		return func(t *testing.T, f *testserver.ParentApprovalFixture, _, id string, document judged) {
			t.Helper()
			apitest.SeedExec(t, f.Rig.Database, "the text of the stored version", `
				update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, id, text(document))
		}
	}
	deep := stored(func(judged) string { return strings.Repeat("> ", 1000) + "deep\n" })
	twice := stored(func(document judged) string { return document.text + "\n" + document.text })
	newer := func(t *testing.T, f *testserver.ParentApprovalFixture, _, id string, _ judged) {
		t.Helper()
		apitest.StoreDeclaredVersion(t, f.Rig.Database, id, 1, apitest.DeclaredVariant{Name: "a version from a newer build", Unknown: true})
	}
	rows := []struct {
		name   string
		of     string
		make   damage
		code   apicode.Code
		says   []string
		absent bool
	}{
		{name: "it is deleted", of: "child", absent: true, make: seed("a removed document", `
			insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`)},
		{name: "it is a file", of: "child", absent: true, make: seed("a file in the document's place", `update artifacts set kind = 'file', is_primary = false, role = null where id = $1::uuid`)},
		{name: "it is of another project", of: "child", absent: true, make: seed("the document's project", `update artifacts set project_key = 'OTHER' where id = $1::uuid`)},
		{name: "it has no stored version", of: "child", make: seed("a document with no version", `delete from artifact_versions where artifact_id = $1::uuid`),
			code: apicode.NoVersion, says: []string{"has no stored version", "Write it, then review and approve the version that Dispatch stores."}},
		{name: "it is at another version", of: "child", make: func(t *testing.T, f *testserver.ParentApprovalFixture, issue, _ string, document judged) {
			t.Helper()
			apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+issue, document.name, "# Second\n\n"+document.text)
		}, code: apicode.ReviewVersionMoved, says: []string{"is at version 2. Review that version first."}},
		{name: "its version is damaged", of: "child", make: seed("a version stored as the change of a version that is gone", `
			with form as (
				insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
				select id, 2, 2, '[]'::jsonb, sha256(''), 0 from artifact_versions where artifact_id = $1::uuid and number = 1
				on conflict (version_id) do update set text_form = excluded.text_form, delta_base = excluded.delta_base,
					delta = excluded.delta, text_sha256 = excluded.text_sha256, text_length = excluded.text_length
				returning version_id)
			update artifact_versions v set markdown = null from form where v.id = form.version_id`),
			code: apicode.DocumentUnloadable, says: []string{"version 1", unread, saveNew}},
		{name: "its version has no text, no form and no file", of: "child", make: seed("a version of which nothing is left", `
			with form as (delete from artifact_version_forms f using artifact_versions v
				where v.artifact_id = $1::uuid and v.number = 1 and f.version_id = v.id)
			update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1::uuid and number = 1`),
			code: apicode.DocumentUnloadable, says: []string{"version 1", unread, saveNew}},
		{name: "its version is a file", of: "child", make: seed("a version stored as a file", `
			update artifact_versions set markdown = null, content = 'a', mime = 'text/plain', size = 1, sha256 = encode(sha256('a'), 'hex')
			where artifact_id = $1::uuid and number = 1`),
			code: apicode.NotDocument, says: []string{"version 1", "the stored version has no Markdown.", saveNew}},
		{name: "its version is outside the schema", of: "child", make: deep, code: apicode.DocSchema, says: []string{"version 1", outside, saveNew}},
		{name: "two of its blocks have one id", of: "child", make: twice, code: apicode.DocSchema, says: []string{"version 1", "needs a distinct block ID.", saveNew}},
		{name: "one of its blocks has no id", of: "child", make: stored(func(document judged) string { return document.without }),
			code: apicode.DocSchema, says: []string{"version 1", "needs a distinct block ID.", saveNew}},
		{name: "a block of the other kind has no id", of: "child", make: stored(func(document judged) string { return document.text + "\n" + document.otherWithout }),
			code: apicode.DocSchema, says: []string{"version 1", "needs a distinct block ID.", saveNew}},
		{name: "a callout before its block has the block's id", of: "child", make: stored(func(document judged) string {
			return apitest.BoundCallout(document.block) + "\n" + document.text
		}), code: apicode.DocSchema, says: []string{"version 1", "needs a distinct block ID.", saveNew}},
		{name: "its version comes from a newer build", of: "child", make: newer, code: apicode.DocNewerContent, says: []string{"version 1", later}},
		{name: "its approved version is outside the schema", of: "approved child", make: deep, code: apicode.DocSchema, says: []string{"version 1", outside, askPerson}},
		{name: "two blocks of its approved version have one id", of: "approved child", make: twice, code: apicode.DocSchema, says: []string{"version 1", "needs a distinct block ID.", askPerson}},
		{name: "the parent's approved version comes from a newer build", of: "parent", make: newer, code: apicode.DocNewerContent, says: []string{"version 1", later}},
		{name: "the parent's approved version is outside the schema", of: "parent", make: deep, code: apicode.DocSchema, says: []string{"version 1", outside, askPerson}},
		{name: "two blocks of the parent's approved version have one id", of: "parent", make: twice, code: apicode.DocSchema, says: []string{"version 1", "needs a distinct block ID.", askPerson}},
	}
	for _, kind := range []string{"spec", "Verification"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewParentApprovalFixture(t)
			apitest.CreateTestProject(t, f.Rig.Handler, "OTHER")
			requirement := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n", f.ParentRequirementRef())
			check := f.Check("carried", apitest.ParentApprovalReadCheck)
			requirementWithout, checkWithout := strings.Replace(requirement, "#read-title", "", 1), strings.Replace(check, "#carried ", "", 1)
			broken := judged{"spec.md", "read-title", requirement, requirementWithout, checkWithout, "spec_version", "divides", map[string]string{"read-title": f.ParentRequirementRef()},
				f.Parent.PrimaryArtifactID, apicode.ArtifactNotFound,
				[]string{"has no spec document to review", "Write spec.md and review it first, or leave out spec_version."}}
			beside := judged{"verification.md", "carried", check, checkWithout, requirementWithout, "verification_version", "carries", map[string]string{"carried": f.ParentCheckRef()},
				f.ParentVerification, apicode.NoVerificationDocument,
				[]string{"has no Verification document to review", "Write verification.md and review it first, or leave out verification_version."}}
			if kind == "Verification" {
				broken, beside = beside, broken
			}
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					child := f.Child(t, f.ParentRequirementRef())
					id, other := child.PrimaryArtifactID, f.Verification(t, child.Key, check).Artifact.ID
					if kind == "Verification" {
						id, other = other, id
					}
					testserver.AwaitSettled(t, f.Rig.Database, id, other)
					damaged, version := id, 1
					switch row.of {
					case "parent":
						damaged = broken.parent
					case "approved child":
						apitest.ReviewDocument(t, f.Rig.Handler, id, "alice", "approved", "")
						version = apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+child.Key, broken.name, "# Title\n\n"+broken.text).Version.Number
					}
					row.make(t, f, child.Key, damaged, broken)
					code, says := row.code, append([]string{damaged}, row.says...)
					if row.absent {
						code, says = broken.absent, broken.saysAbsent
					}
					input := map[string]any{broken.version: version, broken.links: broken.mapped}
					requireUnrecordedParentApproval(t, f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), code, says...)
					input[beside.version], input[beside.links] = 1, beside.mapped
					requireUnrecordedParentApproval(t, f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input), code,
						append(says, fmt.Sprintf("%s (document %s) is at version 1, and Dispatch can read that version.", beside.name, other))...)
					apitest.ReviewDocument(t, f.Rig.Handler, other, "alice", "changes_requested", "Keep this change for a person to review.")
					sentBack := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, input)
					if code, reason := testserver.RefusalOf(t, sentBack); code != apicode.ParentApprovalNeedsPerson.Name() || !strings.Contains(reason, other) {
						t.Errorf("beside a document that a person sent back, the approval answered %d %s, want %s for that document", sentBack.Code, sentBack.Body, apicode.ParentApprovalNeedsPerson.Name())
					}
					var recorded int
					if err := f.Rig.Database.Pool.QueryRow(t.Context(), `
						select count(*) from artifact_reviews where artifact_id in ($1::uuid, $2::uuid) and parent_issue_key is not null`, id, other).Scan(&recorded); err != nil || recorded != 0 {
						t.Errorf("the refused approvals left %d reviews by the parent, %v", recorded, err)
					}
				})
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
