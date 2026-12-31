//go:build testhooks

package going_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newCommandDocument(t *testing.T) testserver.CommandDocumentFixture {
	t.Helper()
	return testserver.SeedCommandDocument(t, newHeaderCommandWitness(t))
}

func requireCommandDocumentEditResult(t *testing.T, result core.EditArtifactResponseForTest) {
	t.Helper()
	if result.Applied != 3 || !result.Changed || len(result.LostOps) != 0 || result.Version == nil || result.Version.Number != 2 ||
		!result.Version.Named || result.Version.Summary == nil || *result.Version.Summary != testserver.CommandDocumentSummary {
		t.Fatalf("want one named version for the move and both replacements, got %+v", result)
	}
}

// The two ordinary routes are independent positive controls for the fixture and
// targets. Running the direct edit in place of posting the suggestion produces
// the same final markdown but must break the before-Accept document equality.
func TestCommandDocumentRegisteredRouteControls(t *testing.T) {
	t.Parallel()
	t.Run("suggestion_and_accept", func(t *testing.T) {
		f := newCommandDocument(t)
		before := f.Document(t)
		id := f.PostSuggestion(t, testserver.CommandDocumentQuote, testserver.CommandDocumentReplacement)
		f.RequireDocument(t, "standard suggestion before Accept", before)
		f.RequireSuggestions(t, 1, 1)
		if got := f.RequireOpenRevision(t); got != id {
			t.Fatalf("stored standard suggestion = %q, want %q", got, id)
		}
		f.Accept(t, id)
		f.RequireDocument(t, "standard suggestion after Accept", testserver.CommandDocumentState{Markdown: testserver.CommandDocumentAfter, Version: 2, VersionCount: 2})
		f.RequireSuggestions(t, 1, 0)
	})
	t.Run("direct_edit_breaks_before_accept_equality", func(t *testing.T) {
		f := newCommandDocument(t)
		before := f.Document(t)
		tool, ok := goingtools.Lookup(testserver.CommandDocumentEditTool)
		if !ok || len(tool.Routes) != 1 {
			t.Fatalf("%s has no unique versioned document route: %+v", testserver.CommandDocumentEditTool, tool.Routes)
		}
		route := tool.Routes[0]
		path := strings.ReplaceAll(route.Pattern, "{id}", f.Artifact)
		res := apitest.DispatchRequest(t, f.Alice, route.Method, path, f.DirectEdit(), "")
		apitest.RequireCommandStatus(t, "apply direct versioned edit", res, http.StatusOK)
		requireCommandDocumentEditResult(t, apitest.DecodeBody[core.EditArtifactResponseForTest](t, res))
		if got := f.Document(t); got == before {
			t.Fatal("direct-edit control failed to break before-Accept equality")
		}
		f.RequireDocument(t, "standard direct edit, without Accept", testserver.CommandDocumentState{Markdown: testserver.CommandDocumentAfter, Version: 2, VersionCount: 2})
		f.RequireSuggestions(t, 0, 0)
	})
}

func TestCommandDocumentRevisionWaitsForAccept(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.Document(t)
	f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	f.RequireDocument(t, "after approved row, before Accept", before)
	f.RequireSuggestions(t, 1, 1)
	f.Accept(t, f.RequireOpenRevision(t))
	f.RequireDocument(t, "after Accept (map, gate, then untouched tide notice)", testserver.CommandDocumentState{Markdown: testserver.CommandDocumentAfter, Version: 2, VersionCount: 2})
	f.RequireSuggestions(t, 1, 0)
}

