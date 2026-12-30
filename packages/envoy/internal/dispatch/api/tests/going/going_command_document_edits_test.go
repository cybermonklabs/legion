//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireEditRow(t *testing.T, row goingplan.Row, title string, voids *goingplan.VoidedApproval) {
	t.Helper()
	var after goingplan.BlockEditsAfter
	if err := json.Unmarshal(row.After, &after); err != nil || after.Title != title || after.Summary != apitest.EditSummary ||
		after.Project != apitest.CommandWitnessProject || len(after.Edits) != 1 || after.Edits[0].Before != apitest.BlocksBefore || after.Edits[0].After != apitest.BlocksAfter {
		t.Fatalf("want an edit row %q with the summary and the one block %q -> %q, got %s (%v)", title, apitest.BlocksBefore, apitest.BlocksAfter, row.After, err)
	}
	if (after.VoidsApproval == nil) != (voids == nil) || voids != nil && *after.VoidsApproval != *voids {
		t.Fatalf("the row says it ends the approval %+v, want %+v: %s", after.VoidsApproval, voids, row.After)
	}
}

func requireOneUndoField(t *testing.T, res []byte, ok bool, message string) {
	t.Helper()
	var undo goingplan.Undo
	if err := json.Unmarshal(res, &undo); err != nil || len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 ||
		undo.Lines[0].Fields[0].Field != "document" || undo.Lines[0].Fields[0].OK != ok || !ok && undo.Lines[0].Fields[0].Message != message {
		t.Fatalf("want one document line, ok %t, saying %q; got %s (%v)", ok, message, res, err)
	}
}

func TestCommandBarEditsADocumentThatOnlyItsPersonUndoes(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.Propose(t, "edit the spec directly: exports keep 30 days, not 7", f.Edit(t, 1, apitest.BlocksBefore, apitest.BlocksAfter))
	plan := f.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "document" || plan.Rows[0].Item != f.Artifact || plan.Rows[0].Issue != f.Issue {
		t.Fatalf("want one edit row on the spec of %s, got %+v", f.Issue, plan.Rows)
	}
	requireEditRow(t, plan.Rows[0], "Edit the spec", nil)
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("a plan wrote the document before approval: %q", got)
	}
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	edited := strings.Replace(blocksDocument, apitest.BlocksBefore, apitest.BlocksAfter, 1)
	if got := f.Text(t); got != edited {
		t.Fatalf("the approved edit did not write the chosen block alone: %q", got)
	}
	if posted := f.Suggestions(t); len(posted) != 0 {
		t.Fatalf("a direct edit posted a suggestion: %+v", posted)
	}
	apitest.RequireCommandStatus(t, "another person cannot undo", apitest.ReverseCommand(f.Bob, path), http.StatusNotFound)
	if got := f.Text(t); got != edited {
		t.Fatalf("another person's Undo changed the document: %q", got)
	}
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), true, "")
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("Undo did not put the old text back: %q", got)
	}
	if read := f.ReadPlan(t, path); read.Rows[0].Result != "undone" {
		t.Fatalf("the plan does not show the row as undone: %+v", read.Rows[0])
	}
}

func TestCommandBarEditsAProjectDocumentThatOnlyItsPersonUndoes(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Exports", "# Exports\n")
	uploaded := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/projects/"+apitest.CommandWitnessProject+"/artifacts",
		map[string]string{"name": "export-runbook.md", "content": blocksDocument}, "")
	apitest.RequireCommandStatus(t, "Alice writes a project document", uploaded, http.StatusCreated)
	id := apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID
	f := testserver.BlocksFixture{CommandWitness: w, Artifact: id, Blocks: topLevelBlockIDs(t, w.Alice, id)}
	path, client := f.Propose(t, "edit the export runbook directly: exports keep 30 days, not 7", agentwire.PlanChange{Tool: apitest.CommandDocEditTool,
		Arguments: apitest.CommandJSON(t, map[string]any{"artifact": id, "summary": apitest.EditSummary,
			"edits": []map[string]string{{"block": f.Blocks[1], "before": apitest.BlocksBefore, "after": apitest.BlocksAfter}}})})
	plan := f.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "document" || plan.Rows[0].Item != id || plan.Rows[0].Issue != "" {
		t.Fatalf("want one edit row on the project's document, got %+v", plan.Rows)
	}
	requireEditRow(t, plan.Rows[0], "Edit export-runbook.md", nil)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	edited := strings.Replace(blocksDocument, apitest.BlocksBefore, apitest.BlocksAfter, 1)
	if got := f.Text(t); got != edited {
		t.Fatalf("the approved edit did not write the chosen block of the project's document alone: %q", got)
	}
	apitest.RequireCommandStatus(t, "another person cannot undo", apitest.ReverseCommand(f.Bob, path), http.StatusNotFound)
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), true, "")
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("Undo did not put the old text of the project's document back: %q", got)
	}
}

