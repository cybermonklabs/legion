//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const calloutListSpecTail = "\n:::callout{#c1}\n- An item.\n:::\n"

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
	apitest.UseServedBlockSchema(t)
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
	apitest.UseServedBlockSchema(t)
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
	apitest.UseServedBlockSchema(t)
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

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnApprovalTwoInstallsOvertakeStoresWhatAnApprovalWithNoneStores(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	requireSame := func(t *testing.T, approve func(t *testing.T, installs ...pmdoc.BlockSchema) (formState, int32)) {
		t.Helper()
		want, _ := approve(t)
		got, checks := approve(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1), pmdoctest.CalloutKindCreatableSince(t, 1))
		if checks < 3 {
			t.Fatalf("the write made %d schema checks, want one after its second install", checks)
		}
		if got != want {
			t.Errorf("the write two installs overtook left events, reviews and asks %+v, want those of the write with no install, %+v", got, want)
		}
	}
	for _, row := range []struct {
		route string
		send  func(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder
	}{
		{"reviews", func(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{"state": "approved"}, "alice")
		}},
		{"approval-requests", func(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": apitest.SessionActor()})
		}},
	} {
		t.Run("POST /api/v2/artifacts/{id}/"+row.route, func(t *testing.T) {
			requireSame(t, func(t *testing.T, installs ...pmdoc.BlockSchema) (formState, int32) {
				t.Helper()
				handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SpecRoots: "ACME-1", Settle: time.Hour})
				tree := testserver.SeedSpecFormTree(t, handler, database, deps)
				issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A spec judged across two installs",
					"# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record."))
				checks := apitest.InstallAtDocumentCheck(t, deps.Docs.(*docs.Service), installs...)
				apitest.RequireTaken(t, "the write", row.send(t, tree.Handler, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/"+row.route), http.StatusCreated)
				return readFormState(t, database, issue.Key), checks.Load()
			})
		})
	}
	t.Run("POST /api/v2/issues/{key}/parent-approvals", func(t *testing.T) {
		requireSame(t, func(t *testing.T, installs ...pmdoc.BlockSchema) (formState, int32) {
			t.Helper()
			f := testserver.NewParentApprovalFixture(t)
			child := f.Child(t, f.ParentRequirementRef())
			checks := apitest.InstallAtDocumentCheck(t, f.Rig.Deps.Docs.(*docs.Service), installs...)
			apitest.RequireTaken(t, "the parent's approval", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
				"spec_version": 1, "divides": map[string]string{"read-title": f.ParentRequirementRef()},
			}), http.StatusCreated)
			return readFormState(t, f.Rig.Database, child.Key), checks.Load()
		})
	})
}
