//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestCreateIssueSuggestsSimilarOpenIssue is LEGION-550's first acceptance line: filing an issue
// whose title and body restate an open issue returns that issue among the three suggestions,
// with its status and a link.
func TestCreateIssueSuggestsSimilarOpenIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateSuggestionProject(t, handler, "SUGG")

	existing := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SUGG",
		"title":   "Archive search drops rows past offset fifty",
		"spec":    "The archive search view loses rows once the offset passes fifty because the cursor resets to the start.",
	}, "alice")
	if existing.Code != http.StatusCreated {
		t.Fatalf("create existing issue: status=%d body=%s", existing.Code, existing.Body.String())
	}
	existingIssue := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, existing)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SUGG",
		"title":   "Rows past offset fifty disappear from the archive search",
		"spec":    "A user reports the archive search view loses rows once the offset passes fifty.",
		"force":   true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create new issue: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, response)
	if created.Advice == nil || created.Advice.Suggestions == nil {
		t.Fatalf("advice.suggestions missing from %+v", created)
	}
	suggestions := created.Advice.Suggestions
	if suggestions.Outcome != "found" {
		t.Fatalf("suggestions outcome = %q, want found: %+v", suggestions.Outcome, suggestions)
	}
	found := 0
	for _, item := range suggestions.Related {
		if item.Owner.Kind == "issue" && item.Owner.Key == existingIssue.Key {
			found++
			if item.Owner.Status != "triage" || item.Href == "" {
				t.Fatalf("suggested item = %+v, want status, key and href for %s", item, existingIssue.Key)
			}
		}
		if item.ID == created.Key || item.Owner.Key == created.Key {
			t.Fatalf("suggestions include the issue that was just filed: %+v", suggestions.Related)
		}
	}
	if found != 1 {
		t.Fatalf("related suggestions = %+v, want %s among them once", suggestions.Related, existingIssue.Key)
	}
}

// TestRelatedCheckReportsNotMadeWhenItsContextIsDone: the write succeeds whatever its check does,
// and a check that could not search says it was not made and why. The check runs after the
// write already committed, so this calls it directly with an already-expired context rather than
// contriving a genuinely slow query. That context is the caller's, not the check's allowance, so
// the check says the request ended first rather than that the search ran out of time.
func TestRelatedCheckReportsNotMadeWhenItsContextIsDone(t *testing.T) {
	t.Parallel()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)

	expired, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	<-expired.Done()

	suggestions := api.ServerRelatedCheckForTest(srv, expired, *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
		Project: "ANY", Text: "a title that would otherwise search", Viewer: search.FixedRelatedViewerForTest(apitest.EveryProjectViewer),
		Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: "ANY-1"}),
	}))
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the request that ran it ended before the check finished" || suggestions.Search != "" {
		t.Fatalf("suggestions = %+v, want not_made with the request's end as missing and no search when the context is already done", suggestions)
	}
	if len(suggestions.Related) != 0 {
		t.Fatalf("suggestions = %+v, want nothing related when search could not run", suggestions)
	}
	encoded, err := json.Marshal(suggestions)
	if err != nil {
		t.Fatalf("marshal suggestions: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode suggestions JSON: %v", err)
	}
	if string(decoded["related"]) != "[]" {
		t.Fatalf(`suggestions JSON related = %s, want "[]" not "null"`, decoded["related"])
	}
	if string(decoded["outcome"]) != `"not_made"` {
		t.Fatalf(`suggestions JSON outcome = %s, want "not_made"`, decoded["outcome"])
	}
}

