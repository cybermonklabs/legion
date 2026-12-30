//go:build testhooks

package going_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	blocksDocument = "# Export service\n\nExports keep 7 days.\n\n## Limits\n\nA file holds at most 10,000 rows.\n\nKeep the tide notice here.\n"
)

func seedBlocks(t *testing.T) testserver.BlocksFixture {
	t.Helper()
	w := newHeaderCommandWitness(t)
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "CSV export keeps files", blocksDocument)
	return testserver.BlocksFixture{CommandWitness: w, Issue: issue.Key, Artifact: issue.PrimaryArtifactID,
		Blocks: topLevelBlockIDs(t, w.Alice, issue.PrimaryArtifactID)}
}

func topLevelBlockIDs(t *testing.T, caller http.Handler, artifact string) []string {
	t.Helper()
	res := apitest.DispatchRequest(t, caller, http.MethodGet, "/api/v2/artifacts/"+url.PathEscape(artifact)+"?include=text,blocks", nil, "")
	apitest.RequireCommandStatus(t, "read the document's blocks", res, http.StatusOK)
	read := apitest.DecodeBody[core.ArtifactV2ForTest](t, res)
	if read.Blocks == nil {
		t.Fatalf("the document has no blocks: %s", res.Body)
	}
	var ids []string
	end := 0
	for _, block := range *read.Blocks {
		if block.From >= end {
			ids, end = append(ids, block.ID), block.To
		}
	}
	return ids
}

func requireBlocksAfter(t *testing.T, row goingplan.Row, before string) {
	t.Helper()
	requireBlocksAfterOn(t, row, before, "Suggest a change to the spec", apitest.CommandWitnessProject)
}

func requireBlocksAfterOn(t *testing.T, row goingplan.Row, before, title, project string) {
	t.Helper()
	var after goingplan.BlockEditsAfter
	if err := json.Unmarshal(row.After, &after); err != nil || after.Title != title || after.Project != project ||
		after.Summary != apitest.BlocksSummary || len(after.Edits) != 1 || after.Edits[0].Before != before || after.Edits[0].After != apitest.BlocksAfter {
		t.Fatalf("want the title, the summary and the one block %q -> %q, got %s (%v)", before, apitest.BlocksAfter, row.After, err)
	}
}

