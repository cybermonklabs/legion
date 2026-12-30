//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	newDocumentName    = "csv-fix-plan.md"
	newDocumentContent = "# CSV fix plan\n\nSplit the export into pages of 500 cards.\n"
	newDocumentWords   = "write a short plan for the CSV fix"
)

type newDocumentFixture struct {
	testserver.CommandWitness
	issue string
}

func seedNewDocument(t *testing.T) newDocumentFixture {
	t.Helper()
	w := newHeaderCommandWitness(t)
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "CSV export times out", "# CSV export\n\nIt times out.\n")
	return newDocumentFixture{CommandWitness: w, issue: issue.Key}
}

func newDocumentChange(t *testing.T, owner, key string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: "dispatch_artifact", Arguments: apitest.CommandJSON(t, map[string]string{
		owner: key, "name": newDocumentName, "content": newDocumentContent, "summary": "A plan for the CSV fix.",
	})}
}

func (f newDocumentFixture) documents(t *testing.T, path string) map[string]core.ArtifactV2ForTest {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, path+"?limit=50", nil, "")
	apitest.RequireCommandStatus(t, "list the documents", res, http.StatusOK)
	found := map[string]core.ArtifactV2ForTest{}
	for _, artifact := range apitest.DecodeBody[core.PageForTest[core.ArtifactV2ForTest]](t, res).Items {
		found[artifact.Name] = artifact
	}
	return found
}

func (f newDocumentFixture) markdown(t *testing.T, id string) string {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v2/artifacts/"+url.PathEscape(id)+"?include=text", nil, "")
	apitest.RequireCommandStatus(t, "read the new document", res, http.StatusOK)
	return *apitest.DecodeBody[core.ArtifactV2ForTest](t, res).Markdown
}

func (f newDocumentFixture) Write(t *testing.T, change agentwire.PlanChange) (string, goingplan.Plan, agentwire.Client) {
	t.Helper()
	path, client := f.Propose(t, newDocumentWords, change)
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	return path, plan, client
}

func requireUndoLine(t *testing.T, body string, ok bool, message string) {
	t.Helper()
	var undo goingplan.Undo
	if err := json.Unmarshal([]byte(body), &undo); err != nil || len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 ||
		undo.Lines[0].Fields[0].Field != "document" || undo.Lines[0].Fields[0].OK != ok || undo.Lines[0].Fields[0].Message != message {
		t.Fatalf("want one document line, ok %t, saying %q; got %s (%v)", ok, message, body, err)
	}
}

func TestCommandBarWritesANewDocumentThatOnlyItsPersonUndoes(t *testing.T) {
	t.Parallel()
	f := seedNewDocument(t)
	path, plan, client := f.Write(t, newDocumentChange(t, "issue", f.issue))
	row := plan.Rows[0]
	var after struct {
		Title, Name, Summary, Body, Project string
		Stays                               *bool `json:"stays_after_undo"`
	}
	if err := json.Unmarshal(row.After, &after); err != nil || row.Class != "text" || row.Item != f.issue || row.Issue != f.issue ||
		after.Title != "Write "+newDocumentName || after.Name != newDocumentName || after.Summary != "A plan for the CSV fix." ||
		after.Body != newDocumentContent || after.Project != "" || after.Stays != nil {
		t.Fatalf("want one new document row on %s showing its name and text, got %+v (%v)", f.issue, row, err)
	}
	if _, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName]; held {
		t.Fatal("the document exists before anyone ran the plan")
	}
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	made, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName]
	if !held || f.markdown(t, made.ID) != newDocumentContent {
		t.Fatalf("the run did not write the new document: %+v", made)
	}

	apitest.RequireCommandStatus(t, "another person cannot undo", apitest.ReverseCommand(f.Bob, path), http.StatusNotFound)
	if _, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName]; !held {
		t.Fatal("another person's Undo deleted the document")
	}
	apitest.RequireCommandStatus(t, "Alice reads what the run wrote", apitest.DispatchRequest(t, f.Alice, http.MethodPut,
		"/api/v1/me/documents/"+url.PathEscape(made.ID)+"/read", map[string]int{"version": 1}, ""), http.StatusOK)
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireUndoLine(t, res.Body.String(), true, "reversed")
	if _, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName]; held {
		t.Fatal("Undo kept a document nobody changed")
	}
	if read := f.ReadPlan(t, path); read.Rows[0].Result != "undone" || read.Rows[0].Reason != "" {
		t.Fatalf("the plan does not show the row as undone: %+v", read.Rows[0])
	}
}

