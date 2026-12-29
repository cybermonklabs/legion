//go:build testhooks

package going_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandDocumentBefore      = "Harbour access.\n\nNorth gate opens at eight.\n\nSee the old ferry map.\n\nKeep the tide notice here.\n"
	commandDocumentAfter       = "Harbour access.\n\nSee the current ferry map.\n\nNorth gate opens at nine.\n\nKeep the tide notice here.\n"
	commandDocumentQuote       = "North gate opens at eight. See the old ferry map."
	commandDocumentReplacement = "See the current ferry map.\n\nNorth gate opens at nine."
	commandDocumentRationale   = "Put the map before the opening time. Give the updated time and map."
	commandDocumentWords       = "Revise the spec so the current ferry map is before the north gate opening time, and change the time to nine."
	commandDocumentSummary     = "Place the current map before the new opening time"
	commandSuggestTool         = "dispatch_suggest"
	commandDocumentEditTool    = "dispatch_doc_edit"
)

type commandDocumentFixture struct {
	testserver.CommandWitness
	issue, artifact string
	blocks          []apitest.DocumentPreconditionBlock
}

type commandDocumentState struct {
	markdown              string
	version, versionCount int
}

func newCommandDocument(t *testing.T) commandDocumentFixture {
	t.Helper()
	return seedCommandDocument(t, newHeaderCommandWitness(t))
}

func seedCommandDocument(t *testing.T, w testserver.CommandWitness) commandDocumentFixture {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", commandDocumentBefore)
	f := commandDocumentFixture{CommandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID}
	f.requireDocument(t, "seed", commandDocumentState{commandDocumentBefore, 1, 1})
	f.requireSuggestions(t, 0, 0)
	f.blocks = apitest.ReadDocumentPreconditionBlocks(t, w.Alice, f.artifact)
	if len(f.blocks) != 4 || f.blocks[1].ID == f.blocks[2].ID || f.blocks[1].Token == f.blocks[2].Token {
		t.Fatalf("seed must expose four blocks with two distinct guarded targets: %+v", f.blocks)
	}
	return f
}

func (f commandDocumentFixture) Document(t *testing.T) commandDocumentState {
	t.Helper()
	path := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact)
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, path+"?include=text", nil, "")
	apitest.RequireCommandStatus(t, "read live spec and its version history count", res, http.StatusOK)
	got := apitest.DecodeBody[core.ArtifactV2ForTest](t, res)
	if got.ID != f.artifact || got.Markdown == nil || got.LatestVersion == nil || got.VersionCount < 1 {
		t.Fatalf("read did not find the seeded versioned spec: %s", res.Body)
	}
	return commandDocumentState{*got.Markdown, *got.LatestVersion, got.VersionCount}
}

func (f commandDocumentFixture) requireDocument(t *testing.T, stage string, want commandDocumentState) {
	t.Helper()
	if got := f.Document(t); got != want {
		t.Fatalf("%s: spec markdown = %q, latest version = %d, versions = %d; want %q, %d, %d",
			stage, got.markdown, got.version, got.versionCount, want.markdown, want.version, want.versionCount)
	}
}

