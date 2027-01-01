//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	conversionAskWords = "Which store holds the corpus?"
	conversionAsk      = ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n" + conversionAskWords + "\n\n- Postgres: The one we run\n- Files: A directory\n:::\n"
	conversionSpec     = "# Plan\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n" +
		":::requirement{#r2}\nA reader names the database a reading came from.\n:::\n\n" + conversionAsk
)

type conversionFixture struct {
	issueKey, specID, askID string
	approval                model.ArtifactReview
}

func approvedConversionSpec(t *testing.T, handler http.Handler, title string) conversionFixture {
	t.Helper()
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": title, "spec": conversionSpec, "force": true, "actor": apitest.SessionActor(),
	})
	apitest.RequireAgentWrite(t, "the agent's issue "+title, created, http.StatusCreated)
	issue := apitest.DecodeBody[model.Issue](t, created)
	asks := apitest.ReadingAsksOpened(t, handler, issue.Key, map[string]string{"a1": conversionAskWords})
	testserver.AgentEdit(t, handler, issue.PrimaryArtifactID, 2, map[string]string{
		"op": "insert", "after": "end",
		"markdown": "## Decisions\n\nThe decisions this spec rests on are in dispatch://" + issue.Key + "/artifact/decisions-md.",
	})
	apitest.AnswerDecisionBlock(t, handler, asks["a1"], "alice", []string{"Postgres"}, "Postgres, the database we back up.", nil)
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 3)
	approval := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	return conversionFixture{issueKey: issue.Key, specID: issue.PrimaryArtifactID, askID: asks["a1"], approval: approval}
}

func TestTheConversionCarriesTheApprovalAcrossTheShapedPointersItGivesAnAsk(t *testing.T) {
	t.Parallel()
	handler, database, service := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "TEST project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	converted := approvedConversionSpec(t, handler, "The conversion's spec")
	apitest.SeedDecisionsDocument(t, database, service, converted.issueKey, "# Decisions\n\n"+
		"## Which store holds the corpus\n\nThe person chose Postgres, and we read it as the database we already back up. "+
		"This shapes dispatch://"+converted.issueKey+"/spec#b-r1 and dispatch://"+converted.issueKey+"/spec#b-r2. "+
		"Decided in dispatch://"+converted.issueKey+"/ask/"+converted.askID+".\n\n"+
		"## The census runs first\n\nThe census reads the corpus before any view of it.\n")
	step := docs.NewDecisionStep(database, "", nil)
	step.UseDocuments(service)
	pass, err := step.RestoreAndConvert(context.Background(), "TEST", true, false)
	done, failed := pass.Done, pass.Failed
	if err != nil || len(failed) > 0 || len(done) != 1 {
		t.Fatalf("the conversion answered %+v, %+v, %v, want the one issue converted", done, failed, err)
	}
	if done[0].SpecVersion != converted.approval.Version+1 || done[0].Readings != 1 || done[0].Decisions != 1 || !done[0].Retired {
		t.Fatalf("the conversion did %+v, want one version of the spec, one reading, one decision and the document retired", done[0])
	}
	stored := testserver.VersionMarkdown(t, handler, converted.specID, done[0].SpecVersion)
	pointers := `shaped="dispatch://` + converted.issueKey + `/spec#b-r1 dispatch://` + converted.issueKey + `/spec#b-r2"`
	for _, want := range []string{pointers, ":::reading{", "we read it as the database we already back up", ":::decision{", "The census reads the corpus"} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the converted version reads\n%s\nwant it holding %q", stored, want)
		}
	}
	if strings.Contains(stored, "artifact/decisions-md") {
		t.Fatalf("the converted version still holds the pointer line:\n%s", stored)
	}
	got := apitest.ReadApproval(t, handler, converted.specID)
	if got.Approval == nil || got.Approval.State != "approved" || got.Approval.Version == nil ||
		*got.Approval.Version != got.Approval.LatestVersion || got.Approval.LatestVersion != done[0].SpecVersion {
		t.Fatalf("GET /api/v1/artifacts/%s answers %+v, want the conversion's version %d approved, carried from the person's approval of version %d",
			converted.specID, got.Approval, done[0].SpecVersion, converted.approval.Version)
	}
	carried := apitest.DocumentReviews(t, handler, converted.specID)[0]
	want := fmt.Sprintf("Carried forward from the approval of version %d: ", converted.approval.Version)
	if carried.Reason == nil || !strings.HasPrefix(*carried.Reason, want) || !strings.Contains(*carried.Reason, "the spec nodes its answered asks shaped") {
		t.Fatalf("the carried review is %+v, want its reason opening %q and naming the shaped pointers", carried, want)
	}
	t.Logf("the conversion's version %d reads approved, carried from version %d: %s", done[0].SpecVersion, converted.approval.Version, *carried.Reason)

	uploaded := approvedConversionSpec(t, handler, "The agent's upload of the pointers")
	markdown := testserver.DocumentMarkdown(t, handler, uploaded.specID)
	opener := `:::ask{#a1 urgency="med" multiple="false"`
	if !strings.Contains(markdown, opener) {
		t.Fatalf("the approved spec reads\n%s\nwant its ask opening %q", markdown, opener)
	}
	written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+uploaded.issueKey+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md",
		"content":      strings.Replace(markdown, opener, opener+` shaped="dispatch://`+uploaded.issueKey+`/spec#b-r1 dispatch://`+uploaded.issueKey+`/spec#b-r2"`, 1),
		"precondition": apitest.UploadBase(t, handler, uploaded.specID),
	})
	advice := testserver.AdviceFromResponse(t, written.Code, written.Body.String())
	apitest.WaitForArtifactVersion(t, handler, uploaded.specID, uploaded.approval.Version+1)
	testserver.RequireSupersededByTheWrite(t, handler, apitest.ReadingFixture{IssueKey: uploaded.issueKey, ArtifactID: uploaded.specID, Approval: uploaded.approval}, advice,
		"an agent's upload of the shaped pointers alone")
	t.Logf("an agent's upload of the same pointers supersedes the person's approval of version %d", uploaded.approval.Version)
}