func TestCommandBarSuggestsBlockEditsThatOnlyItsPersonApprovesAndUndoes(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.Propose(t, apitest.BlocksWords, f.Suggest(t, apitest.BlocksBefore))
	plan := f.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "document" || plan.Rows[0].Item != f.Artifact || plan.Rows[0].Issue != f.Issue {
		t.Fatalf("want one document row on the spec of %s, got %+v", f.Issue, plan.Rows)
	}
	requireBlocksAfter(t, plan.Rows[0], apitest.BlocksBefore)
	var base core.GoingDocumentBaseForTest
	if err := json.Unmarshal(plan.Rows[0].Before, &base); err != nil || base.Token == "" || base.Version != 1 {
		t.Fatalf("the row does not hold the document's version and token: %s (%v)", plan.Rows[0].Before, err)
	}

	review := map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}}}
	refused := apitest.DispatchRequest(t, f.Bob, http.MethodPut, path+"/plan-review", review, "")
	apitest.RequireCommandStatus(t, "another person cannot approve", refused, http.StatusNotFound)
	if read := apitest.DispatchRequest(t, f.Bob, http.MethodGet, path+"/plan", nil, ""); read.Code != http.StatusNotFound ||
		bytes.Contains(read.Body.Bytes(), []byte(apitest.BlocksBefore)) || bytes.Contains(refused.Body.Bytes(), []byte(apitest.BlocksBefore)) {
		t.Fatalf("another person read the plan: HTTP %d %s", read.Code, read.Body)
	}
	if again := f.ReadPlan(t, path); again.State != agentwire.StateWaiting || again.Version != plan.Version {
		t.Fatalf("another person's approval changed the plan: %+v", again)
	}

	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("an approved suggestion wrote the document: %q", got)
	}
	posted := f.Suggestions(t)
	if len(posted) != 1 || posted[0].Anchor == nil || posted[0].Anchor.Quote != apitest.BlocksBefore || posted[0].Suggestion == nil ||
		posted[0].Suggestion.ReplaceWith != apitest.BlocksAfter || posted[0].Body != apitest.BlocksSummary || posted[0].Resolved ||
		posted[0].Author.ID != apitest.CommandWitnessAlice || posted[0].Author.Act == nil || posted[0].Author.Act.Run != plan.Run {
		t.Fatalf("want one open suggestion by Alice's run on the chosen block, got %+v", posted)
	}

	apitest.RequireCommandStatus(t, "another person cannot undo", apitest.ReverseCommand(f.Bob, path), http.StatusNotFound)
	if open := f.Suggestions(t); open[0].Resolved {
		t.Fatal("another person's Undo rejected the suggestion")
	}
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 || !undo.Lines[0].Fields[0].OK || undo.Lines[0].Fields[0].Field != "suggestion" {
		t.Fatalf("Undo did not take back the open suggestion: %s", res.Body)
	}
	if rejected := f.Suggestions(t); len(rejected) != 1 || !rejected[0].Resolved || rejected[0].Suggestion.Accepted == nil || *rejected[0].Suggestion.Accepted {
		t.Fatalf("Undo did not reject the suggestion: %+v", rejected)
	}
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("Undo changed the document: %q", got)
	}
	if read := f.ReadPlan(t, path); read.Rows[0].Result != "undone" || read.Rows[0].Reason != "" {
		t.Fatalf("the plan does not show the row as undone: %+v", read.Rows[0])
	}
}

func TestCommandBarKeepsAnAcceptedBlockSuggestionAndSaysWhy(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, _ := f.ApproveAndApply(t)
	posted := f.Suggestions(t)
	apitest.RequireCommandStatus(t, "Alice accepts the suggestion", apitest.DispatchRequest(t, f.Alice, http.MethodPut,
		"/api/v2/comments/"+posted[0].ID+"/state", map[string]string{"state": "accepted"}, ""), http.StatusOK)
	accepted := strings.Replace(blocksDocument, apitest.BlocksBefore, apitest.BlocksAfter, 1)
	if got := f.Text(t); got != accepted {
		t.Fatalf("Accept did not write the chosen block: %q", got)
	}
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Undo after Accept", res, http.StatusOK)
	const kept = "kept; the suggestion was accepted"
	undo := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].OK || undo.Lines[0].Fields[0].Message != kept {
		t.Fatalf("Undo must keep the accepted suggestion and say why: %s", res.Body)
	}
	if got := f.Text(t); got != accepted {
		t.Fatalf("Undo changed the accepted document: %q", got)
	}
	if read := f.ReadPlan(t, path); read.Rows[0].Result != "" || read.Rows[0].Reason != kept {
		t.Fatalf("the plan row does not say why the suggestion was kept: %+v", read.Rows[0])
	}
}