func TestCommandDocumentExplicitDirectEditCreatesVersion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	args := f.DirectEdit()
	args["artifact"] = f.Artifact
	plan := f.ApproveDocument(t, "Edit the spec directly. "+testserver.CommandDocumentWords, agentwire.PlanChange{
		Tool: testserver.CommandDocumentEditTool, Arguments: apitest.CommandJSON(t, args),
	}, 0)
	f.RequireDocument(t, "after approved direct edit, without Accept", testserver.CommandDocumentState{Markdown: testserver.CommandDocumentAfter, Version: 2, VersionCount: 2})
	f.RequireSuggestions(t, 0, 0)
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
	unrelated := f.PostSuggestion(t, "Keep the tide notice here.", "Keep the tide notice at the end.")
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 1)
	f.RequireDocument(t, "after approved suggestion, before Undo", before)
	f.RequireSuggestions(t, 2, 2)
	id := f.RequireOpenRevision(t)
	if posted := f.ReadSuggestion(t, id); posted.Author.ID != apitest.CommandWitnessAlice ||
		posted.Author.Act == nil || posted.Author.Act.Agent != model.ActAgentCommandBar || posted.Author.Act.Run != plan.Run {
		t.Fatalf("suggestion did not record person %q and command run %q: author=%q act=%+v",
			apitest.CommandWitnessAlice, plan.Run, posted.Author.ID, posted.Author.Act)
	}
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.Artifact) + "/edits"
	changed := apitest.DispatchRequest(t, f.Bob, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	apitest.RequireCommandStatus(t, "write a later version through the ordinary edit route", changed, http.StatusOK)
	later := testserver.CommandDocumentState{Markdown: strings.Replace(testserver.CommandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), Version: 2, VersionCount: 2}
	f.RequireDocument(t, "after a later edit, before Undo", later)
	res := apitest.ReverseCommand(f.Alice, apitest.CommandBarRuns+"/"+plan.Run)
	apitest.RequireCommandStatus(t, "Undo the run with an open suggestion", res, http.StatusOK)
	if undo := apitest.DecodeBody[goingplan.Undo](t, res); undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 {
		t.Fatalf("Undo did not account for the run's suggestion row: %s", res.Body)
	}
	f.RequireDocument(t, "after Undo (later text and version survive)", later)
	f.RequireSuggestions(t, 2, 1)
	if rejected := f.ReadSuggestion(t, id); rejected.Suggestion == nil || rejected.Suggestion.Accepted == nil ||
		*rejected.Suggestion.Accepted || !rejected.Resolved || rejected.ResolvedBy == nil ||
		rejected.ResolvedBy.ID != apitest.CommandWitnessAlice || rejected.ResolvedBy.Act == nil ||
		rejected.ResolvedBy.Act.Agent != model.ActAgentCommandBar || rejected.ResolvedBy.Act.Run != plan.Run {
		t.Fatalf("Undo did not reject the run's open suggestion: %+v", rejected)
	}
	if other := f.ReadSuggestion(t, unrelated); other.Suggestion == nil || other.Suggestion.Accepted != nil || other.Resolved {
		t.Fatalf("Undo changed a suggestion not made by the run: %+v", other)
	}
}