// TestSuggestionsOfferNoAnsweredAskBehindTheTopThree writes down what INFRA-2337 gave up on
// purpose, so a reader of this suite sees the loss rather than guesses at it: a filing is offered
// the three items most like it and nothing else. The corpus holds an ask with an answer on a done
// issue, which relatedItemRank puts behind the three open issues, so no related place is left for
// it. The no-write check below, with those three issues left out, shows the search does find that
// ask, so this case fails on the bound and not on an empty corpus. The filing's answer then names
// the ask nowhere. A change that offers it again fails here, and that is what this case is for.
func TestSuggestionsOfferNoAnsweredAskBehindTheTopThree(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateSuggestionProject(t, handler, "NOOFFER")
	const question = "Should the billing service public API use REST or GraphQL?"

	closed := apitest.CreateSearchIssue(t, handler, "NOOFFER", "Quarterly hangar roster", "")
	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+closed+"/asks", map[string]any{
		"question": question,
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	settled := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, opened).ID
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+settled+"/answer", map[string]any{
		"text": "REST.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed,
		map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close the issue holding the ask: status=%d body=%s", response.Code, response.Body.String())
	}

	var open []string
	for _, title := range []string{
		"Billing service public API over REST or GraphQL for invoices",
		"Billing service public API over REST or GraphQL for receipts",
		"Billing service public API over REST or GraphQL for statements",
	} {
		open = append(open, apitest.CreateSearchIssue(t, handler, "NOOFFER", title, ""))
	}

	withoutTheThree := apitest.GetRelated(t, handler, "NOOFFER", url.Values{
		"title": {question}, "exclude_issues": open,
	})
	if apitest.RelatedAsk(t, withoutTheThree, settled).ID != settled {
		t.Fatalf("related = %+v, want the ask %s, which the search does find", withoutTheThree.Related, settled)
	}

	target := apitest.CreateSearchIssue(t, handler, "NOOFFER", "Pick an API transport for the checkout service", "")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target+"/asks", map[string]any{
		"question": question,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open the new ask: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, response)
	if created.Advice == nil || created.Advice.Suggestions == nil {
		t.Fatalf("advice.suggestions missing: %s", response.Body.String())
	}
	if owners := apitest.RelatedOwners(*created.Advice.Suggestions); len(owners) != searchkit.SuggestionRelatedCountForTest {
		t.Fatalf("related owners = %v, want the %d open issues %v", owners, searchkit.SuggestionRelatedCountForTest, open)
	}
	for _, item := range created.Advice.Suggestions.Related {
		if !slices.Contains(open, item.Owner.Key) {
			t.Fatalf("related item = %+v, want one of the open issues %v", item, open)
		}
	}
	if strings.Contains(response.Body.String(), settled) {
		t.Fatalf("the ask %s reaches the filer: %s", settled, response.Body.String())
	}
}

var lockedCheckStart = time.Date(2026, time.November, 14, 12, 0, 0, 0, time.UTC)

func suggestionsBehindLock(
	t *testing.T, deps core.Deps, table, project, text string, source searchkit.SuggestionSourceForTest,
) *displaymodel.Suggestions {
	t.Helper()
	config := deps.Store.Pool.Config()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the call's one-connection pool: %v", err)
	}
	callStore := &store.Store{Pool: store.NewPool(opened)}
	testcleanup.Add(t, callStore.Pool.Close)
	callPID := apitest.SingleConnectionBackend(t, context.Background(), callStore)

	callDeps := deps
	callDeps.Store = callStore
	clock := clocktest.New(lockedCheckStart)
	callDeps.Clock = clock
	srv := testserver.DirectServer(callDeps)

	lockTx, err := deps.Store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table "+table+" in access exclusive mode"); err != nil {
		t.Fatalf("lock %s: %v", table, err)
	}

	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answered <- api.ServerRelatedCheckForTest(srv, core.WithHeldViewerForTest(context.Background(), apitest.EveryProjectViewer),
			*searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: project, Text: text, Source: source, Viewer: search.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	}()
	if s, early := storetest.WaitForQueuedBehind(t, lockTx, callPID, answered); early {
		t.Fatalf("the related-item check answered %+v before its query waited behind the lock on %s, want its allowance to end while it waits", s, table)
	}
	allowanceEnds := lockedCheckStart.Add(searchkit.RelatedCheckAllowanceForTest)
	apitest.AwaitArmedAt(t, clock, "the check's allowance", allowanceEnds)
	clock.Set(allowanceEnds)
	return testwait.Receive(t, "the related-item check's answer once its allowance ended", answered)
}