func TestCommandBarKeepsANewDocumentThatSomeoneChangedAndSaysWhy(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(t *testing.T, f newDocumentFixture, id string)
		says   string
	}{
		{"a later version", func(t *testing.T, f newDocumentFixture, _ string) {
			apitest.RequireCommandStatus(t, "Bob writes a new version", apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/issues/"+f.issue+"/artifacts",
				map[string]string{"name": newDocumentName, "content": newDocumentContent + "\nBob adds a line.\n"}, ""), http.StatusCreated)
		}, api.GoingDocumentChangedForTest},
		{"a version back to its text", func(t *testing.T, f newDocumentFixture, _ string) {
			for _, content := range []string{newDocumentContent + "\nBob adds a line.\n", newDocumentContent} {
				apitest.RequireCommandStatus(t, "Bob writes a new version", apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/issues/"+f.issue+"/artifacts",
					map[string]string{"name": newDocumentName, "content": content}, ""), http.StatusCreated)
			}
		}, api.GoingDocumentChangedForTest},
		{"a comment", func(t *testing.T, f newDocumentFixture, id string) {
			apitest.RequireCommandStatus(t, "Bob comments on the document", apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments",
				map[string]any{"body": "Why pages of 500?", "anchor": map[string]string{"artifact": id, "quote": "pages of 500 cards"}}, ""), http.StatusCreated)
		}, api.GoingDocumentCommentedForTest},
		{"the issue closed", func(t *testing.T, f newDocumentFixture, _ string) {
			apitest.CloseIssue(t, f.Alice, f.issue)
		}, core.GoingDocumentClosedForTest},
		{"another person's read", func(t *testing.T, f newDocumentFixture, id string) {
			apitest.RequireCommandStatus(t, "Bob reads the document", apitest.DispatchRequest(t, f.Bob, http.MethodPut, "/api/v1/me/documents/"+url.PathEscape(id)+"/read",
				map[string]int{"version": 1}, ""), http.StatusOK)
		}, api.GoingDocumentReadForTest},
		{"a new name", func(t *testing.T, f newDocumentFixture, id string) {
			apitest.RequireCommandStatus(t, "Bob renames the document", apitest.DispatchRequest(t, f.Bob, http.MethodPatch, "/api/v2/artifacts/"+url.PathEscape(id),
				map[string]string{"name": "csv-paging-plan.md"}, ""), http.StatusOK)
		}, api.GoingDocumentRenamedForTest},
		{"a retired document", func(t *testing.T, f newDocumentFixture, id string) {
			tx, err := f.Db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			if _, err := docs.RetireDocument(t.Context(), tx, id, model.Actor{Kind: "user", ID: "bob"}, "Bob folds the plan into the spec."); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, core.GoingDocumentRetiredForTest},
	} {
		t.Run(strings.ReplaceAll(test.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			f := seedNewDocument(t)
			path, plan, client := f.Write(t, newDocumentChange(t, "issue", f.issue))
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			made := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName]
			test.change(t, f, made.ID)
			res := apitest.ReverseCommand(f.Alice, path)
			apitest.RequireCommandStatus(t, "Undo after a change", res, http.StatusOK)
			requireUndoLine(t, res.Body.String(), false, test.says)
			var live bool
			if err := f.Db.Pool.QueryRow(t.Context(), `select exists(select 1 from artifacts where id = $1)`, made.ID).Scan(&live); err != nil || !live {
				t.Fatalf("Undo deleted a document that someone changed (%v)", err)
			}
			if read := f.ReadPlan(t, path); read.Rows[0].Result != "" || read.Rows[0].Reason != test.says {
				t.Fatalf("the plan row does not say why the document was kept: %+v", read.Rows[0])
			}
		})
	}
}