func TestCommandBarUndoesAnEditOnlyWhileItsTextStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		later, after string
		ok           bool
	}{
		"someone changed the edited block": {later: apitest.BlocksAfter, after: "Exports keep 60 days."},
		"someone changed another block":    {later: "A file holds at most 10,000 rows.", after: "A file holds at most 5,000 rows.", ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			path, client := f.Propose(t, "edit the spec directly: exports keep 30 days, not 7", f.Edit(t, 1, apitest.BlocksBefore, apitest.BlocksAfter))
			plan := f.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			edited := strings.Replace(blocksDocument, apitest.BlocksBefore, apitest.BlocksAfter, 1)
			changed := strings.Replace(edited, tc.later, tc.after, 1)
			f.Upload(t, changed)
			res := apitest.ReverseCommand(f.Alice, path)
			apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
			requireOneUndoField(t, res.Body.Bytes(), tc.ok, api.GoingEditChangedForTest)
			want := changed
			if tc.ok {
				want = strings.Replace(changed, apitest.BlocksAfter, apitest.BlocksBefore, 1)
			}
			if got := f.Text(t); got != want {
				t.Fatalf("after Undo the document reads %q, want %q", got, want)
			}
		})
	}
}

func TestCommandBarSaysWhoseApprovalAnEditEnds(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	approved := apitest.ReviewDocument(t, f.Bob, f.Artifact, "", "approved", "")
	voids := &goingplan.VoidedApproval{By: apitest.CommandWitnessBob, Version: approved.Version}
	path, client := f.Propose(t, "edit the spec directly: exports keep 30 days, not 7", f.Edit(t, 1, apitest.BlocksBefore, apitest.BlocksAfter))
	plan := f.ReadPlan(t, path)
	requireEditRow(t, plan.Rows[0], "Edit the spec", voids)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	if got := f.Text(t); got != strings.Replace(blocksDocument, apitest.BlocksBefore, apitest.BlocksAfter, 1) {
		t.Fatalf("the approved edit did not write the document: %q", got)
	}
}

func TestCommandBarStopsAnEditWhenTheDocumentIsApprovedAfterThePlan(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.Propose(t, "edit the spec directly: exports keep 30 days, not 7", f.Edit(t, 1, apitest.BlocksBefore, apitest.BlocksAfter))
	plan := f.ReadPlan(t, path)
	requireEditRow(t, plan.Rows[0], "Edit the spec", nil)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	approved := apitest.ReviewDocument(t, f.Bob, f.Artifact, "", "approved", "")
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, agentwire.CodeRowWaits)
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("an edit wrote over an approval given after the plan: %q", got)
	}
	again := f.ReadPlan(t, path)
	if again.State != agentwire.StateWaiting || again.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want the plan and its row waiting for Alice again, got %+v", again)
	}
	requireEditRow(t, again.Rows[0], "Edit the spec", &goingplan.VoidedApproval{By: apitest.CommandWitnessBob, Version: approved.Version})
}