// TestRelatedCheckRespectsDeadlineUnderLock: a reviewer once measured the decision lookup alone
// blocking ~1.2s behind a table lock when it ran on the request's unbounded context, so the check
// derives one allowance covering every read it makes. Its term picker reads `asks` (the source's
// own items), so with `asks` locked the keyword stage waits behind the lock, and the allowance,
// not the lock's hold time, ends it and reports the check not made for time (sjawhar/legion#2158).
func TestRelatedCheckRespectsDeadlineUnderLock(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "DEADLINE")
	issue := apitest.CreateSuggestionIssue(t, handler, map[string]any{
		"project": "DEADLINE", "title": "Should the service use REST or GraphQL?",
	})

	source := *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "ask", IssueKey: issue, AskID: "locked-probe", Actor: model.Actor{Kind: "user", ID: "alice"}})
	suggestions := suggestionsBehindLock(t, deps, "asks", "DEADLINE", "Should the service use REST or GraphQL for its public API?", source)
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the search behind it did not answer within 5s" {
		t.Fatalf("suggestions = %+v, want not made for time: the allowance ended while the search waited behind the lock on asks", suggestions)
	}
}

// TestRelatedCheckRespectsDeadlineWhenProjectLookupIsLocked: round 3's fix bounded the search and
// the decision lookup, but asks.go's own project-key lookup still ran before the call, on the
// request's unbounded context — a reviewer measured it blocking ~2s behind an ACCESS EXCLUSIVE
// lock on `issues`. The check resolves the project itself when the caller names none, reading
// `issues` first under the allowance, so with `issues` locked the allowance ends the lookup while
// it waits and reports the check not made for time.
func TestRelatedCheckRespectsDeadlineWhenProjectLookupIsLocked(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "LOCKEDPROJ")
	issue := apitest.CreateSuggestionIssue(t, handler, map[string]any{
		"project": "LOCKEDPROJ", "title": "Should the service use REST or GraphQL?",
	})

	source := *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "ask", IssueKey: issue, AskID: "locked-project-probe", Actor: model.Actor{Kind: "user", ID: "alice"}})
	suggestions := suggestionsBehindLock(t, deps, "issues", "", "Should the service use REST or GraphQL for its public API?", source)
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the project lookup behind it did not answer within 5s" {
		t.Fatalf("suggestions = %+v, want not made for time: the allowance ended while the project lookup waited behind the lock on issues", suggestions)
	}
}