func (f newDocumentFixture) writeNamed(t *testing.T, name, content string) (string, goingplan.Plan, agentwire.Client) {
	t.Helper()
	change := newDocumentChange(t, "issue", f.issue)
	change.Arguments = apitest.CommandJSON(t, map[string]string{"issue": f.issue, "name": name, "content": content})
	return f.Write(t, change)
}

func TestCommandBarUndoesANewDocumentThatPlaysARole(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"plan.md", "verification.md"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedNewDocument(t)
			path, plan, client := f.writeNamed(t, name, newDocumentContent)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			if made, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[name]; !held || made.Role == "" {
				t.Fatalf("want the run to make %s with its role, got %+v", name, made)
			}
			res := apitest.ReverseCommand(f.Alice, path)
			apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
			requireUndoLine(t, res.Body.String(), true, "reversed")
			if _, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[name]; held {
				t.Fatalf("Undo kept the %s that nobody changed", name)
			}
		})
	}
}

func TestCommandBarKeepsANewRoleDocumentThatTheIssuesWorkUses(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		use  func(t *testing.T, f newDocumentFixture, id string)
		says string
	}{
		{"plan.md", func(t *testing.T, f newDocumentFixture, id string) {
			tx, err := f.Db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			generation, source := int64(1), workflowstore.PlanSourceOwner
			if _, _, err := workflowstore.PutPlan(t.Context(), tx, workflowstore.PlanWrite{ID: "8d7c2f3e-5b1a-4c6d-9e0f-1a2b3c4d5e6f", Issue: f.issue,
				Generation: &generation, Source: &source, Document: workflowstore.PlanDocument{ArtifactID: id, Version: 1},
				Tasks: []workflowstore.PlanTask{{ID: "build", Steps: []string{"implementer"}}}},
				model.Actor{Kind: "session", ID: "legion-daemon:" + apitest.CommandWitnessProject}, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, api.GoingDocumentPlanTakenForTest},
		{"verification.md", func(t *testing.T, f newDocumentFixture, id string) {
			if _, err := f.Db.Pool.Exec(t.Context(), `insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, event_seq)
				values ($1, 'acme/ferry', repeat('a', 40), $2, 1)`, f.issue, id); err != nil {
				t.Fatal(err)
			}
		}, api.GoingDocumentChecksForTest},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := seedNewDocument(t)
			path, plan, client := f.writeNamed(t, test.name, newDocumentContent)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			made := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[test.name]
			test.use(t, f, made.ID)
			res := apitest.ReverseCommand(f.Alice, path)
			apitest.RequireCommandStatus(t, "Undo after the issue's work used the document", res, http.StatusOK)
			requireUndoLine(t, res.Body.String(), false, test.says)
			if _, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[test.name]; !held {
				t.Fatalf("Undo deleted the %s that the issue's work uses", test.name)
			}
		})
	}
}

func TestCommandBarPlansANewDocumentOnlyInMarkdownDispatchKeeps(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, content, says string }{
		{"block HTML", "# Plan\n\n<div>words</div>\n", "block HTML is not accepted"},
		{"a link definition", "# Plan\n\n[Docs][d]\n\n[d]: https://example.com/docs\n", "LinkReferenceDefinition"},
	} {
		t.Run(strings.ReplaceAll(test.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			f := seedNewDocument(t)
			created := apitest.DispatchRequest(t, f.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: newDocumentWords}, "")
			apitest.RequireCommandStatus(t, "start a run", created, http.StatusCreated)
			client, request := testserver.E4Lease(t, f.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
			change := newDocumentChange(t, "issue", f.issue)
			change.Arguments = apitest.CommandJSON(t, map[string]string{"issue": f.issue, "name": newDocumentName, "content": test.content})
			request.Proposal = &agentwire.PlanProposal{Summary: newDocumentWords, Changes: []agentwire.PlanChange{change}}
			_, err := client.Call(t.Context(), request)
			apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
			if !strings.Contains(err.Error(), test.says) {
				t.Fatalf("the refusal does not say what Dispatch does not keep: %v", err)
			}
		})
	}
	t.Run("loose_Markdown", func(t *testing.T) {
		t.Parallel()
		const loose = "# Plan\n\n* One.\n* Two.\n"
		want, err := docs.SeedRendering(loose)
		if err != nil || want == loose {
			t.Fatalf("the test needs Markdown that Dispatch writes another way: %q, %v", want, err)
		}
		f := seedNewDocument(t)
		_, plan, client := f.writeNamed(t, newDocumentName, loose)
		var after struct{ Body string }
		if err := json.Unmarshal(plan.Rows[0].After, &after); err != nil || after.Body != want {
			t.Fatalf("the row shows %q, want the text Dispatch will keep %q (%v)", after.Body, want, err)
		}
		apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
		if got := f.markdown(t, f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName].ID); got != want {
			t.Fatalf("the run kept %q, want the text the row showed %q", got, want)
		}
	})
}