func (f commandDocumentFixture) requireSuggestions(t *testing.T, wantTotal, wantOpen int) {
	t.Helper()
	var total, open int
	if err := f.Db.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where not resolved and suggestion->>'accepted' is null and deleted_at is null)
		from comments where suggestion is not null and
		(issue_key = $1 or artifact_id::text = $2 or anchor->>'artifact_id' = $2)`, f.issue, f.artifact).
		Scan(&total, &open); err != nil {
		t.Fatalf("count stored suggestions: %v", err)
	}
	if total != wantTotal || open != wantOpen {
		t.Fatalf("spec has %d stored suggestions (%d open), want %d (%d open)", total, open, wantTotal, wantOpen)
	}
}

func (f commandDocumentFixture) readSuggestion(t *testing.T, id string) model.Comment {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v1/comments/"+id, nil, "")
	apitest.RequireCommandStatus(t, "read stored suggestion", res, http.StatusOK)
	return apitest.DecodeBody[struct{ Comment model.Comment }](t, res).Comment
}

func (f commandDocumentFixture) requireOpenRevision(t *testing.T) string {
	t.Helper()
	var id string
	if err := f.Db.Pool.QueryRow(t.Context(), `select id::text from comments
		where anchor->>'artifact_id' = $1 and anchor->>'quote' = $2 and suggestion is not null`,
		f.artifact, commandDocumentQuote).Scan(&id); err != nil {
		t.Fatalf("find the suggestion on both target blocks: %v", err)
	}
	got := f.readSuggestion(t, id)
	if got.ID != id || got.Anchor == nil || got.Anchor.ArtifactID != f.artifact || got.Anchor.Orphaned ||
		got.Suggestion == nil || got.Suggestion.ReplaceWith != commandDocumentReplacement || got.Resolved || got.Suggestion.Accepted != nil {
		t.Fatalf("want a live, open replacement on the seeded spec, got %+v", got)
	}
	return id
}

func (f commandDocumentFixture) accept(t *testing.T, id string) {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]string{"state": "accepted"}, "")
	apitest.RequireCommandStatus(t, "Accept the open suggestion", res, http.StatusOK)
	got := f.readSuggestion(t, id)
	if got.Suggestion == nil || got.Suggestion.Accepted == nil || !*got.Suggestion.Accepted || !got.Resolved {
		t.Fatalf("Accept did not settle the suggestion: %+v", got)
	}
}

func (f commandDocumentFixture) directEdit() map[string]any {
	return map[string]any{
		"ops": []map[string]string{
			{"op": "move", "block": f.blocks[2].ID, "before": "block:" + f.blocks[1].ID},
			{"op": "replace", "find": "See the old ferry map.", "with": "See the current ferry map."},
			{"op": "replace", "find": "North gate opens at eight.", "with": "North gate opens at nine."},
		},
		"precondition": map[string][]apitest.DocumentPreconditionBlock{"blocks": f.blocks[1:3]},
		"summary":      commandDocumentSummary,
	}
}

func (f commandDocumentFixture) suggestChange(t *testing.T) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: commandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]string{
		"issue": f.issue, "artifact": f.artifact, "quote": commandDocumentQuote,
		"replace_with": commandDocumentReplacement, "body": commandDocumentRationale,
	})}
}

func (f commandDocumentFixture) approveDocument(t *testing.T, words string, change agentwire.PlanChange, openBefore int) goingplan.Plan {
	t.Helper()
	before := f.Document(t)
	path, client := f.Propose(t, words, change)
	plan := f.ReadPlan(t, path)
	if plan.State != agentwire.StateWaiting || len(plan.Rows) != 1 || plan.Rows[0].Tool != change.Tool || plan.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want one waiting %s row, got %+v", change.Tool, plan)
	}
	var preview struct {
		Diff string `json:"diff"`
	}
	if err := json.Unmarshal(plan.Rows[0].After, &preview); err != nil ||
		!strings.Contains(preview.Diff, "+See the current ferry map.\n") ||
		!strings.Contains(preview.Diff, "+North gate opens at nine.\n") ||
		strings.Index(preview.Diff, "+See the current ferry map.\n") > strings.Index(preview.Diff, "+North gate opens at nine.\n") {
		t.Fatalf("review must show the actual reordered document diff: %q (%v)", preview.Diff, err)
	}
	f.requireDocument(t, "before Approve", before)
	f.requireSuggestions(t, openBefore, openBefore)
	apitest.RequireCommandStatus(t, "approve only the displayed doc row", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	f.requireDocument(t, "after Approve, before the leased worker runs", before)
	f.requireSuggestions(t, openBefore, openBefore)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	return plan
}

func requireCommandDocumentEditResult(t *testing.T, result core.EditArtifactResponseForTest) {
	t.Helper()
	if result.Applied != 3 || !result.Changed || len(result.LostOps) != 0 || result.Version == nil || result.Version.Number != 2 ||
		!result.Version.Named || result.Version.Summary == nil || *result.Version.Summary != commandDocumentSummary {
		t.Fatalf("want one named version for the move and both replacements, got %+v", result)
	}
}

func (f commandDocumentFixture) postSuggestion(t *testing.T, quote, replacement string) string {
	t.Helper()
	tool, ok := goingtools.Lookup(commandSuggestTool)
	if !ok {
		t.Fatalf("%s is absent from the route inventory", commandSuggestTool)
	}
	for _, route := range tool.Routes {
		if route.Path["key"] != "issue" {
			continue
		}
		path := strings.ReplaceAll(route.Pattern, "{key}", f.issue)
		res := apitest.DispatchRequest(t, f.Alice, route.Method, path, map[string]any{
			"body":       commandDocumentRationale,
			"anchor":     map[string]string{"artifact": f.artifact, "quote": quote},
			"suggestion": map[string]string{"replace_with": replacement},
		}, "")
		apitest.RequireCommandStatus(t, "post a standard suggestion", res, http.StatusCreated)
		return apitest.DecodeBody[model.Comment](t, res).ID
	}
	t.Fatalf("%s has no registered issue route", commandSuggestTool)
	return ""
}

// The two ordinary routes are independent positive controls for the fixture and
// targets. Running the direct edit in place of posting the suggestion produces
// the same final markdown but must break the before-Accept document equality.
func TestCommandDocumentRegisteredRouteControls(t *testing.T) {
	t.Parallel()
	t.Run("suggestion_and_accept", func(t *testing.T) {
		f := newCommandDocument(t)
		before := f.Document(t)
		id := f.postSuggestion(t, commandDocumentQuote, commandDocumentReplacement)
		f.requireDocument(t, "standard suggestion before Accept", before)
		f.requireSuggestions(t, 1, 1)
		if got := f.requireOpenRevision(t); got != id {
			t.Fatalf("stored standard suggestion = %q, want %q", got, id)
		}
		f.accept(t, id)
		f.requireDocument(t, "standard suggestion after Accept", commandDocumentState{commandDocumentAfter, 2, 2})
		f.requireSuggestions(t, 1, 0)
	})
	t.Run("direct_edit_breaks_before_accept_equality", func(t *testing.T) {
		f := newCommandDocument(t)
		before := f.Document(t)
		tool, ok := goingtools.Lookup(commandDocumentEditTool)
		if !ok || len(tool.Routes) != 1 {
			t.Fatalf("%s has no unique versioned document route: %+v", commandDocumentEditTool, tool.Routes)
		}
		route := tool.Routes[0]
		path := strings.ReplaceAll(route.Pattern, "{id}", f.artifact)
		res := apitest.DispatchRequest(t, f.Alice, route.Method, path, f.directEdit(), "")
		apitest.RequireCommandStatus(t, "apply direct versioned edit", res, http.StatusOK)
		requireCommandDocumentEditResult(t, apitest.DecodeBody[core.EditArtifactResponseForTest](t, res))
		if got := f.Document(t); got == before {
			t.Fatal("direct-edit control failed to break before-Accept equality")
		}
		f.requireDocument(t, "standard direct edit, without Accept", commandDocumentState{commandDocumentAfter, 2, 2})
		f.requireSuggestions(t, 0, 0)
	})
}

func TestCommandDocumentRevisionWaitsForAccept(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.Document(t)
	f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
	f.requireDocument(t, "after approved row, before Accept", before)
	f.requireSuggestions(t, 1, 1)
	f.accept(t, f.requireOpenRevision(t))
	f.requireDocument(t, "after Accept (map, gate, then untouched tide notice)", commandDocumentState{commandDocumentAfter, 2, 2})
	f.requireSuggestions(t, 1, 0)
}

func TestCommandDocumentExplicitDirectEditCreatesVersion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	args := f.directEdit()
	args["artifact"] = f.artifact
	plan := f.approveDocument(t, "Edit the spec directly. "+commandDocumentWords, agentwire.PlanChange{
		Tool: commandDocumentEditTool, Arguments: apitest.CommandJSON(t, args),
	}, 0)
	f.requireDocument(t, "after approved direct edit, without Accept", commandDocumentState{commandDocumentAfter, 2, 2})
	f.requireSuggestions(t, 0, 0)
	landings, err := goingplan.Landings(t.Context(), f.Db.Pool, plan.Run)
	if err != nil || len(landings) != 1 || landings[0].Row != 0 || landings[0].Answer.Status != http.StatusOK {
		t.Fatalf("want one successful direct-edit landing: %+v (%v)", landings, err)
	}
	var result core.EditArtifactResponseForTest
	if err := json.Unmarshal(landings[0].Answer.Body, &result); err != nil {
		t.Fatalf("decode the versioned edit response: %v", err)
	}
	requireCommandDocumentEditResult(t, result)
}

func TestCommandDocumentUndoRejectsOnlyItsOpenSuggestion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.Document(t)
	unrelated := f.postSuggestion(t, "Keep the tide notice here.", "Keep the tide notice at the end.")
	plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 1)
	f.requireDocument(t, "after approved suggestion, before Undo", before)
	f.requireSuggestions(t, 2, 2)
	id := f.requireOpenRevision(t)
	if posted := f.readSuggestion(t, id); posted.Author.ID != apitest.CommandWitnessAlice ||
		posted.Author.Act == nil || posted.Author.Act.Agent != model.ActAgentCommandBar || posted.Author.Act.Run != plan.Run {
		t.Fatalf("suggestion did not record person %q and command run %q: author=%q act=%+v",
			apitest.CommandWitnessAlice, plan.Run, posted.Author.ID, posted.Author.Act)
	}
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	changed := apitest.DispatchRequest(t, f.Bob, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	apitest.RequireCommandStatus(t, "write a later version through the ordinary edit route", changed, http.StatusOK)
	later := commandDocumentState{strings.Replace(commandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), 2, 2}
	f.requireDocument(t, "after a later edit, before Undo", later)
	res := apitest.ReverseCommand(f.Alice, apitest.CommandBarRuns+"/"+plan.Run)
	apitest.RequireCommandStatus(t, "Undo the run with an open suggestion", res, http.StatusOK)
	if undo := apitest.DecodeBody[goingplan.Undo](t, res); undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 {
		t.Fatalf("Undo did not account for the run's suggestion row: %s", res.Body)
	}
	f.requireDocument(t, "after Undo (later text and version survive)", later)
	f.requireSuggestions(t, 2, 1)
	if rejected := f.readSuggestion(t, id); rejected.Suggestion == nil || rejected.Suggestion.Accepted == nil ||
		*rejected.Suggestion.Accepted || !rejected.Resolved || rejected.ResolvedBy == nil ||
		rejected.ResolvedBy.ID != apitest.CommandWitnessAlice || rejected.ResolvedBy.Act == nil ||
		rejected.ResolvedBy.Act.Agent != model.ActAgentCommandBar || rejected.ResolvedBy.Act.Run != plan.Run {
		t.Fatalf("Undo did not reject the run's open suggestion: %+v", rejected)
	}
	if other := f.readSuggestion(t, unrelated); other.Suggestion == nil || other.Suggestion.Accepted != nil || other.Resolved {
		t.Fatalf("Undo changed a suggestion not made by the run: %+v", other)
	}
}

func TestKeyedReversalChecksTheArtifactOfItsHeldSuggestion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
	path := apitest.CommandBarRuns + "/" + plan.Run + "/reversal"
	send := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path, nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		res := httptest.NewRecorder()
		f.Alice.ServeHTTP(res, req)
		return res
	}
	const key = "reverse-visible-suggestion"
	first := send(key)
	apitest.RequireCommandStatus(t, "Undo with the document still live", first, http.StatusOK)
	undo := apitest.DecodeBody[goingplan.Undo](t, first)
	if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 ||
		len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "suggestion" || !undo.Lines[0].Fields[0].OK {
		t.Fatalf("Undo did not return a successful suggestion reversal: %s", first.Body)
	}
	visibleReplay := send(key)
	apitest.RequireCommandStatus(t, "replay while the document is live", visibleReplay, http.StatusOK)
	if !apitest.Replayed(visibleReplay) || visibleReplay.Body.String() != first.Body.String() {
		t.Fatalf("same-key Undo did not replay the visible receipt: %s", visibleReplay.Body)
	}

	apitest.RetireTestDocument(t, f.Db, f.artifact)
	apitest.RequireCommandStatus(t, "the containing issue is still visible",
		apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v2/issues/"+f.issue, nil, ""), http.StatusOK)
	hiddenReplay := send(key)
	apitest.RequireCommandStatus(t, "do not replay a receipt for a retired document", hiddenReplay, http.StatusNotFound)
	if apitest.Replayed(hiddenReplay) {
		t.Fatalf("the refusal was marked as a successful replay: %s", hiddenReplay.Body)
	}
	fresh := send("reverse-retired-suggestion")
	apitest.RequireCommandStatus(t, "omit a retired document from a fresh Undo receipt", fresh, http.StatusOK)
	if undo := apitest.DecodeBody[goingplan.Undo](t, fresh); undo.Run != plan.Run || len(undo.Lines) != 0 {
		t.Fatalf("fresh Undo returned an effect for the retired document: %s", fresh.Body)
	}
}

func TestCommandDocumentChangedAfterApprovalDoesNotPost(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	path, client := f.Propose(t, commandDocumentWords, f.suggestChange(t))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the original document plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	edited := apitest.DispatchRequest(t, f.Alice, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	apitest.RequireCommandStatus(t, "change the document before the worker starts", edited, http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, agentwire.CodeRowWaits)
	f.requireDocument(t, "after the stale worker's refusal", commandDocumentState{
		strings.Replace(commandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), 2, 2,
	})
	f.requireSuggestions(t, 0, 0)
	next := f.ReadPlan(t, path)
	if next.State != agentwire.StateWaiting || next.Version == plan.Version {
		t.Fatalf("the changed document needs a fresh approval: %+v", next)
	}
}

func TestCommandDocumentWriteRaceRequiresFreshApproval(t *testing.T) {
	t.Parallel()
	f := seedCommandDocument(t, testserver.NewCommandWitness(t))
	ctx := testwait.Context(t)

	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	var first sync.Once
	canonical := (*api.ServerGoingWritesForTest(f.Server))
	gate := http.NewServeMux()
	gate.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		first.Do(func() {
			close(entered)
			<-release
		})
		canonical.ServeHTTP(w, r)
	})
	(*api.ServerGoingWritesForTest(f.Server)) = gate

	path, client := f.Propose(t, commandDocumentWords, f.suggestChange(t))
	plan := f.ReadPlan(t, path)
	tick := apitest.CommandTick{Row: 0, Tick: true}
	apitest.RequireCommandStatus(t, "approve the original document plan", f.Review(t, path, plan, tick), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	type callResult struct {
		answer agentwire.CallAnswer
		err    error
	}
	done := make(chan callResult, 1)
	go func() {
		answer, err := client.Call(ctx, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		done <- callResult{answer, err}
	}()
	select {
	case <-entered:
	case got := <-done:
		t.Fatalf("worker answered before reaching the canonical write: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	case <-ctx.Done():
		t.Fatalf("worker did not reach the canonical write: %v", ctx.Err())
	}

	const bobText = "Harbour access notice."
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	edited := apitest.DispatchRequest(t, f.Bob, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": bobText}},
	}, "")
	apitest.RequireCommandStatus(t, "Bob edits outside the quote while the worker is held", edited, http.StatusOK)
	bobEdit := apitest.DecodeBody[core.EditArtifactResponseForTest](t, edited)
	if bobEdit.Version == nil || bobEdit.Version.Number != 2 || len(bobEdit.Version.Authors) != 1 ||
		bobEdit.Version.Authors[0].ID != apitest.CommandWitnessBob {
		t.Fatalf("want version 2 authored by Bob: %s", edited.Body)
	}
	resume()

	got := testwait.Receive(t, "the worker to answer after Bob's edit", done)
	later := commandDocumentState{strings.Replace(commandDocumentBefore, "Harbour access.", bobText, 1), 2, 2}
	f.requireDocument(t, "after the stale write attempt, only Bob's edit remains", later)
	f.requireSuggestions(t, 0, 0)
	landings, err := goingplan.Landings(t.Context(), f.Db.Pool, plan.Run)
	if err != nil {
		t.Fatalf("read the stale row's landings: %v", err)
	}
	var refusal *agentwire.Error
	if !errors.As(got.err, &refusal) || refusal.Code != agentwire.CodeRowWaits || len(landings) != 0 {
		t.Fatalf("stale suggestion: want %s and no landing; got HTTP %d %s (%v), with %d landings",
			agentwire.CodeRowWaits, got.answer.Status, got.answer.Body, got.err, len(landings))
	}

	fresh := f.ReadPlan(t, path)
	if fresh.Run != plan.Run || fresh.Number != plan.Number || fresh.State != agentwire.StateWaiting ||
		fresh.Version == plan.Version || len(fresh.Rows) != 1 || fresh.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want a refreshed waiting version of the same plan: %+v", fresh)
	}
	var base core.GoingDocumentBaseForTest
	if err := json.Unmarshal(fresh.Rows[0].Before, &base); err != nil ||
		base.Version != 2 || base.Token == "" || base.Token != bobEdit.Token {
		t.Fatalf("refreshed row did not show Bob's document version and token: %s (%v)", fresh.Rows[0].Before, err)
	}
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "command-document-race"})
	if err != nil || claim.Run != nil {
		t.Fatalf("worker claimed the run before fresh approval: %+v (%v)", claim.Run, err)
	}
	apitest.RequireCommandStatus(t, "reject approval of the old plan version", f.Review(t, path, plan, tick), http.StatusConflict)
	apitest.RequireCommandStatus(t, "approve the refreshed plan", f.Review(t, path, fresh, tick), http.StatusOK)
	apitest.ApplyCommandRows(t, client, run.ID, []int{0})
	f.requireDocument(t, "after fresh approval, before accepting the suggestion", later)
	f.requireSuggestions(t, 1, 1)
	f.accept(t, f.requireOpenRevision(t))
	f.requireDocument(t, "accepting the still-usable suggestion preserves Bob's edit", commandDocumentState{
		strings.Replace(commandDocumentAfter, "Harbour access.", bobText, 1), 3, 3,
	})
}

func TestCommandDocumentAcceptsSettlementOfTheReviewedText(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{commandSuggestTool, commandDocumentEditTool} {
		t.Run(tool, func(t *testing.T) {
			f := seedCommandDocument(t, newHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{
				DocumentSocket: true, Settle: apitest.PastTheRun,
			}))
			documents := api.ServerDepsForTest(f.Server).Docs.(testserver.ContentWriteRecorder).Service
			peer := apitest.ConnectPeerAs(t, documents, f.artifact, apitest.CommandWitnessBob)
			stored := apitest.StoredUpdateCount(t, f.Db, f.artifact)
			peer.Edit(t, apitest.ReplaceFirstParagraph("Harbour access.", "Harbour access notice."))
			peer.Barrier(t)
			apitest.AwaitStoredUpdates(t, f.Db, f.artifact, stored+1)
			live := strings.Replace(commandDocumentBefore, "Harbour access.", "Harbour access notice.", 1)
			f.requireDocument(t, "before review with Bob's edit still unsettled", commandDocumentState{live, 1, 1})

			entered, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			canonical := (*api.ServerGoingWritesForTest(f.Server))
			gate := http.NewServeMux()
			gate.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-release
				canonical.ServeHTTP(w, r)
			})
			(*api.ServerGoingWritesForTest(f.Server)) = gate
			change := f.suggestChange(t)
			if tool == commandDocumentEditTool {
				args := f.directEdit()
				args["artifact"] = f.artifact
				change = agentwire.PlanChange{Tool: tool, Arguments: apitest.CommandJSON(t, args)}
			}
			path, client := f.Propose(t, commandDocumentWords, change)
			plan := f.ReadPlan(t, path)
			var reviewed core.GoingDocumentBaseForTest
			if len(plan.Rows) != 1 || json.Unmarshal(plan.Rows[0].Before, &reviewed) != nil || reviewed.Version != 1 || reviewed.Token == "" {
				t.Fatalf("want a review of live text while version 1 is still latest: %+v", plan)
			}
			apitest.RequireCommandStatus(t, "approve the live document", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			ctx := testwait.Context(t)
			type callResult struct {
				answer agentwire.CallAnswer
				err    error
			}
			done := make(chan callResult, 1)
			go func() {
				answer, err := client.Call(ctx, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
				done <- callResult{answer, err}
			}()
			select {
			case <-entered:
			case got := <-done:
				t.Fatalf("worker did not reach the write: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
			case <-ctx.Done():
				t.Fatalf("worker did not reach the write: %v", ctx.Err())
			}
			apitest.SettledVersion(t, f.Alice, documents, f.artifact, 2)
			f.requireDocument(t, "settlement stores the same live text", commandDocumentState{live, 2, 2})
			_, _, token, err := documents.PreviewSuggestion(t.Context(), f.artifact, commandDocumentQuote, commandDocumentReplacement, nil)
			if err != nil || token != reviewed.Token {
				t.Fatalf("settlement changed the reviewed content token: %q, want %q (%v)", token, reviewed.Token, err)
			}
			resume()
			got := testwait.Receive(t, "the reviewed write after document settlement", done)
			if got.err != nil || got.answer.Status < 200 || got.answer.Status >= 300 {
				t.Fatalf("settlement alone refused the approved write: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
			}
			if tool == commandSuggestTool {
				f.requireSuggestions(t, 1, 1)
				f.requireDocument(t, "the suggestion leaves the reviewed text intact", commandDocumentState{live, 2, 2})
			} else {
				after := strings.Replace(commandDocumentAfter, "Harbour access.", "Harbour access notice.", 1)
				f.requireSuggestions(t, 0, 0)
				f.requireDocument(t, "the direct edit preserves Bob's edit", commandDocumentState{after, 3, 3})
			}
		})
	}
}