// TestCreateAskOnIssueKeepsSuggestionsWhenWriteAdviceFails: an issue-owned ask whose write-advice
// query itself fails must not drop the check's result that was separately computed and persisted
// — advice == nil means either "document owner" or "the advice query failed", and both carry the
// result. Both cases file the same ask over the same corpus with the same write-advice query
// failing and differ only in the allowance the check runs under (server.relatedAllowance), so
// each case's outcome is its own choice rather than its machine's speed.
// If this test fails because it is brittle, delete it.
func TestCreateAskOnIssueKeepsSuggestionsWhenWriteAdviceFails(t *testing.T) {
	t.Parallel()
	type filedAsk struct {
		advice       apitest.TestAdvisedSuggestions
		seededIssue  string
		createdAskID string
		database     *store.Store
	}
	askActor := apitest.AdviceSessionActor("session-advice-fails")
	fileAsk := func(t *testing.T, allowance time.Duration) filedAsk {
		t.Helper()
		handler, database := testserver.NewFailingAdviceHandler(t, "session_writes_since_human", allowance)
		apitest.CreateAdviceProject(t, handler, "ADVFAIL")
		seededSpec := ""
		seededIssue := testserver.CreateAdviceIssue(t, handler, "ADVFAIL", "Choose a transport for the billing service", &seededSpec)
		seededAsk := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+seededIssue.Key+"/asks", map[string]any{
			"question": "Should the billing service public API use REST or GraphQL?", "actor": askActor,
		})
		seededAskID := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, seededAsk).ID
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+seededAskID+"/answer", map[string]any{
			"text": "REST.", "expected_edited_at": nil,
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("answer the seeded ask: status=%d body=%s", response.Code, response.Body.String())
		}

		targetSpec := ""
		target := testserver.CreateAdviceIssue(t, handler, "ADVFAIL", "Pick a transport for the notifications service", &targetSpec)
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/asks", map[string]any{
			"question": "Should the billing service public API use REST or GraphQL?", "actor": askActor,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("open ask with failed write-advice: status=%d body=%s", response.Code, response.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		adviceRaw, ok := body["advice"]
		if !ok {
			t.Fatalf("response has no advice at all, want suggestions-only advice despite the failed write-advice query: %s", response.Body.String())
		}
		var advice apitest.TestAdvisedSuggestions
		if err := json.Unmarshal(adviceRaw, &advice); err != nil {
			t.Fatalf("decode advice: %v", err)
		}
		createdAskID := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, response).ID
		return filedAsk{
			advice:       advice,
			seededIssue:  seededIssue.Key,
			createdAskID: createdAskID,
			database:     database,
		}
	}

	t.Run("an allowance no database can meet still answers with an envelope", func(t *testing.T) {
		filed := fileAsk(t, apitest.SpentRelatedAllowance)
		if filed.advice.Suggestions == nil {
			t.Fatalf("advice.suggestions = null, want an envelope reporting what is missing: advice = %+v", filed.advice)
		}
		if filed.advice.Suggestions.Outcome != "not_made" || filed.advice.Suggestions.Missing == "" {
			t.Fatalf("advice.suggestions = %+v, want not_made with a reason the check was not made", filed.advice.Suggestions)
		}
		if len(filed.advice.Suggestions.Related) != 0 {
			t.Fatalf("advice.suggestions.related = %+v, want none under an allowance no database can meet", filed.advice.Suggestions.Related)
		}
	})

	t.Run("a generous allowance finds the related items and records them", func(t *testing.T) {
		filed := fileAsk(t, 24*time.Hour)
		if filed.advice.Suggestions == nil {
			t.Fatalf("advice.suggestions = null, want the seeded issue %s despite the failed write-advice query: advice = %+v", filed.seededIssue, filed.advice)
		}
		if filed.advice.Suggestions.Outcome != "found" {
			t.Fatalf("advice.suggestions = %+v, want found with the seeded issue %s among its related items", filed.advice.Suggestions, filed.seededIssue)
		}
		if apitest.RelatedIndex(filed.advice.Suggestions.Related, filed.seededIssue) < 0 {
			t.Fatalf("advice.suggestions.related = %+v, want the seeded issue %s among them", filed.advice.Suggestions.Related, filed.seededIssue)
		}
		var persisted int
		if err := filed.database.Pool.QueryRow(context.Background(), `
			select count(*) from write_suggestions where source_ask_id = $1 and role = 'related'
		`, filed.createdAskID).Scan(&persisted); err != nil {
			t.Fatalf("count persisted suggestions: %v", err)
		}
		if persisted == 0 {
			t.Fatalf("write_suggestions has no related row for ask %s though the response carries %d related items", filed.createdAskID, len(filed.advice.Suggestions.Related))
		}
	})
}

