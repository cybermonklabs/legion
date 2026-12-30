//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// A document of this many paragraphs is over the bound of the server under test, so its write leaves
// its block index to the pass, which the test runs itself.
const paragraphsOverTheIndexBound = 20

func paragraphsOverTheBound() string {
	return "\n" + strings.Repeat("A line of its own.\n\n", paragraphsOverTheIndexBound)
}

func TestAnAnswerNamesTheDocumentsWhoseIndexIsOwed(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: paragraphsOverTheIndexBound})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Owed", apitest.TwoRequirements)
	owner, spec := "/api/v1/issues/"+issue.Key, "dispatch://"+issue.Key+"/spec"
	upload := func(name, text string) string {
		t.Helper()
		return apitest.UploadDocument(t, handler, owner, name, text).Artifact.ID
	}
	tree := func(query string, status int) *displaymodel.IndexOwed {
		t.Helper()
		path := "/api/v2/issues/" + issue.Key + "/tree" + query
		return apitest.DecodeBody[displaymodel.IssueTreeRead](t,
			apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), status)).IndexOwed
	}
	branch := func(id string) string { return "?branch=" + url.QueryEscape(id) }

	type owed struct{ coverage, approval, tree, requirement, plan []string }
	want := func(when string, want owed, gaps ...string) {
		t.Helper()
		coverage := apitest.ReadCoverage(t, handler, issue.Key)
		approval := apitest.RequestSpecApproval(t, handler, issue.PrimaryArtifactID)
		for _, answer := range []struct {
			name string
			owed *displaymodel.IndexOwed
			want []string
		}{
			{"the coverage", coverage.IndexOwed, want.coverage},
			{"the approval request", approval.IndexOwed, want.approval},
			{"the tree", tree("", http.StatusOK), want.tree},
			{"the branch of r1", tree(branch(issue.Key+"/spec#r1"), http.StatusOK), want.requirement},
		} {
			if got := apitest.OwedSlugs(answer.owed); !slices.Equal(got, answer.want) || answer.owed != nil && (len(got) == 0 || answer.owed.More != 0) {
				t.Errorf("%s, %s names %+v as behind, want %v", when, answer.name, answer.owed, answer.want)
			}
		}
		if want.plan == nil {
			apitest.RequireRefusedNaming(t, when+", the Plan",
				apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/tree?view=plan", nil, "alice"),
				http.StatusConflict, "BLOCK_INDEX_OWED")
		} else if got := apitest.OwedSlugs(tree("?view=plan", http.StatusOK)); !slices.Equal(got, want.plan) {
			t.Errorf("%s, the Plan names %v as behind, want %v", when, got, want.plan)
		}
		if !slices.Equal(coverage.Gaps, append([]string{}, gaps...)) {
			t.Errorf("%s, the gaps are %q, want %q", when, coverage.Gaps, gaps)
		}
	}

	verification := upload("verification.md", apitest.CheckServing("k1", spec+"#b-r1"))
	upload("plan.md", apitest.PlanTaskServing("t1", spec+"#b-r1"))
	want("with every index complete", owed{plan: []string{}}, "r2 has no check", "r2 has no plan task")

	upload("notes.md", paragraphsOverTheBound())
	want("with an owed document that holds no check and no plan task",
		owed{tree: []string{"notes-md"}, plan: []string{}}, "r2 has no check", "r2 has no plan task")
	if got := apitest.OwedSlugs(tree(branch(issue.Key+"/notes-md"), http.StatusOK)); !slices.Equal(got, []string{"notes-md"}) {
		t.Errorf("the branch of notes.md names %v as behind, want itself", got)
	}

	upload("plan.md", apitest.PlanTaskServing("t1", spec+"#b-r1")+"\n"+apitest.PlanTaskServing("t2", spec+"#b-r2")+paragraphsOverTheBound())
	want("with an owed plan", owed{coverage: []string{"plan-md"}, tree: []string{"notes-md", "plan-md"}}, "r2 has no check", "r2 has no plan task")

	testserver.AgentEdit(t, handler, verification, 2, map[string]string{
		"op": "insert", "markdown": apitest.CheckServing("k2", spec+"#b-r2") + paragraphsOverTheBound(), "after": "end",
	})
	want("after an agent's edit over the limit", owed{
		coverage: []string{"plan-md", "verification-md"}, approval: []string{"verification-md"},
		tree: []string{"notes-md", "plan-md", "verification-md"}, requirement: []string{"verification-md"},
	}, "r2 has no check", "r2 has no plan task")

	testserver.ReconcileBlockIndexPass(t, deps)
	apitest.RequireIndexedAt(t, database, verification, 2)
	want("after the pass", owed{plan: []string{}})

	upload("spec.md", apitest.TwoRequirements+"\n:::requirement{#r3}\nA closed issue lists none.\n:::\n"+paragraphsOverTheBound())
	behind := []string{"spec"}
	want("with an owed spec", owed{coverage: behind, approval: behind, tree: behind, requirement: behind, plan: behind},
		"r3 has no check", "r3 has no plan task")
}

func TestAnAnswerCountsTheOwedDocumentsThatItDoesNotName(t *testing.T) {
	t.Parallel()
	const documents, named = 22, 20
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: paragraphsOverTheIndexBound})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Many owed", apitest.TwoRequirements)
	for number := range documents {
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, fmt.Sprintf("checks-%02d.md", number),
			apitest.CheckServing("k1", "dispatch://"+issue.Key+"/spec#b-r1")+paragraphsOverTheBound())
	}
	owed := apitest.ReadCoverage(t, handler, issue.Key).IndexOwed
	if owed == nil || len(owed.Documents) != named || owed.More != documents-named {
		t.Fatalf("with %d documents behind, the coverage names %+v, want %d of them and a count of the other %d", documents, owed, named, documents-named)
	}
	if first := owed.Documents[0]; first.Slug != "checks-00-md" || first.Issue != issue.Key || first.ArtifactID == "" {
		t.Errorf("the first document that the coverage names is %+v, want checks-00-md of %s with its id", first, issue.Key)
	}
	for range documents/named + 1 {
		testserver.ReconcileBlockIndexPass(t, deps)
	}
	if after := apitest.ReadCoverage(t, handler, issue.Key); after.IndexOwed != nil || apitest.RequirementOf(t, after, "r1").Checks != documents {
		t.Errorf("after the passes, the coverage is %+v, want %d checks of r1 and no document behind", after, documents)
	}
}