func TestCommandBarWritesNoNewDocumentOnAClosedIssue(t *testing.T) {
	t.Parallel()
	f := seedNewDocument(t)
	path, plan, client := f.Write(t, newDocumentChange(t, "issue", f.issue))
	apitest.CloseIssue(t, f.Alice, f.issue)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &run.Rows[0].PlanRow, Tool: run.Rows[0].Tool, Arguments: run.Rows[0].Arguments})
	apitest.RequireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	if _, held := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName]; held {
		t.Fatal("the run wrote a document on a closed issue")
	}
	if read := f.ReadPlan(t, path); len(read.Rows) != 1 {
		t.Fatalf("the plan is not readable after its issue closed: %+v", read)
	}

	created := apitest.DispatchRequest(t, f.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: newDocumentWords}, "")
	apitest.RequireCommandStatus(t, "start a run", created, http.StatusCreated)
	client, request := testserver.E4Lease(t, f.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
	request.Proposal = &agentwire.PlanProposal{Summary: newDocumentWords, Changes: []agentwire.PlanChange{newDocumentChange(t, "issue", f.issue)}}
	_, err = client.Call(t.Context(), request)
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
	if !strings.Contains(err.Error(), "a closed issue takes no new document") {
		t.Fatalf("the refusal does not say the issue is closed: %v", err)
	}
}

func TestCommandBarWritesNoAskBlockIntoANewDocument(t *testing.T) {
	t.Parallel()
	f := seedNewDocument(t)
	const ask = ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nShould a page hold 500 cards?\n:::\n"
	uploaded := apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/issues/"+f.issue+"/artifacts",
		map[string]string{"name": "bobs-questions.md", "content": newDocumentContent + "\n" + ask}, "")
	apitest.RequireCommandStatus(t, "Bob writes a document with an ask block", uploaded, http.StatusCreated)
	testserver.SettlePendingDocuments(t, f.Db, f.Server)
	var opened int
	if err := f.Db.Pool.QueryRow(t.Context(), `select count(*) from asks where block_artifact_id = $1`,
		apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID).Scan(&opened); err != nil || opened != 1 {
		t.Fatalf("an ask block in a new document opened %d asks, want 1 (%v)", opened, err)
	}

	created := apitest.DispatchRequest(t, f.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: newDocumentWords}, "")
	apitest.RequireCommandStatus(t, "start a run", created, http.StatusCreated)
	client, request := testserver.E4Lease(t, f.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
	withAsk := newDocumentChange(t, "issue", f.issue)
	withAsk.Arguments = apitest.CommandJSON(t, map[string]string{"issue": f.issue, "name": newDocumentName, "content": newDocumentContent + "\n" + ask})
	request.Proposal = &agentwire.PlanProposal{Summary: newDocumentWords, Changes: []agentwire.PlanChange{withAsk}}
	_, err := client.Call(t.Context(), request)
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
	if !strings.Contains(err.Error(), "an ask block there opens an ask") {
		t.Fatalf("the refusal does not say why: %v", err)
	}
}

