//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The server under test leaves the block index of a document of more blocks to the pass, which the
// test runs itself.
const blockIndexBound = 20

func paragraphsOverTheBound() string {
	return "\n" + strings.Repeat("A line of its own.\n\n", blockIndexBound+1)
}

func TestAnAnswerNamesTheDocumentsWhoseIndexIsOwed(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockIndexBound})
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

// A document that the reader may not see is counted as behind, and its name, its issue and its id stay out.
func TestAHiddenOwedDocumentIsCountedAndNotNamed(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockIndexBound})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Hidden", apitest.TwoRequirements)
	uploaded := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "secret-name.md",
		apitest.CheckServing("k1", "dispatch://"+issue.Key+"/spec#b-r1")+paragraphsOverTheBound())
	read := func(path, who string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, who)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, who, answer.Code, answer.Body.String())
		}
		return answer.Body.String()
	}
	coverage, tree := "/api/v1/issues/"+issue.Key+"/coverage", "/api/v2/issues/"+issue.Key+"/tree"
	for _, path := range []string{coverage, tree} {
		if body := read(path, "bob"); !strings.Contains(body, "secret-name-md") {
			t.Fatalf("before the document is hidden, %s does not name it: %s", path, body)
		}
	}
	apitest.WithHiddenDocument(t, database, issue.Key+"/secret-name-md", func() {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, coverage, nil, "bob")
		owed := apitest.DecodeBody[displaymodel.IssueCoverage](t, answer).IndexOwed
		if owed == nil || len(owed.Documents) != 0 || owed.More != 1 {
			t.Errorf("the coverage answers bob %+v, want no document named and one counted", owed)
		}
		for _, path := range []string{coverage, tree} {
			body := read(path, "bob")
			for _, secret := range []string{"secret-name", uploaded.Artifact.ID} {
				if strings.Contains(body, secret) {
					t.Errorf("%s tells bob %q of a document that he may not see", path, secret)
				}
			}
		}
	})
}

// Nobody waits for the lock of an issue that does not exist yet, so the links of its spec leave none of the
// index to the pass. The same text in another document of the issue does.
func TestTheSpecOfANewIssueIsIndexedWholeWithManyLinks(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockIndexBound})
	first := apitest.CreateInteractionIssue(t, handler, "MANY", "Cited", "The first issue.")
	text := strings.Repeat("A line that cites dispatch://"+first.Key+" and dispatch://"+first.Key+"/spec.\n\n", blockIndexBound)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
		map[string]string{"project": "MANY", "title": "Many links", "spec": text}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue with many links: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", text)

	path := "/api/v2/issues/" + issue.Key + "/tree"
	answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t,
		apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
	if got := apitest.OwedSlugs(answer.IndexOwed); !slices.Equal(got, []string{"notes-md"}) {
		t.Errorf("the tree names %v as behind, want the upload alone", got)
	}
	apitest.RequireIndexedAt(t, database, issue.PrimaryArtifactID, 1)
}