func TestKeyedReversalChecksTheArtifactOfItsHeldSuggestion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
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

	apitest.RetireTestDocument(t, f.Db, f.Artifact)
	apitest.RequireCommandStatus(t, "the containing issue is still visible",
		apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v2/issues/"+f.Issue, nil, ""), http.StatusOK)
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

// TestAnUndoAnswersARemovedDocumentAsAHiddenOne: an author who does not see every row gets one answer for a run whose
// document was removed and for a run whose document is hidden, with nothing left to reverse and beside a visible change.
// An author who sees every row is told nothing of a removed document.
func TestAnUndoAnswersARemovedDocumentAsAHiddenOne(t *testing.T) {
	t.Parallel()
	removed := func(t *testing.T, f testserver.CommandDocumentFixture) {
		apitest.RetireTestDocument(t, f.Db, f.Artifact)
	}
	hidden := func(t *testing.T, f testserver.CommandDocumentFixture) {
		apitest.SeedExec(t, f.Db, "hide the document's project", `update projects set owner=$1, visibility='private' where key=$2`,
			apitest.CommandWitnessBob, apitest.CommandWitnessProject)
	}
	undo := func(t *testing.T, beside, private bool, take func(*testing.T, testserver.CommandDocumentFixture)) *httptest.ResponseRecorder {
		t.Helper()
		f := newCommandDocument(t)
		changes, rows, ticks := []agentwire.PlanChange{f.SuggestChange(t)}, []int{0}, []apitest.CommandTick{{Row: 0, Tick: true}}
		if beside {
			dock := testserver.CreateTestIssue(t, f.Alice, "DOCKS", "Dock work")
			changes = append(changes, apitest.E4Rename(t, dock, "Renamed dock work"))
			rows, ticks = append(rows, 1), append(ticks, apitest.CommandTick{Row: 1, Tick: true})
		}
		path, client := f.Propose(t, testserver.CommandDocumentWords, changes...)
		plan := f.ReadPlan(t, path)
		apitest.RequireCommandStatus(t, "approve the changes", f.Review(t, path, plan, ticks...), http.StatusOK)
		apitest.ApplyCommandRows(t, client, plan.Run, rows)
		if private {
			testserver.CreateTestIssue(t, f.Bob, "VAULT", "Private work")
			apitest.SeedExec(t, f.Db, "make another project private", `update projects set owner=$1, visibility='private' where key='VAULT'`,
				apitest.CommandWitnessBob)
		}
		take(t, f)
		return apitest.ReverseCommand(f.Alice, path)
	}
	requireVisibleChangeAlone := func(t *testing.T, res *httptest.ResponseRecorder, unavailable int) goingplan.Undo {
		t.Helper()
		apitest.RequireCommandStatus(t, "Undo beside a visible change", res, http.StatusOK)
		answer := apitest.DecodeBody[goingplan.Undo](t, res)
		if answer.Unavailable != unavailable || len(answer.Lines) != 1 || answer.Lines[0].Row != 1 {
			t.Fatalf("Undo did not answer the visible change and %d unavailable: %s", unavailable, res.Body)
		}
		answer.Run = ""
		return answer
	}
	t.Run("nothing_left_to_reverse", func(t *testing.T) {
		gone, unseen := undo(t, false, true, removed), undo(t, false, true, hidden)
		apitest.RequireCommandStatus(t, "Undo of a removed document", gone, http.StatusConflict)
		apitest.RequireCommandStatus(t, "Undo of a hidden document", unseen, http.StatusConflict)
		if code, _ := testserver.RefusalOf(t, gone); code != apicode.GoingPlanChanged.Name() || gone.Body.String() != unseen.Body.String() {
			t.Errorf("Undo tells a removed document from a hidden one: %s and %s", gone.Body, unseen.Body)
		}
	})
	t.Run("beside_a_visible_change", func(t *testing.T) {
		gone := requireVisibleChangeAlone(t, undo(t, true, true, removed), 1)
		unseen := requireVisibleChangeAlone(t, undo(t, true, true, hidden), 1)
		if !reflect.DeepEqual(gone, unseen) {
			t.Errorf("Undo tells a removed document from a hidden one: %+v and %+v", gone, unseen)
		}
	})
	t.Run("an_author_who_sees_every_row", func(t *testing.T) {
		requireVisibleChangeAlone(t, undo(t, true, false, removed), 0)
	})
}

func TestCommandDocumentChangedAfterApprovalDoesNotPost(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	path, client := f.Propose(t, testserver.CommandDocumentWords, f.SuggestChange(t))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the original document plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.Artifact) + "/edits"
	edited := apitest.DispatchRequest(t, f.Alice, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	apitest.RequireCommandStatus(t, "change the document before the worker starts", edited, http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, agentwire.CodeRowWaits)
	f.RequireDocument(t, "after the stale worker's refusal", testserver.CommandDocumentState{
		Markdown: strings.Replace(testserver.CommandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), Version: 2, VersionCount: 2,
	})
	f.RequireSuggestions(t, 0, 0)
	next := f.ReadPlan(t, path)
	if next.State != agentwire.StateWaiting || next.Version == plan.Version {
		t.Fatalf("the changed document needs a fresh approval: %+v", next)
	}
}

func TestCommandDocumentWriteRaceRequiresFreshApproval(t *testing.T) {
	t.Parallel()
	f := testserver.SeedCommandDocument(t, testserver.NewCommandWitness(t))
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

	path, client := f.Propose(t, testserver.CommandDocumentWords, f.SuggestChange(t))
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
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.Artifact) + "/edits"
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
	later := testserver.CommandDocumentState{Markdown: strings.Replace(testserver.CommandDocumentBefore, "Harbour access.", bobText, 1), Version: 2, VersionCount: 2}
	f.RequireDocument(t, "after the stale write attempt, only Bob's edit remains", later)
	f.RequireSuggestions(t, 0, 0)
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
	f.RequireDocument(t, "after fresh approval, before accepting the suggestion", later)
	f.RequireSuggestions(t, 1, 1)
	f.Accept(t, f.RequireOpenRevision(t))
	f.RequireDocument(t, "accepting the still-usable suggestion preserves Bob's edit", testserver.CommandDocumentState{
		Markdown: strings.Replace(testserver.CommandDocumentAfter, "Harbour access.", bobText, 1), Version: 3, VersionCount: 3,
	})
}