// TestCreateIssueSuggestsTheOpenSurvivorAboveAClosedDuplicate is the live run's case: an issue
// already closed as a duplicate shares the new issue's exact title, so keyword search ranks it
// above the open issue it was closed into. The open issue is the one to act on, so it comes first.
func TestCreateIssueSuggestsTheOpenSurvivorAboveAClosedDuplicate(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateSuggestionProject(t, handler, "SURV")
	survivor := apitest.CreateSuggestionIssue(t, handler, map[string]any{
		"project": "SURV", "title": "CSV export hangs for billing accounts with many invoices",
	})
	const restated = "Billing account page export to CSV never completes above fifty thousand invoices"
	closed := apitest.CreateSuggestionIssue(t, handler, map[string]any{"project": "SURV", "title": restated, "force": true})
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SURV", "title": restated, "force": true,
	}, "alice")
	created := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, response)
	if created.Advice == nil || created.Advice.Suggestions == nil {
		t.Fatalf("advice.suggestions missing: %s", response.Body.String())
	}
	related := created.Advice.Suggestions.Related
	open, done := apitest.RelatedIndex(related, survivor), apitest.RelatedIndex(related, closed)
	if open < 0 || (done >= 0 && done < open) {
		t.Fatalf("related = %+v, want the open %s ahead of the closed %s", related, survivor, closed)
	}
}

// TestCreateAskExcludesItsOwnIssue: an ask's own issue, and everything it owns, is never among the
// ask's suggestions, so a reply on that issue can never be counted as acting on one. Another
// issue shares one of the question's words with the own issue, so the search runs and matches
// the own issue and its spec too; only the other may be listed.
func TestCreateAskExcludesItsOwnIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateSuggestionProject(t, handler, "OWN")
	own := apitest.CreateSuggestionIssue(t, handler, map[string]any{
		"project": "OWN", "title": "Choose a transport for the billing service public API",
		"spec": "The billing service public API needs a transport: REST or GraphQL.",
	})
	other := apitest.CreateSuggestionIssue(t, handler, map[string]any{
		"project": "OWN", "title": "Billing invoices render slowly", "force": true,
	})
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+own+"/asks", map[string]any{
		"question": "Should the billing service public API use REST or GraphQL?",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open ask: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, response)
	if created.Advice == nil || created.Advice.Suggestions == nil {
		t.Fatalf("advice.suggestions missing: %s", response.Body.String())
	}
	for _, item := range created.Advice.Suggestions.Related {
		if item.ID == own || item.Owner.Key == own {
			t.Fatalf("related = %+v, want nothing owned by the ask's own issue %s", created.Advice.Suggestions.Related, own)
		}
	}
	if apitest.RelatedIndex(created.Advice.Suggestions.Related, other) < 0 {
		t.Fatalf("related = %+v, want %s, which shares a word with the question", created.Advice.Suggestions.Related, other)
	}
}

// TestCreateAskOnProjectDocumentSuggests: an ask on an unlinked project document gets suggestions
// too, searched within that document's project.
func TestCreateAskOnProjectDocumentSuggests(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateSuggestionProject(t, handler, "PDOC")
	match := apitest.CreateSuggestionIssue(t, handler, map[string]any{
		"project": "PDOC", "title": "Pick a transport for the billing service public API",
	})
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/PDOC/artifacts", map[string]any{
		"name": "roadmap.md", "content": "# Roadmap\n\nPlanning notes.\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
		t.Fatalf("upload project document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.Artifact.ID+"/asks", map[string]any{
		"question": "Should the billing service public API use REST or GraphQL?",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open document ask: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, response)
	if created.Advice == nil || created.Advice.Suggestions == nil {
		t.Fatalf("advice.suggestions missing on a project-document ask: %s", response.Body.String())
	}
	if apitest.RelatedIndex(created.Advice.Suggestions.Related, match) < 0 {
		t.Fatalf("related = %+v, want %s from the document's project", created.Advice.Suggestions.Related, match)
	}
}