func TestTheDecisionsNameTheDocumentsWhoseQuestionsTheyCanLack(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockIndexBound})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Questions", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	testserver.AgentEdit(t, handler, issue.PrimaryArtifactID, 2, map[string]string{
		"op": "insert", "after": "end", "markdown": ":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich of the two?\n\n- One: The first.\n- Two: The second.\n:::\n" + paragraphsOverTheBound(),
	})
	decided := apitest.UploadDocument(t, handler, owner, "decided.md", ":::decision{#d1}\nOne region.\n:::\n"+paragraphsOverTheBound()).Artifact.ID
	notes := apitest.UploadDocument(t, handler, owner, "notes.md", "No question stands here.\n"+paragraphsOverTheBound()).Artifact.ID
	testwait.Eventually(t, "the question of the spec to open", func() bool {
		var opened bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from asks where issue_key = $1 and block_id = 'q1')`, issue.Key).Scan(&opened); err != nil {
			t.Fatalf("read the question of the spec: %v", err)
		}
		return opened
	})

	type answer struct {
		OpenQuestions []struct{}              `json:"open_questions"`
		IndexOwed     *displaymodel.IndexOwed `json:"index_owed"`
	}
	v1, marks, v2 := owner+"/decisions", owner+"/decisions?view=spec-marks", "/api/v2/issues/"+issue.Key+"/decisions?include=open_questions"
	read := func(path, who string) answer {
		t.Helper()
		return apitest.DecodeBody[answer](t, apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, who), http.StatusOK))
	}
	for _, path := range []string{v1, marks, v2} {
		if got := read(path, "alice"); !slices.Equal(apitest.OwedSlugs(got.IndexOwed), []string{"decided-md", "spec"}) || got.IndexOwed.More != 0 {
			t.Errorf("before the pass, GET %s names %+v as behind, want decided-md and the spec", path, got.IndexOwed)
		}
	}
	apitest.WithHiddenDocument(t, database, issue.Key+"/decided-md", func() {
		if got := read(v1, "bob"); !slices.Equal(apitest.OwedSlugs(got.IndexOwed), []string{"spec"}) || got.IndexOwed.More != 1 {
			t.Errorf("with decided.md hidden from bob, GET %s names %+v as behind, want the spec and a count of one more", v1, got.IndexOwed)
		}
	})

	testserver.ReconcileBlockIndexPass(t, deps)
	for _, artifact := range []string{issue.PrimaryArtifactID, decided, notes} {
		if apitest.BlockIndexVersion(t, database, artifact) == nil {
			t.Fatalf("one pass left the index of %s owed", artifact)
		}
	}
	for _, path := range []string{v1, v2} {
		if got := read(path, "alice"); got.IndexOwed != nil || len(got.OpenQuestions) != 1 {
			t.Errorf("after the pass, GET %s answers %+v, want the question and no document behind", path, got)
		}
	}
}

func TestTheBranchOfARequirementNamesTheOwedDocumentThatHoldsItsCheckElsewhere(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockIndexBound})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Two places", apitest.TwoRequirements)
	owner, address := "/api/v1/issues/"+issue.Key, "dispatch://"+issue.Key
	apitest.UploadDocument(t, handler, owner, "notes.md", ":::requirement{#r9}\nThe notes ask for more.\n:::\n")
	apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CheckServing("k1", address+"/spec#b-r1 "+address+"/artifact/notes-md#b-r9"))
	want := func(when string, check bool, documents ...string) {
		t.Helper()
		path := "/api/v2/issues/" + issue.Key + "/tree?branch=" + url.QueryEscape(issue.Key+"/spec#r1")
		response := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
		held := strings.Contains(response.Body.String(), issue.Key+"/verification-md#k1")
		if owed := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response).IndexOwed; held != check || !slices.Equal(apitest.OwedSlugs(owed), documents) {
			t.Errorf("%s, the branch of r1 holds the check: %t, and names %+v as behind; want %t and %v", when, held, owed, check, documents)
		}
	}
	want("while the check serves two requirements", false)
	apitest.UploadDocument(t, handler, owner, "notes.md", paragraphsOverTheBound())
	want("with the deletion of the other one not indexed", false, "notes-md")
	testserver.ReconcileBlockIndexPass(t, deps)
	want("after the pass", true)
}

func TestATargetInADocumentWhoseIndexIsOwedIsNotGone(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockIndexBound})
	issue := apitest.CreateInteractionIssue(t, handler, "COV", "Targets", apitest.TwoRequirements)
	owner, notes, spec := "/api/v1/issues/"+issue.Key, "dispatch://"+issue.Key+"/artifact/notes-md#b-", "dispatch://"+issue.Key+"/spec#b-"
	callout := func(id, words string) string { return ":::callout{#" + id + "}\n" + words + "\n:::\n\n" }
	apitest.UploadDocument(t, handler, owner, "notes.md", callout("reworded", "The old words.")+callout("same", "The same words."))
	apitest.UploadDocument(t, handler, owner, "notes.md",
		callout("reworded", "The new words.")+callout("same", "The same words.")+callout("added", "The added words.")+paragraphsOverTheBound())

	type target struct {
		words      string
		gone, owed bool
	}
	references := []string{notes + "same", notes + "reworded", notes + "added", notes + "mistyped", spec + "r1", spec + "mistyped"}
	read := func(when, login string, want ...target) {
		t.Helper()
		for _, route := range testserver.ReferenceTargetsRoutes {
			_, members, _ := route.Read(t, handler, references, apitest.ListReadOptions{Login: login, Trees: true})
			for index, member := range members {
				want := want[index]
				if member.Gone != want.gone || member.IndexOwed != want.owed || !strings.Contains(member.Name, want.words) ||
					(member.Name == "") != (want.words == "") || (member.TextTree == nil) != (want.words == "") {
					t.Errorf("%s, %s answers %s %s as %+v, want %+v", when, route.Path, login, references[index], member, want)
				}
			}
		}
	}
	same, requirement, unknown := references[:1], target{words: "lists every open ask"}, target{gone: true}
	read("before the pass", "alice",
		target{words: "The same words.", owed: true}, target{words: "The old words.", owed: true}, target{owed: true}, target{owed: true}, requirement, unknown)
	apitest.WithHiddenDocument(t, database, issue.Key+"/notes-md", func() {
		read("while the document is hidden", "bob", unknown, unknown, unknown, unknown, requirement, unknown)
	})
	etags := map[string]string{}
	for _, route := range testserver.ReferenceTargetsRoutes {
		response, _, _ := route.Read(t, handler, same, apitest.ListReadOptions{})
		etags[route.Path] = apitest.ListETagOf(t, response, route.Path)
	}

	testserver.ReconcileBlockIndexPass(t, deps)
	read("after the pass", "alice",
		target{words: "The same words."}, target{words: "The new words."}, target{words: "The added words."}, unknown, requirement, unknown)
	for _, route := range testserver.ReferenceTargetsRoutes {
		if response, _, _ := route.Read(t, handler, same, apitest.ListReadOptions{Etag: etags[route.Path]}); response.Code != http.StatusOK {
			t.Errorf("%s answers status %d to the ETag of an answer with the mark, want 200 without it", route.Path, response.Code)
		}
	}
}

func TestAnAnswerCountsTheOwedDocumentsThatItDoesNotName(t *testing.T) {
	t.Parallel()
	const documents, named = 22, 20
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockIndexBound})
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