func TestCommandDocumentAcceptsSettlementOfTheReviewedText(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{testserver.CommandSuggestTool, testserver.CommandDocumentEditTool} {
		t.Run(tool, func(t *testing.T) {
			f := testserver.SeedCommandDocument(t, newHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{
				DocumentSocket: true, Settle: apitest.PastTheRun,
			}))
			documents := api.ServerDepsForTest(f.Server).Docs.(testserver.ContentWriteRecorder).Service
			peer := apitest.ConnectPeerAs(t, documents, f.Artifact, apitest.CommandWitnessBob)
			stored := apitest.StoredUpdateCount(t, f.Db, f.Artifact)
			peer.Edit(t, apitest.ReplaceFirstParagraph("Harbour access.", "Harbour access notice."))
			peer.Barrier(t)
			apitest.AwaitStoredUpdates(t, f.Db, f.Artifact, stored+1)
			live := strings.Replace(testserver.CommandDocumentBefore, "Harbour access.", "Harbour access notice.", 1)
			f.RequireDocument(t, "before review with Bob's edit still unsettled", testserver.CommandDocumentState{Markdown: live, Version: 1, VersionCount: 1})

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
			change := f.SuggestChange(t)
			if tool == testserver.CommandDocumentEditTool {
				args := f.DirectEdit()
				args["artifact"] = f.Artifact
				change = agentwire.PlanChange{Tool: tool, Arguments: apitest.CommandJSON(t, args)}
			}
			path, client := f.Propose(t, testserver.CommandDocumentWords, change)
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
			apitest.SettledVersion(t, f.Alice, documents, f.Artifact, 2)
			f.RequireDocument(t, "settlement stores the same live text", testserver.CommandDocumentState{Markdown: live, Version: 2, VersionCount: 2})
			_, _, token, err := documents.PreviewSuggestion(t.Context(), f.Artifact, testserver.CommandDocumentQuote, testserver.CommandDocumentReplacement, nil)
			if err != nil || token != reviewed.Token {
				t.Fatalf("settlement changed the reviewed content token: %q, want %q (%v)", token, reviewed.Token, err)
			}
			resume()
			got := testwait.Receive(t, "the reviewed write after document settlement", done)
			if got.err != nil || got.answer.Status < 200 || got.answer.Status >= 300 {
				t.Fatalf("settlement alone refused the approved write: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
			}
			if tool == testserver.CommandSuggestTool {
				f.RequireSuggestions(t, 1, 1)
				f.RequireDocument(t, "the suggestion leaves the reviewed text intact", testserver.CommandDocumentState{Markdown: live, Version: 2, VersionCount: 2})
			} else {
				after := strings.Replace(testserver.CommandDocumentAfter, "Harbour access.", "Harbour access notice.", 1)
				f.RequireSuggestions(t, 0, 0)
				f.RequireDocument(t, "the direct edit preserves Bob's edit", testserver.CommandDocumentState{Markdown: after, Version: 3, VersionCount: 3})
			}
		})
	}
}