func TestCommandBarWritesNoNewVersionOfADocumentThatHasItsName(t *testing.T) {
	t.Parallel()
	f := seedNewDocument(t)
	created := apitest.DispatchRequest(t, f.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: newDocumentWords}, "")
	apitest.RequireCommandStatus(t, "start a run", created, http.StatusCreated)
	client, request := testserver.E4Lease(t, f.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
	taken := newDocumentChange(t, "issue", f.issue)
	taken.Arguments = apitest.CommandJSON(t, map[string]string{"issue": f.issue, "name": "spec.md", "content": newDocumentContent})
	request.Proposal = &agentwire.PlanProposal{Summary: newDocumentWords, Changes: []agentwire.PlanChange{taken}}
	_, err := client.Call(t.Context(), request)
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
	if !strings.Contains(err.Error(), "already has a document named spec.md") {
		t.Fatalf("the refusal does not name the taken document: %v", err)
	}

	_, plan, client := f.Write(t, newDocumentChange(t, "issue", f.issue))
	apitest.RequireCommandStatus(t, "Bob writes a document of that name first", apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/issues/"+f.issue+"/artifacts",
		map[string]string{"name": newDocumentName, "content": "# Bob's plan\n"}, ""), http.StatusCreated)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	_, err = client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &run.Rows[0].PlanRow, Tool: run.Rows[0].Tool, Arguments: run.Rows[0].Arguments})
	if err == nil {
		t.Fatal("the run wrote over a document that took the name after approval")
	}
	bobs := f.documents(t, "/api/v2/issues/"+f.issue+"/artifacts")[newDocumentName]
	if got := f.markdown(t, bobs.ID); got != "# Bob's plan\n" {
		t.Fatalf("the run changed Bob's document: %q", got)
	}
}

func TestCommandBarWritesANewDocumentOfAProjectThatUndoKeeps(t *testing.T) {
	t.Parallel()
	f := seedNewDocument(t)
	path, plan, client := f.Write(t, newDocumentChange(t, "project", apitest.CommandWitnessProject))
	var after struct {
		Title, Project string
		Stays          bool `json:"stays_after_undo"`
	}
	if row := plan.Rows[0]; row.Item != apitest.CommandWitnessProject || row.Issue != "" || json.Unmarshal(row.After, &after) != nil || !after.Stays ||
		after.Title != "Write "+newDocumentName || after.Project != apitest.CommandWitnessProject {
		t.Fatalf("want a row on project %s that says it stays after Undo, got %+v", apitest.CommandWitnessProject, row)
	}
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	made, held := f.documents(t, "/api/v2/projects/"+apitest.CommandWitnessProject+"/artifacts")[newDocumentName]
	if !held || f.markdown(t, made.ID) != newDocumentContent {
		t.Fatalf("the run did not write the project's document: %+v", made)
	}
	apitest.RequireCommandStatus(t, "the delete route still refuses a project's document", apitest.DispatchRequest(t, f.Alice, http.MethodDelete,
		"/api/v2/artifacts/"+made.ID, nil, ""), http.StatusBadRequest)
	apitest.RequireCommandStatus(t, "another person cannot undo", apitest.ReverseCommand(f.Bob, path), http.StatusNotFound)
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireUndoLine(t, res.Body.String(), false, api.GoingDocumentOfProjectForTest)
	if _, held := f.documents(t, "/api/v2/projects/"+apitest.CommandWitnessProject+"/artifacts")[newDocumentName]; !held {
		t.Fatal("Undo deleted a project's document")
	}
	if read := f.ReadPlan(t, path); read.Rows[0].Result != "" || read.Rows[0].Reason != api.GoingDocumentOfProjectForTest {
		t.Fatalf("the plan row does not say why the project's document was kept: %+v", read.Rows[0])
	}
}