func TestCommandBarRefusesBlockEditsThatDoNotMatchTheDocument(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	for _, test := range []struct {
		name  string
		edits []map[string]string
		says  string
	}{
		{"a before that is not the block", []map[string]string{{"block": f.Blocks[1], "before": "Exports keep 9 days.", "after": apitest.BlocksAfter}},
			"is not as the plan read it"},
		{"blocks apart", []map[string]string{
			{"block": f.Blocks[1], "before": apitest.BlocksBefore, "after": apitest.BlocksAfter},
			{"block": f.Blocks[3], "before": "A file holds at most 10,000 rows.", "after": "A file holds 5 rows."},
		}, "adjacent"},
		{"an unknown block", []map[string]string{{"block": "not-a-block", "before": apitest.BlocksBefore, "after": apitest.BlocksAfter}},
			"not a top-level block"},
	} {
		t.Run(strings.ReplaceAll(test.name, " ", "_"), func(t *testing.T) {
			created := apitest.DispatchRequest(t, f.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: apitest.BlocksWords}, "")
			apitest.RequireCommandStatus(t, "start a run", created, http.StatusCreated)
			client, request := testserver.E4Lease(t, f.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
			request.Proposal = &agentwire.PlanProposal{Summary: apitest.BlocksWords, Changes: []agentwire.PlanChange{{
				Tool: testserver.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]any{"issue": f.Issue, "artifact": f.Artifact, "edits": test.edits}),
			}}}
			_, err := client.Call(t.Context(), request)
			apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
			if !strings.Contains(err.Error(), test.says) {
				t.Fatalf("refusal %q does not say %q", err, test.says)
			}
		})
	}
	if posted := f.Suggestions(t); len(posted) != 0 || f.Text(t) != blocksDocument {
		t.Fatalf("a refused plan wrote: %+v", posted)
	}
}

func TestCommandBarMakesEverySuggestionOfOnePlanOnOneDocument(t *testing.T) {
	t.Parallel()
	const limitBefore, limitAfter = "A file holds at most 10,000 rows.", "A file holds at most 5,000 rows."
	for _, test := range []struct {
		name    string
		between func(t *testing.T, f testserver.BlocksFixture)
		posted  int
	}{
		{"nobody_else_writes", func(*testing.T, testserver.BlocksFixture) {}, 2},
		{"Bob_writes_between_them", func(t *testing.T, f testserver.BlocksFixture) {
			apitest.RequireCommandStatus(t, "Bob edits another block", apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/edits",
				map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Keep the tide notice here.", "with": "Keep the tide notice there."}}}, ""),
				http.StatusOK)
		}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			second := agentwire.PlanChange{Tool: testserver.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]any{
				"issue": f.Issue, "artifact": f.Artifact, "body": "I suggest files of at most 5,000 rows.",
				"edits": []map[string]string{{"block": f.Blocks[3], "before": limitBefore, "after": limitAfter}},
			})}
			path, client := f.Propose(t, "keep exports 30 days and limit files to 5,000 rows", f.Suggest(t, apitest.BlocksBefore), second)
			plan := f.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "Alice approves both rows", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}),
				http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
			call := func(at int) error {
				row := run.Rows[at]
				result, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
				if err != nil {
					return err
				}
				body := apitest.CommandJSON(t, map[string]any{
					"call":   map[string]any{"tool": row.Tool, "arguments": row.Arguments},
					"result": fmt.Sprintf("step %d, call 1: status %d\n%s", step, result.Status, result.Body),
				})
				if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Kind: agentwire.StepTool, Body: body}); err != nil {
					t.Fatalf("save the result of row %d: %v", at, err)
				}
				step++
				return nil
			}
			if err := call(0); err != nil {
				t.Fatalf("the first suggestion: %v", err)
			}
			test.between(t, f)
			err := call(1)
			switch {
			case test.posted == 2 && err != nil:
				t.Fatalf("the second suggestion stopped after the first one of the same plan: %v", err)
			case test.posted == 1:
				apitest.RequireAgentCode(t, err, agentwire.CodeRowWaits)
			}
			if got := len(f.Suggestions(t)); got != test.posted {
				t.Fatalf("the document holds %d suggestions, want %d", got, test.posted)
			}
		})
	}
}