func TestCommandBarStopsAnEditWhenTheDocumentIsApprovedWhileItsUploadWaits(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{TestHooks: true, DocumentTestHooks: true})
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "CSV export keeps files", blocksDocument)
	f := testserver.BlocksFixture{CommandWitness: w, Issue: issue.Key, Artifact: issue.PrimaryArtifactID, Blocks: topLevelBlockIDs(t, w.Alice, issue.PrimaryArtifactID)}
	path, client := f.Propose(t, "edit the spec directly: exports keep 30 days, not 7", f.Edit(t, 1, apitest.BlocksBefore, apitest.BlocksAfter))
	plan := f.ReadPlan(t, path)
	requireEditRow(t, plan.Rows[0], "Edit the spec", nil)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	pause := "/api/v1/artifacts/" + f.Artifact + "/_test/write-pauses/after-read"
	apitest.RequireCommandStatus(t, "arm the upload's pause", apitest.DispatchRequest(t, f.Alice, http.MethodPut, pause, nil, ""), http.StatusNoContent)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	called := make(chan error, 1)
	go func() {
		_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		called <- err
	}()
	if parked := apitest.DispatchRequest(t, f.Alice, http.MethodGet, pause+"?wait=20s", nil, ""); parked.Code != http.StatusOK || !apitest.DecodeBody[api.WritePauseStateForTest](t, parked).Parked {
		t.Fatalf("the edit's upload did not park: %d %s", parked.Code, parked.Body)
	}
	approved := apitest.ReviewDocument(t, f.Bob, f.Artifact, "", "approved", "")
	apitest.RequireCommandStatus(t, "release the upload", apitest.DispatchRequest(t, f.Alice, http.MethodDelete, pause, nil, ""), http.StatusOK)
	apitest.RequireAgentCode(t, testwait.Receive(t, "the edit's call", called), agentwire.CodeRowWaits)
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("an edit wrote over an approval given while its upload waited: %q", got)
	}
	again := f.ReadPlan(t, path)
	if again.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want the row waiting for Alice again, got %+v", again.Rows[0])
	}
	requireEditRow(t, again.Rows[0], "Edit the spec", &goingplan.VoidedApproval{By: apitest.CommandWitnessBob, Version: approved.Version})
}

func TestCommandBarKeepsAListItEditedThatSomeoneChangedToOtherItems(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	const listed = "# Export service\n\n- Keep exports 7 days.\n- Keep one file.\n"
	f.Upload(t, listed)
	f.Blocks = topLevelBlockIDs(t, f.Alice, f.Artifact)
	path, client := f.Propose(t, "edit the spec directly", f.Edit(t, 1, "- Keep exports 7 days.\n- Keep one file.", "- Keep exports 30 days."))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	f.Upload(t, "# Export service\n\n- Keep exports 60 days.\n")
	later := f.Text(t)
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), false, api.GoingEditChangedForTest)
	if got := f.Text(t); got != later {
		t.Fatalf("Undo wrote over the list someone else changed: %q, want %q", got, later)
	}
}

func TestCommandBarUndoesTheBlocksItEditedAndNoOthers(t *testing.T) {
	t.Parallel()
	edited := strings.Replace(blocksDocument, apitest.BlocksBefore, apitest.BlocksAfter, 1)
	removed := strings.Replace(blocksDocument, apitest.BlocksBefore+"\n\n", "", 1)
	for name, tc := range map[string]struct {
		after, later, want string
		ok                 bool
	}{
		"someone added a line to the edited block": {after: apitest.BlocksAfter,
			later: strings.Replace(blocksDocument, apitest.BlocksBefore, apitest.BlocksAfter+"\nBob adds a condition.", 1)},
		"the edited block changed and another block says what it said": {after: apitest.BlocksAfter,
			later: strings.Replace(blocksDocument, apitest.BlocksBefore, "Exports keep 60 days.", 1) + "\n## Another service\n\n" + apitest.BlocksAfter + "\n"},
		"another block says the same and the edited block stands": {after: apitest.BlocksAfter, later: edited + "\n" + apitest.BlocksAfter + "\n",
			want: blocksDocument + "\n" + apitest.BlocksAfter + "\n", ok: true},
		"a removed block comes back":                  {later: removed, want: blocksDocument, ok: true},
		"someone wrote where the removed block stood": {later: strings.Replace(removed, "## Limits", "Exports keep 14 days.\n\n## Limits", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			path, client := f.Propose(t, "edit the spec directly", f.Edit(t, 1, apitest.BlocksBefore, tc.after))
			plan := f.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			f.Upload(t, tc.later)
			later := f.Text(t)
			res := apitest.ReverseCommand(f.Alice, path)
			apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
			requireOneUndoField(t, res.Body.Bytes(), tc.ok, api.GoingEditChangedForTest)
			want := later
			if tc.ok {
				want = tc.want
			}
			if got := f.Text(t); got != want {
				t.Fatalf("after Undo the document reads %q, want %q", got, want)
			}
		})
	}
}