func TestKeyedReversalChecksTheProjectOfItsHeldDocument(t *testing.T) {
	t.Parallel()
	f := seedNewDocument(t)
	_, plan, client := f.Write(t, newDocumentChange(t, "project", apitest.CommandWitnessProject))
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	send := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, apitest.CommandBarRuns+"/"+plan.Run+"/reversal", nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, "reverse-project-document")
		res := httptest.NewRecorder()
		f.Alice.ServeHTTP(res, req)
		return res
	}
	first := send()
	apitest.RequireCommandStatus(t, "Undo with the project visible", first, http.StatusOK)
	requireUndoLine(t, first.Body.String(), false, api.GoingDocumentOfProjectForTest)
	if again := send(); again.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("same-key Undo did not replay the receipt: %d %s", again.Code, again.Body)
	}
	tx, err := f.Db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	testserver.SeedMember(t, f.Db, (*api.ServerDepsForTest(f.Server)), apitest.CommandWitnessBob, "full", "")
	by := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob}
	if _, _, err := access.SetOwner(t.Context(), tx, api.ServerDepsForTest(f.Server).Events, apitest.CommandWitnessProject, apitest.CommandWitnessBob, by); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(f.Server).Events, apitest.CommandWitnessProject, model.ProjectPrivate, by); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.RequireCommandStatus(t, "Alice no longer sees the project",
		apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v2/projects/"+apitest.CommandWitnessProject+"/artifacts", nil, ""), http.StatusNotFound)
	hidden := send()
	apitest.RequireCommandStatus(t, "do not replay a receipt for a project the person no longer sees", hidden, http.StatusNotFound)
	if apitest.Replayed(hidden) {
		t.Fatalf("the refusal was marked as a replay: %s", hidden.Body)
	}
}

func TestCommandBarSuggestsAChangeToAProjectDocumentThatUndoRejects(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Exports", "# Exports\n")
	uploaded := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/projects/"+apitest.CommandWitnessProject+"/artifacts",
		map[string]string{"name": "export-runbook.md", "content": blocksDocument}, "")
	apitest.RequireCommandStatus(t, "Alice writes a project document", uploaded, http.StatusCreated)
	id := apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID
	f := testserver.BlocksFixture{CommandWitness: w, Artifact: id, Blocks: topLevelBlockIDs(t, w.Alice, id)}
	path, client := f.Propose(t, apitest.BlocksWords, agentwire.PlanChange{Tool: testserver.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]any{
		"artifact": id, "body": apitest.BlocksSummary,
		"edits": []map[string]string{{"block": f.Blocks[1], "before": apitest.BlocksBefore, "after": apitest.BlocksAfter}},
	})})
	plan := f.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "document" || plan.Rows[0].Item != id || plan.Rows[0].Issue != "" {
		t.Fatalf("want one suggestion row on the project's document, got %+v", plan.Rows)
	}
	requireBlocksAfterOn(t, plan.Rows[0], apitest.BlocksBefore, "Suggest a change to export-runbook.md", apitest.CommandWitnessProject)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	if posted := f.Suggestions(t); len(posted) != 1 || posted[0].Suggestion == nil || posted[0].Suggestion.ReplaceWith != apitest.BlocksAfter || posted[0].Resolved {
		t.Fatalf("want one open suggestion on the project's document, got %+v", posted)
	}
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("the suggestion wrote the project's document: %q", got)
	}
	apitest.RequireCommandStatus(t, "another person cannot undo", apitest.ReverseCommand(f.Bob, path), http.StatusNotFound)
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	var undo goingplan.Undo
	if err := json.Unmarshal(res.Body.Bytes(), &undo); err != nil || len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 || !undo.Lines[0].Fields[0].OK {
		t.Fatalf("Undo did not take back the suggestion on the project's document: %s (%v)", res.Body, err)
	}
	if rejected := f.Suggestions(t); len(rejected) != 1 || !rejected[0].Resolved {
		t.Fatalf("Undo did not reject the suggestion: %+v", rejected)
	}
}

func TestCommandBarSaysWhyDispatchRefusedItsNewDocument(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Quote CSV fields")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:new_document"}, Picks: map[string]string{"owner": issue}},
		`{"name":"CSV fix plan","summary":"A plan for the CSV fix.","body":"<div>Quote every field.</div>"}`)
	path := w.Ask(t, api.GoingRunInputForTest{Words: "write a one-page plan for the CSV fix on " + issue, Line: "do"})
	if run := w.Reaches(t, path, "done"); run.Plan != nil {
		t.Fatalf("a document Dispatch cannot keep made a plan: %+v", run.Plan)
	}
	if got := w.Replies(t, path); !strings.HasPrefix(got, "Dispatch cannot keep the text I wrote for csv-fix-plan.md: ") || strings.Contains(got, core.ChangeRefusedReplyForTest) {
		t.Fatalf("reply = %q, want the reason Dispatch refused the new document", got)
	}
}