func TestCommandBarShowsAChangedBlockAgainBeforeItSuggests(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.Propose(t, apitest.BlocksWords, f.Suggest(t, apitest.BlocksBefore))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "Alice approves", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	const bobs = "Exports keep 14 days."
	edited := apitest.DispatchRequest(t, f.Bob, http.MethodPost, "/api/v2/artifacts/"+f.Artifact+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": apitest.BlocksBefore, "with": bobs}},
	}, "")
	apitest.RequireCommandStatus(t, "Bob edits the chosen block", edited, http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, agentwire.CodeRowWaits)
	if posted := f.Suggestions(t); len(posted) != 0 {
		t.Fatalf("a row approved on the old text posted: %+v", posted)
	}
	fresh := f.ReadPlan(t, path)
	if fresh.State != agentwire.StateWaiting || fresh.Version == plan.Version || fresh.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want the plan back with the person, got %+v", fresh)
	}
	requireBlocksAfter(t, fresh.Rows[0], bobs)
	apitest.RequireCommandStatus(t, "the old approval no longer holds", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusConflict)
	apitest.RequireCommandStatus(t, "Alice approves the updated plan", f.Review(t, path, fresh, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, run.ID, []int{0})
	posted := f.Suggestions(t)
	if len(posted) != 1 || posted[0].Anchor == nil || posted[0].Anchor.Quote != bobs || posted[0].Suggestion.ReplaceWith != apitest.BlocksAfter {
		t.Fatalf("want the suggestion on Bob's words, got %+v", posted)
	}
}