func TestCommandBarEditsSeveralPlacesOfADocumentInOneRowAndOneVersion(t *testing.T) {
	t.Parallel()
	const (
		tide   = "Keep the tide notice here."
		noted  = "Keep the tide notice in this spec."
		closed = "## Limits and holds"
	)
	for name, tc := range map[string]struct {
		later, want string
		ok          bool
	}{
		"both places stand":           {later: "", ok: true},
		"someone changed one of them": {later: "# Export service\n\n" + apitest.BlocksAfter + "\n\n" + closed + "\n\nA file holds at most 10,000 rows.\n\nKeep no tide notice.\n"},
		"someone changed the other":   {later: "# Export service\n\nExports keep 60 days.\n\n" + closed + "\n\nA file holds at most 10,000 rows.\n\n" + noted + "\n"},
		"someone changed the text between": {later: "# Export service\n\n" + apitest.BlocksAfter + "\n\n" + closed + "\n\nA file holds at most 50,000 rows.\n\n" + noted + "\n", ok: true,
			want: "# Export service\n\n" + apitest.BlocksBefore + "\n\n## Limits\n\nA file holds at most 50,000 rows.\n\n" + tide + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			versions := f.Versions(t)
			path, client := f.Propose(t, "edit the spec directly", f.Edits(t,
				map[string]string{"block": f.Blocks[1], "before": apitest.BlocksBefore, "after": apitest.BlocksAfter},
				map[string]string{"block": f.Blocks[2], "before": "## Limits", "after": closed},
				map[string]string{"block": f.Blocks[4], "before": tide, "after": noted}))
			plan := f.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			edited := "# Export service\n\n" + apitest.BlocksAfter + "\n\n" + closed + "\n\nA file holds at most 10,000 rows.\n\n" + noted + "\n"
			if got := f.Text(t); got != edited {
				t.Fatalf("the edit of three places wrote %q, want %q", got, edited)
			}
			if wrote := f.Versions(t) - versions; wrote != 1 {
				t.Fatalf("the edit of three places wrote %d versions, want one", wrote)
			}
			if tc.later != "" {
				f.Upload(t, tc.later)
			}
			later := f.Text(t)
			res := apitest.ReverseCommand(f.Alice, path)
			apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
			requireOneUndoField(t, res.Body.Bytes(), tc.ok, api.GoingEditChangedForTest)
			want := later
			switch {
			case tc.want != "":
				want = tc.want
			case tc.ok:
				want = blocksDocument
			}
			if got := f.Text(t); got != want {
				t.Fatalf("after Undo the document reads %q, want %q", got, want)
			}
		})
	}
}

func TestCommandBarUndoesTwoRemovalsBesideOneBlock(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.Propose(t, "edit the spec directly", f.Edits(t,
		map[string]string{"block": f.Blocks[0], "before": "# Export service", "after": ""},
		map[string]string{"block": f.Blocks[2], "before": "## Limits", "after": ""}))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	if got, want := f.Text(t), "Exports keep 7 days.\n\nA file holds at most 10,000 rows.\n\nKeep the tide notice here.\n"; got != want {
		t.Fatalf("the edit wrote %q, want %q", got, want)
	}
	res := apitest.ReverseCommand(f.Alice, path)
	apitest.RequireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), true, "")
	if got := f.Text(t); got != blocksDocument {
		t.Fatalf("after Undo the document reads %q, want %q", got, blocksDocument)
	}
}

