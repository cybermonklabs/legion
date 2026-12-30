//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const calloutListSpecTail = "\n:::callout{#c1}\n- An item.\n:::\n"

func useServedBlockSchema(t *testing.T) {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	pmdoctest.UseBlockSchema(t, schema)
}

func installParagraphsOnlyCalloutsAtFirstWriteCheck(t *testing.T, service *docs.Service) *bool {
	t.Helper()
	installed := new(bool)
	service.OnWriteSchemaCheckForTest(func() {
		if !*installed {
			*installed = true
			if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
				t.Errorf("install the schema whose callout holds paragraphs alone: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	return installed
}

func requireApprovalRefusedUnderTheInstall(t *testing.T, handler http.Handler, response *httptest.ResponseRecorder, artifactID, what string, installed bool) {
	t.Helper()
	if !installed {
		t.Fatalf("%s ran no write schema check, so no install landed during its judgment", what)
	}
	if response.Code == http.StatusCreated || response.Code >= http.StatusInternalServerError {
		t.Errorf("%s judged across a tightening install answered %d %s, want no approval taken and no internal error", what, response.Code, response.Body.String())
	}
	if reviews := apitest.ListReviews(t, handler, artifactID); len(reviews) != 0 {
		t.Errorf("%s judged across a tightening install stored the reviews %+v, want none", what, reviews)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAPersonsApprovalATighteningInstallOvertakesIsJudgedUnderTheInstalledSchema(t *testing.T) {
	useServedBlockSchema(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SpecRoots: "ACME-1", Settle: time.Hour})
	tree := testserver.SeedSpecFormTree(t, handler, database, deps)
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A spec judged across an install",
		"# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record.")+calloutListSpecTail)
	installed := installParagraphsOnlyCalloutsAtFirstWriteCheck(t, deps.Docs.(*docs.Service))
	response := apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", "")
	requireApprovalRefusedUnderTheInstall(t, tree.Handler, response, issue.PrimaryArtifactID, "the person's approval", *installed)
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAParentApprovalATighteningInstallOvertakesIsJudgedUnderTheInstalledSchema(t *testing.T) {
	useServedBlockSchema(t)
	f := testserver.NewParentApprovalFixture(t)
	child := apitest.AsOfIssue(t, f.Rig.Handler, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Read the archive title",
		"spec": fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n%s",
			f.ParentRequirementRef(), calloutListSpecTail),
		"parent": f.Parent.Key, "assignee": "alice",
	})
	installed := installParagraphsOnlyCalloutsAtFirstWriteCheck(t, f.Rig.Deps.Docs.(*docs.Service))
	response := f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "divides": map[string]string{"read-title": f.ParentRequirementRef()},
	})
	requireApprovalRefusedUnderTheInstall(t, f.Rig.Handler, response, child.PrimaryArtifactID, "the parent's approval", *installed)
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnApprovalRequestATighteningInstallOvertakesIsJudgedAgainBeforeOpeningAnAsk(t *testing.T) {
	useServedBlockSchema(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SpecRoots: "ACME-1", Settle: time.Hour})
	tree := testserver.SeedSpecFormTree(t, handler, database, deps)
	spec := "# Spec\n\n" + apitest.FormRequirement("clean", "Dispatch shows each record.") + calloutListSpecTail
	accepted := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A request with no install", spec)
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, accepted.PrimaryArtifactID, nil))
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A request judged across an install", spec)
	before := readFormState(t, database, issue.Key)
	installed := installParagraphsOnlyCalloutsAtFirstWriteCheck(t, deps.Docs.(*docs.Service))
	response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
	if response.Code != http.StatusConflict || apitest.DecodeBody[core.SpecFormError](t, response).Code != "SPEC_FORM" {
		t.Fatalf("the approval request across a tightening install answered %d %s, want 409 SPEC_FORM", response.Code, response.Body.String())
	}
	if !*installed {
		t.Fatal("the approval request ran no schema check during its judgment")
	}
	if after := readFormState(t, database, issue.Key); after != before {
		t.Errorf("the refused approval request changed events, reviews or asks from %+v to %+v", before, after)
	}
}