func seedWriteSuggestion(
	t *testing.T, srv *api.ServerForTest, sourceKind, sourceIssueKey, sourceAskID, actorID, suggestedKind, suggestedID, suggestedIssueKey string,
) {
	t.Helper()
	var askID, issueKey any
	if sourceAskID != "" {
		askID = sourceAskID
	}
	if suggestedIssueKey != "" {
		issueKey = suggestedIssueKey
	}
	if _, err := api.ServerDepsForTest(srv).Store.Pool.Exec(context.Background(), `
		insert into write_suggestions
			(source_kind, source_issue_key, source_ask_id, actor_kind, actor_id, role, rank,
			 suggested_kind, suggested_id, suggested_issue_key)
		values ($1, $2, $3, 'user', $4, 'related', 0, $5, $6, $7)
	`, sourceKind, sourceIssueKey, askID, actorID, suggestedKind, suggestedID, issueKey); err != nil {
		t.Fatalf("seed write_suggestions: %v", err)
	}
	apitest.WaitUntil(t, "the database's clock to read past the seeded suggestion's created_at", func() bool {
		var past bool
		if err := api.ServerDepsForTest(srv).Store.Pool.QueryRow(context.Background(),
			`select clock_timestamp() > (select max(created_at) from write_suggestions)`).Scan(&past); err != nil {
			t.Fatalf("read the database's clock against the seeded suggestion: %v", err)
		}
		return past
	})
}

type suggestionOutcomeRow struct {
	Outcome string
	Detail  string
}

func readSuggestionOutcome(t *testing.T, srv *api.ServerForTest, sourceIssueKey, suggestedID string) suggestionOutcomeRow {
	t.Helper()
	var row suggestionOutcomeRow
	if err := api.ServerDepsForTest(srv).Store.Pool.QueryRow(context.Background(), `
		select outcome, coalesce(outcome_detail, '') from write_suggestions
		 where source_issue_key = $1 and suggested_id = $2
	`, sourceIssueKey, suggestedID).Scan(&row.Outcome, &row.Detail); err != nil {
		t.Fatalf("read write_suggestions outcome: %v", err)
	}
	return row
}

// TestSuggestionOutcomeSweepMarksActedOnWhenSourceCitesTarget covers "closed its own as
// duplicate of it": a comment on the source issue citing the suggested issue creates a
// reference-graph edge, which the sweep reads as acted_on.
func TestSuggestionOutcomeSweepMarksActedOnWhenSourceCitesTarget(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "OUT1")

	target := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OUT1", "title": "Target issue",
	}, "alice"))
	source := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OUT1", "title": "Source issue", "force": true,
	}, "alice"))

	seedWriteSuggestion(t, srv, "issue", source.Key, "", "alice", "issue", target.Key, target.Key)

	closing := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"body": "Duplicate of dispatch://" + target.Key,
	}, "alice")
	if closing.Code != http.StatusCreated {
		t.Fatalf("post closing note: status=%d body=%s", closing.Code, closing.Body.String())
	}

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source.Key, target.Key); row.Outcome != "acted_on" {
		t.Fatalf("outcome = %+v, want acted_on", row)
	}
}

// TestSuggestionOutcomeSweepMarksOverriddenWhenSourceContinuesWithoutCitingTarget covers an
// agent that saw the suggestion and kept working on what it filed instead.
func TestSuggestionOutcomeSweepMarksOverriddenWhenSourceContinuesWithoutCitingTarget(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "OUT3")

	target := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OUT3", "title": "Target issue",
	}, "alice"))
	source := apitest.DecodeBody[apitest.TestIssueWithSuggestions](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OUT3", "title": "Source issue", "force": true,
	}, "alice"))

	seedWriteSuggestion(t, srv, "issue", source.Key, "", "alice", "issue", target.Key, target.Key)

	continued := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"body": "This is in fact a separate problem; continuing here.",
	}, "alice")
	if continued.Code != http.StatusCreated {
		t.Fatalf("continue source issue: status=%d body=%s", continued.Code, continued.Body.String())
	}

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if row := readSuggestionOutcome(t, srv, source.Key, target.Key); row.Outcome != "overridden" {
		t.Fatalf("outcome = %+v, want overridden", row)
	}
}