func TestCommandBarSaysWhyItWritesNoAskBlockIntoADocument(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "CSV export keeps files", blocksDocument)
	blocks := topLevelBlockIDs(t, w.Alice, issue.PrimaryArtifactID)
	written := apitest.CommandJSON(t, map[string]any{"parts": []map[string]any{{"id": "1", "summary": apitest.EditSummary,
		"blocks": []map[string]string{{"id": blocks[1], "markdown": ":::ask{#q1 urgency=\"med\"}\nWhich one?\n\n- A\n- B\n:::"}}}}})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:document", "direct"},
		Picks: map[string]string{"document": issue.PrimaryArtifactID, "do:1": "change"}}, string(written))
	path := w.Ask(t, api.GoingRunInputForTest{Words: "edit the spec directly: ask which one", Line: "do",
		Context: &api.GoingContextInputForTest{Path: "/issues/" + issue.Key + "/spec", Issue: issue.Key, Project: apitest.CommandWitnessProject}})
	if run := w.Reaches(t, path, "done"); run.Plan != nil {
		t.Fatalf("a direct edit holding an ask block made a plan: %+v", run.Plan)
	}
	if got, want := w.Replies(t, path), "I write no ask block into a document, because an ask block there opens an ask to people."; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
}

func TestCommandBarRefusesADirectEditThatLeavesNoText(t *testing.T) {
	t.Parallel()
	const (
		tookText = "After that edit, spec.md would have no text, because the edit takes all its text out. A direct edit leaves some text in a document. Say what it should hold instead."
		noText   = "After that edit, spec.md would have no text. A direct edit leaves some text in a document. Say what it should hold instead."
		picture  = "![Export flow](https://example.com/export-flow.png)"
	)
	for name, tc := range map[string]struct{ document, left, want string }{
		"no block":                     {blocksDocument, "", tookText},
		"an empty heading":             {blocksDocument, "#", tookText},
		"an empty quote":               {blocksDocument, ">", tookText},
		"an empty code block":          {blocksDocument, "```\n```", tookText},
		"a picture moved, and no text": {picture + "\n", "![Export flow](https://example.com/export-flow-2.png)", noText},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "CSV export keeps files", tc.document)
			f := testserver.BlocksFixture{CommandWitness: w, Issue: issue.Key, Artifact: issue.PrimaryArtifactID}
			before := f.Text(t)
			blocks := topLevelBlockIDs(t, w.Alice, issue.PrimaryArtifactID)
			picks := map[string]string{"document": issue.PrimaryArtifactID}
			for index := range blocks {
				picks["do:"+strconv.Itoa(index)] = "remove"
			}
			kept := []map[string]string{}
			if tc.left != "" {
				picks["do:0"], kept = "change", []map[string]string{{"id": blocks[0], "markdown": tc.left}}
			}
			written := apitest.CommandJSON(t, map[string]any{"parts": []map[string]any{{"id": "1", "summary": "This leaves no text.", "blocks": kept}}})
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:document", "direct"}, Picks: picks}, string(written))
			path := w.Ask(t, api.GoingRunInputForTest{Words: "edit the spec directly: take everything out", Line: "do",
				Context: &api.GoingContextInputForTest{Path: "/issues/" + issue.Key + "/spec", Issue: issue.Key, Project: apitest.CommandWitnessProject}})
			run := testwait.Until(t, "the run to plan or answer", func() (api.GoingRunWithPlanForTest, bool) {
				run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, ""))
				return run, run.State == "waiting" || run.State == "done" || run.State == "failed"
			})
			if run.State != "done" || run.Plan != nil {
				t.Fatalf("a direct edit that leaves %s ended %q with the plan %+v", name, run.State, run.Plan)
			}
			if got := w.Replies(t, path); got != tc.want {
				t.Fatalf("reply = %q, want %q; the reply says the edit takes text out only when the document had text", got, tc.want)
			}
			if got := f.Text(t); got != before {
				t.Fatalf("the refused edit changed the document from %q to %q", before, got)
			}
		})
	}
}