func TestCommandBarGivesNoDocumentTextToAPersonWhoCannotSeeIt(t *testing.T) {
	t.Parallel()
	const (
		project = "VAULT"
		secret  = "Vault exports keep 7 days."
	)
	w := newHeaderCommandWitness(t)
	issue := apitest.CreateInteractionIssue(t, w.Bob, project, "Vault export", "# Vault\n\n"+secret+"\n")
	apitest.SeedExec(t, w.Db, "make the project private", `update projects set owner=$1, visibility='private' where key=$2`, apitest.CommandWitnessBob, project)
	block := topLevelBlockIDs(t, w.Bob, issue.PrimaryArtifactID)[1]
	reads := func(t *testing.T) []*httptest.ResponseRecorder {
		t.Helper()
		return []*httptest.ResponseRecorder{
			apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text,blocks", nil, ""),
			apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue.Key+"/artifacts?include=text", nil, ""),
			apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/search-results?kind=document&q=Vault+exports", nil, ""),
		}
	}
	propose := func(t *testing.T) (json.RawMessage, error) {
		t.Helper()
		created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "say vault exports keep 30 days"}, "")
		apitest.RequireCommandStatus(t, "start a run", created, http.StatusCreated)
		client, request := testserver.E4Lease(t, w.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
		request.Proposal = &agentwire.PlanProposal{Summary: "Vault", Changes: []agentwire.PlanChange{{
			Tool: testserver.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue.Key, "artifact": issue.PrimaryArtifactID,
				"edits": []map[string]string{{"block": block, "before": secret, "after": "Vault exports keep 30 days."}}}),
		}}}
		answer, err := client.Call(t.Context(), request)
		return answer.Body, err
	}
	for _, res := range reads(t) {
		if bytes.Contains(res.Body.Bytes(), []byte(secret)) {
			t.Errorf("a read gave Alice the private document: HTTP %d %s", res.Code, res.Body)
		}
	}
	answer, err := propose(t)
	apitest.RequireAgentCode(t, err, agentwire.CodeCallRefused)
	if bytes.Contains(answer, []byte(secret)) || strings.Contains(err.Error(), secret) {
		t.Errorf("the refusal holds the document's words: %s (%v)", answer, err)
	}
	var posted int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1`, issue.Key).Scan(&posted); err != nil || posted != 0 {
		t.Fatalf("a refused plan posted on the private issue: %d (%v)", posted, err)
	}

	t.Run("the same reads show the text once Alice may see it", func(t *testing.T) {
		testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", project)
		shown := 0
		for _, res := range reads(t) {
			if bytes.Contains(res.Body.Bytes(), []byte(secret)) {
				shown++
			}
		}
		if shown < 2 {
			t.Fatalf("the control read the text %d times, want the document and its list", shown)
		}
		answer, err := propose(t)
		if err != nil || !bytes.Contains(answer, []byte(secret)) {
			t.Fatalf("with access the plan is made and shows the block: %s (%v)", answer, err)
		}
	})
}

func TestCommandBarTurnsAPersonsWordsIntoABlockSuggestion(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "CSV export keeps files", blocksDocument)
	blocks := topLevelBlockIDs(t, w.Alice, issue.PrimaryArtifactID)
	written := apitest.CommandJSON(t, map[string]any{"parts": []map[string]any{{"id": "1", "summary": apitest.BlocksSummary,
		"blocks": []map[string]string{{"id": blocks[1], "markdown": apitest.BlocksAfter}, {"id": blocks[3], "markdown": "A file holds 5 rows."}}}}})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:document"},
		Picks: map[string]string{"document": issue.PrimaryArtifactID, "do:1": "change"}}, string(written))
	path := w.Ask(t, api.GoingRunInputForTest{Words: apitest.BlocksWords, Line: "do",
		Context: &api.GoingContextInputForTest{Path: "/issues/" + issue.Key + "/spec", Issue: issue.Key, Project: apitest.CommandWitnessProject}})
	plan := testwait.Until(t, "the run to plan or answer", func() (*goingplan.Plan, bool) {
		run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, ""))
		return run.Plan, run.State == "waiting" || run.State == "done" || run.State == "failed"
	})
	if plan == nil || len(plan.Rows) != 1 || plan.Rows[0].Tool != testserver.CommandSuggestTool || plan.Rows[0].Item != issue.PrimaryArtifactID {
		t.Fatalf("want one suggestion on the spec, got %+v; replies %q", plan, w.Replies(t, path))
	}
	requireBlocksAfter(t, plan.Rows[0], apitest.BlocksBefore)
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	f := testserver.BlocksFixture{CommandWitness: w, Issue: issue.Key, Artifact: issue.PrimaryArtifactID, Blocks: blocks}
	if posted := f.Suggestions(t); len(posted) != 1 || posted[0].Anchor.Quote != apitest.BlocksBefore || posted[0].Suggestion.ReplaceWith != apitest.BlocksAfter {
		t.Fatalf("want the one suggestion on the chosen block, got %+v", posted)
	}
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("the suggestion wrote the document: %q", got)
	}
}

func TestCommandBarSendsNoReportOfASuggestionItsPersonUnticked(t *testing.T) {
	t.Parallel()
	const report = "I suggested in the spec that exports keep 30 days."
	for name, tc := range map[string]struct {
		ticked      bool
		state       string
		suggestions int
		messages    int
	}{
		"the person unticks the suggestion": {state: "skipped"},
		"the person keeps both":             {ticked: true, state: "done", suggestions: 1, messages: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			message := agentwire.PlanChange{Tool: "dispatch_send_to_agent", Needs: []int{0}, Arguments: apitest.CommandJSON(t, map[string]string{
				"issue": f.Issue, "session": "session-architect-01", "delivery": "aside", "body": report,
			})}
			path, client := f.Propose(t, "in the spec, say exports keep 30 days, and tell the architect", f.Suggest(t, apitest.BlocksBefore), message)
			plan := f.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "Alice approves her plan",
				f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: tc.ticked}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
			if tc.ticked {
				apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
			}
			if row := f.ReadPlan(t, path).Rows[1]; row.State != tc.state {
				t.Fatalf("the message row is %s, want %s", row.State, tc.state)
			}
			var sent int
			if err := f.Db.Pool.QueryRow(t.Context(), `select count(*) from messages where issue_key = $1 and body = $2`, f.Issue, report).Scan(&sent); err != nil {
				t.Fatal(err)
			}
			if suggestions := len(f.Suggestions(t)); sent != tc.messages || suggestions != tc.suggestions {
				t.Fatalf("sent %d reports and made %d suggestions, want %d and %d", sent, suggestions, tc.messages, tc.suggestions)
			}
		})
	}
}
