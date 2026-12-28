package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

// RE9 (dispatch://INFRA-5540/spec#b-re9-placement): a search ranks each issue directly above the
// highest-ranked of its own matching documents, unless it already ranks higher. With
// DISPATCH_SEARCH_ADDED_ISSUES on, an issue that is not itself a hit is added there, as a row of
// kind issue; with it off no such row is added. An issue that is itself a hit moves up
// to that place; an issue that already ranks above its document is not moved down. When one or
// more of those documents are on the page, the issue shows the matched passage of the
// highest-ranked of them on the page as its snippet, not the issue's title.
//
// The fixture seeds, in one project and one query word (a rare lexeme no other item holds):
//
//   - issueAdded: title and spec hold no query word, so the issue is not itself a hit; its own
//     plan - a document other than its primary spec - holds the word, so the plan is a document
//     hit. Main lifts an issue above its own document only when the issue is itself a hit, so on
//     main this issue is off the page and the test fails. RE9 adds it directly above its plan and
//     shows the plan's passage.
//   - issueMoved: its title holds no query word but its spec does, so the issue is a hit through
//     its spec's words (an issue's keyword vector carries its primary document's text,
//     store/migrations/20261105145242) and its primary-spec document is a hit the shorter spec
//     document outranks it on. RE9 moves the issue directly above that document and shows the
//     document's passage, where main leaves it below and shows the issue's title.
//   - issueAbove: its title holds the word, so it is a strong title-list hit that already ranks
//     above its own matching plan document. RE9 leaves it above, never pulled down to just above
//     its document, and still shows that document's passage as the snippet.
//
// A buggy build that forces every owning issue to its document's score plus the lift, rather than
// taking the greater of that and the issue's own score, would pull issueAbove down below the
// moved and added issues; this test's requirement that issueAbove lead the page catches that.
//
// The handler runs with a fake embedder, so keywords_only=false runs the fused meaning statement
// (searchBM25MeaningPage), not the keyword-degraded fallback newTestHandler would give, and the
// run asserts the answer is not degraded in that mode: both present statements get RE9 by the CTEs
// they share. An issue hit carries no block_id, since it lands on its own page and names no block
// (RE9 borrows the passage text alone). The added issue's plan has a window that means the query,
// so in that mode the plan's own-window leg gives the plan a matched block: the plan's hit names it
// and the issue above it, which shows the plan's passage, still names none.
//
// A second word ties two issues' documents exactly: one plan's short name holds the word and its
// long text holds it once, the other's long name holds it and its short text holds it three
// times, so the title list and the body list give them places 1 and 2 crossed, and reciprocal rank
// fusion the same score. Each issue is added a hair above its own plan, the two issues at one score,
// and each must still stand directly above its own plan rather than both issues above both plans.
func TestSearchAddsAnIssueAboveItsOwnDocument(t *testing.T) {
	t.Parallel()
	const word, tieWord = "zygquxflux", "qorvantyx"
	const broadenedPhrase = `"` + tieWord + ` nonexistentphraseword"`
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		word: queryVector(), tieWord: queryVector(), broadenedPhrase: queryVector(),
	}}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, searchAddedIssues: true})

	issueAdded := createInteractionIssue(t, handler, "PLACE", "Pelican roster duties", "Weekly crew notes.")
	planAdded := uploadSearchDocument(t, handler, issueAdded.Key, "rollout-plan.md",
		"# Rollout\n\nThe "+word+" rollout schedule for next quarter.\n")

	issueMoved := createSearchIssue(t, handler, "PLACE", "Kestrel mapping effort",
		"The "+word+" calibration runs for each cycle.")

	issueAbove := createSearchIssue(t, handler, "PLACE", word+" dashboard", "Status overview.")
	uploadSearchDocument(t, handler, issueAbove, "above-notes.md",
		"# Notes\n\nThe "+word+" rollout checklist for crews.\n")

	issueAuthor := createSearchIssue(t, handler, "PLACE", "Falcon ledger upkeep", "Routine notes.")
	uploadAs(t, handler, issueAuthor, "bob-plan.md", "# Ledger\n\nThe "+word+" ledger rollout for the north.\n", "bob")

	tieFirst := createSearchIssue(t, handler, "PLACE", "Heron duty roster", "Harbour crew notes.")
	tieFirstPlan := uploadSearchDocument(t, handler, tieFirst, tieWord+".md",
		"# Heron\n\nA long note on the harbour crews and their many duties, which names "+tieWord+
			" once among a great deal of other words on tides, ropes, lanterns, ledgers, rosters, gulls and the weather.\n")
	tieSecond := createSearchIssue(t, handler, "PLACE", "Osprey duty roster", "Dock crew notes.")
	tieSecondPlan := uploadSearchDocument(t, handler, tieSecond, tieWord+"-rollout-notes.md",
		"# Osprey\n\n"+tieWord+" "+tieWord+" "+tieWord+".\n")

	windowOwedOwners(t, deps)
	embedWindowsAs(t, database, embedder, "document_block", planAdded.ID, angledVector(0.9, 2))
	processAllPending(t, database, embedder)

	for _, mode := range []string{"true", "false"} {
		t.Run("keywords_only="+mode, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			results := body.Results

			if mode == "false" && body.Degraded != "" {
				t.Fatalf("keywords_only=false answered degraded=%q; want the full fused statement, not a keyword fallback", body.Degraded)
			}
			for _, r := range results {
				if r.Kind == "issue" && r.BlockID != nil {
					t.Errorf("issue %s carries block_id %q; want none on an issue hit", r.ID, *r.BlockID)
				}
			}

			issuePlace := func(key string) int {
				return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == "issue" && r.ID == key })
			}
			docPlace := func(ownerKey string) int {
				return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == "document" && r.Owner.Key == ownerKey })
			}

			addedAt, planAddedAt := issuePlace(issueAdded.Key), docPlace(issueAdded.Key)
			movedAt, specMovedAt := issuePlace(issueMoved), docPlace(issueMoved)
			aboveAt, planAboveAt := issuePlace(issueAbove), docPlace(issueAbove)

			if addedAt < 0 || planAddedAt < 0 {
				t.Fatalf("keywords_only=%s: issue %s at %d and its plan at %d; want both on the page, the issue added above its plan\n%s",
					mode, issueAdded.Key, addedAt, planAddedAt, dumpPlacement(results))
			}
			if addedAt != planAddedAt-1 {
				t.Errorf("keywords_only=%s: issue %s stands at %d and its plan at %d; want the issue directly above its plan\n%s",
					mode, issueAdded.Key, addedAt, planAddedAt, dumpPlacement(results))
			}
			if hit := &results[addedAt]; !strings.Contains(hit.Snippet, word) || strings.Contains(strings.ToLower(hit.Snippet), "pelican") {
				t.Errorf("keywords_only=%s: added issue snippet %q; want the plan's %q passage, not the issue title", mode, hit.Snippet, word)
			}
			if mode == "false" {
				if results[planAddedAt].BlockID == nil {
					t.Errorf("the plan %s names no block, so the issue above it decides nothing about borrowing one\n%s", planAdded.ID, dumpPlacement(results))
				}
				if results[addedAt].BlockID != nil {
					t.Errorf("issue %s carries its plan's block_id %q; want none on an issue hit", issueAdded.Key, *results[addedAt].BlockID)
				}
			}

			if movedAt < 0 || specMovedAt < 0 {
				t.Fatalf("keywords_only=%s: issue %s at %d and its spec document at %d; want the issue moved directly above it\n%s",
					mode, issueMoved, movedAt, specMovedAt, dumpPlacement(results))
			}
			if movedAt != specMovedAt-1 {
				t.Errorf("keywords_only=%s: issue %s stands at %d and its spec document at %d; want the issue directly above it\n%s",
					mode, issueMoved, movedAt, specMovedAt, dumpPlacement(results))
			}
			if hit := &results[movedAt]; !strings.Contains(hit.Snippet, word) || strings.Contains(strings.ToLower(hit.Snippet), "kestrel") {
				t.Errorf("keywords_only=%s: moved issue snippet %q; want its document's %q passage, not the issue title", mode, hit.Snippet, word)
			}

			if aboveAt < 0 || planAboveAt < 0 {
				t.Fatalf("keywords_only=%s: issue %s at %d and its plan at %d; want both on the page\n%s",
					mode, issueAbove, aboveAt, planAboveAt, dumpPlacement(results))
			}
			if aboveAt != 0 {
				t.Errorf("keywords_only=%s: issue %s stands at %d; want it first, never pulled down to just above its document\n%s",
					mode, issueAbove, aboveAt, dumpPlacement(results))
			}
			if aboveAt >= planAboveAt {
				t.Errorf("keywords_only=%s: issue %s stands at %d, not above its own plan document at %d", mode, issueAbove, aboveAt, planAboveAt)
			}
			if hit := &results[aboveAt]; !strings.Contains(strings.ToLower(hit.Snippet), "checklist") {
				t.Errorf("keywords_only=%s: issue %s snippet %q; want its plan document's passage (holding \"checklist\")", mode, issueAbove, hit.Snippet)
			}

			if issuePlace(issueAuthor) < 0 || docPlace(issueAuthor) < 0 {
				t.Errorf("keywords_only=%s: issue %s at %d and its plan at %d; want the unfiltered search to add it above its plan\n%s",
					mode, issueAuthor, issuePlace(issueAuthor), docPlace(issueAuthor), dumpPlacement(results))
			}
		})
	}

	t.Run("author filter excludes an added issue", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{"q": {word}, "author": {"bob"}}.Encode())
		if slices.IndexFunc(body.Results, func(r displaymodel.SearchResult) bool { return r.Kind == "document" && r.Owner.Key == issueAuthor }) < 0 {
			t.Fatalf("author=bob did not answer bob's plan on issue %s, so the case decides nothing:\n%s", issueAuthor, dumpPlacement(body.Results))
		}
		if at := slices.IndexFunc(body.Results, func(r displaymodel.SearchResult) bool { return r.Kind == "issue" && r.ID == issueAuthor }); at >= 0 {
			t.Errorf("author=bob added issue %s (owned by alice) at %d; want it left out, the added issue failing the author filter\n%s",
				issueAuthor, at, dumpPlacement(body.Results))
		}
	})

	t.Run("a condition query adds no issue", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{"q": {`"` + word + ` rollout"`}}.Encode())
		docs := 0
		for _, r := range body.Results {
			if r.Kind == "document" {
				docs++
			}
			if r.Kind == "issue" {
				t.Errorf("the phrase query answered issue %s; a query that writes conditions adds no issue\n%s", r.ID, dumpPlacement(body.Results))
			}
		}
		if docs == 0 {
			t.Fatalf("the phrase %q answered no document, so the case decides nothing:\n%s", word+" rollout", dumpPlacement(body.Results))
		}
	})

	for _, mode := range []string{"true", "false"} {
		t.Run("a broadened phrase adds no issue, keywords_only="+mode, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{
				"q": {broadenedPhrase}, "keywords_only": {mode},
			}.Encode())
			if body.Degraded != "" {
				t.Fatalf("placement fixture degraded in keywords_only=%s: %s", mode, body.Degraded)
			}
			if !body.Query.Broadened || searchResultOf(body, "document", tieFirstPlan.ID) == nil {
				t.Fatalf("the phrase must broaden and find the plan before the placement assertion: %+v\n%s",
					body.Query, dumpPlacement(body.Results))
			}
			if searchResultOf(body, "issue", tieFirst) != nil || searchResultOf(body, "issue", tieSecond) != nil {
				t.Fatalf("the broadened phrase added an issue that did not itself match:\n%s", dumpPlacement(body.Results))
			}
		})
	}

	for _, mode := range []string{"true", "false"} {
		t.Run("tied documents, keywords_only="+mode, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{"q": {tieWord}, "keywords_only": {mode}}.Encode())
			results := body.Results
			place := func(kind, id string) int {
				return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == kind && r.ID == id })
			}
			firstAt, firstPlanAt := place("issue", tieFirst), place("document", tieFirstPlan.ID)
			secondAt, secondPlanAt := place("issue", tieSecond), place("document", tieSecondPlan.ID)
			if firstAt < 0 || firstPlanAt < 0 || secondAt < 0 || secondPlanAt < 0 {
				t.Fatalf("keywords_only=%s: issues at %d and %d, plans at %d and %d; want all four on the page\n%s",
					mode, firstAt, secondAt, firstPlanAt, secondPlanAt, dumpPlacement(results))
			}
			if mode == "true" && results[firstPlanAt].Rank != results[secondPlanAt].Rank {
				t.Fatalf("the plans rank %v and %v, not alike, so the case decides no tie\n%s",
					results[firstPlanAt].Rank, results[secondPlanAt].Rank, dumpPlacement(results))
			}
			if firstAt != firstPlanAt-1 || secondAt != secondPlanAt-1 {
				t.Errorf("keywords_only=%s: issue %s at %d over its plan at %d, issue %s at %d over its plan at %d; want each issue directly above its own plan\n%s",
					mode, tieFirst, firstAt, firstPlanAt, tieSecond, secondAt, secondPlanAt, dumpPlacement(results))
			}
		})
	}

	served.deps.SearchAddedIssues = false
	addedStatus := readTestIssue(t, handler, issueAdded.Key).Status
	if addedStatus == "" {
		t.Fatalf("issue %s reads no status, so the owner check decides nothing", issueAdded.Key)
	}
	for _, mode := range []string{"true", "false"} {
		t.Run("setting off adds no issue and keeps the lift, keywords_only="+mode, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			results := body.Results
			issuePlace := func(key string) int {
				return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == "issue" && r.ID == key })
			}
			docPlace := func(ownerKey string) int {
				return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == "document" && r.Owner.Key == ownerKey })
			}
			if docPlace(issueAdded.Key) < 0 || docPlace(issueAuthor) < 0 {
				t.Fatalf("keywords_only=%s: plans of %s and %s at %d and %d; want both on the page, so the case decides something\n%s",
					mode, issueAdded.Key, issueAuthor, docPlace(issueAdded.Key), docPlace(issueAuthor), dumpPlacement(results))
			}
			for _, key := range []string{issueAdded.Key, issueAuthor} {
				if at := issuePlace(key); at >= 0 {
					t.Errorf("keywords_only=%s: issue %s, not itself a hit, stands at %d; want no row added for it with the setting off\n%s",
						mode, key, at, dumpPlacement(results))
				}
			}
			if owner := results[docPlace(issueAdded.Key)].Owner; owner.Kind != "issue" || owner.Title != "Pelican roster duties" || owner.Status != addedStatus {
				t.Errorf("keywords_only=%s: the plan of %s names its owner as %+v; want the issue's key, title and status",
					mode, issueAdded.Key, owner)
			}
			movedAt, specMovedAt := issuePlace(issueMoved), docPlace(issueMoved)
			if movedAt < 0 || movedAt != specMovedAt-1 {
				t.Errorf("keywords_only=%s: issue %s at %d and its spec document at %d; want the issue, itself a hit, directly above it\n%s",
					mode, issueMoved, movedAt, specMovedAt, dumpPlacement(results))
			}
			if issuePlace(issueAbove) != 0 {
				t.Errorf("keywords_only=%s: issue %s stands at %d; want it first\n%s", mode, issueAbove, issuePlace(issueAbove), dumpPlacement(results))
			}

			tied := searchResponse(t, handler, url.Values{"q": {tieWord}, "keywords_only": {mode}}.Encode())
			if searchResultOf(tied, "document", tieFirstPlan.ID) == nil || searchResultOf(tied, "document", tieSecondPlan.ID) == nil {
				t.Fatalf("keywords_only=%s: the tie word did not answer both plans, so the case decides nothing\n%s", mode, dumpPlacement(tied.Results))
			}
			if searchResultOf(tied, "issue", tieFirst) != nil || searchResultOf(tied, "issue", tieSecond) != nil {
				t.Errorf("keywords_only=%s: the tie word added an issue with the setting off\n%s", mode, dumpPlacement(tied.Results))
			}
		})
	}

	t.Run("borrowed_passage_keeps_document_protection", func(t *testing.T) {
		served.deps.SearchAddedIssues = true
		defer func() { served.deps.SearchAddedIssues = false }()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": "PASSAGE", "name": "Passage source",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the passage's project: status=%d body=%s", created.Code, created.Body.String())
		}
		keylesstest.DropConstraints(t, database.Pool)
		seedExec(t, database, "give the plan a different canonical project from its issue",
			`update artifacts set project_key = 'PASSAGE' where id = $1::uuid`, planAdded.ID)
		var documentProject, issueProject string
		if err := database.Pool.QueryRow(t.Context(), `
			select a.subject_project, i.project_key
			  from artifacts a join issues i on i.key = a.issue_key
			 where a.id = $1::uuid
		`, planAdded.ID).Scan(&documentProject, &issueProject); err != nil {
			t.Fatalf("read the plan's and issue's canonical protection: %v", err)
		}
		if documentProject != "PASSAGE" || issueProject != "PLACE" {
			t.Fatalf("document project=%q issue project=%q, want PASSAGE and PLACE", documentProject, issueProject)
		}

		caller := model.BrowserActor("alice")
		ctx := served.requestContext(withRequestViewer(t.Context(), caller))
		viewer, err := served.requestViewer(ctx)
		if err != nil {
			t.Fatalf("resolve the passage's reader: %v", err)
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v2/going-requests", nil)
		origin := searchorigin.ForAnswerRun(request)
		for _, keywordsOnly := range []bool{true, false} {
			parameters := searchParameters{
				text: word, limit: searchMaxLimit, keywordsOnly: keywordsOnly, waitForMeaning: true,
				who: caller.Recorded(), viewer: viewer,
			}
			whole, err := served.runSearch(ctx, origin, parameters)
			if err != nil {
				t.Fatalf("keywords_only=%t: search the protected passage: %v", keywordsOnly, err)
			}
			if !keywordsOnly && whole.Degraded != "" {
				t.Fatalf("the meaning statement answered degraded=%q, want the full fused search", whole.Degraded)
			}
			issueAt := slices.IndexFunc(whole.Results, func(hit displaymodel.SearchResult) bool {
				return hit.Kind == "issue" && hit.ID == issueAdded.Key
			})
			document := searchResultOf(whole, "document", planAdded.ID)
			if issueAt < 0 || document == nil || !strings.Contains(whole.Results[issueAt].Snippet, word) {
				t.Fatalf("keywords_only=%t: want the promoted issue borrowing its plan's passage:\n%s", keywordsOnly, dumpPlacement(whole.Results))
			}
			for _, hit := range []*displaymodel.SearchResult{&whole.Results[issueAt], document} {
				if hit.Protection.Project == nil || *hit.Protection.Project != "PASSAGE" {
					t.Fatalf("keywords_only=%t: %s %s carries protection %+v, want its passage's PASSAGE project",
						keywordsOnly, hit.Kind, hit.ID, hit.Protection)
				}
			}

			parameters.limit, parameters.offset = 1, issueAt
			boundary, err := served.runSearch(ctx, origin, parameters)
			if err != nil {
				t.Fatalf("keywords_only=%t: read the page ending above the plan: %v", keywordsOnly, err)
			}
			if len(boundary.Results) != 1 || boundary.Results[0].Kind != "issue" || boundary.Results[0].ID != issueAdded.Key {
				t.Fatalf("keywords_only=%t: page ending above the plan holds %+v, want only the promoted issue", keywordsOnly, boundary.Results)
			}
			hit := boundary.Results[0]
			if strings.Contains(hit.Snippet, word) || !strings.Contains(hit.Snippet, "Pelican") ||
				hit.Protection.Project == nil || *hit.Protection.Project != "PLACE" {
				t.Fatalf("keywords_only=%t: the plan is off the page, so want the issue's title and PLACE protection, got snippet=%q protection=%+v",
					keywordsOnly, hit.Snippet, hit.Protection)
			}

			parameters.offset = whole.Reachable
			empty, err := served.runSearch(ctx, origin, parameters)
			if err != nil {
				t.Fatalf("keywords_only=%t: read the totals-only page: %v", keywordsOnly, err)
			}
			if len(empty.Results) != 0 || empty.Total != whole.Total || empty.Reachable != whole.Reachable {
				t.Fatalf("keywords_only=%t: past the last hit got %+v, want no borrowed snippet and totals %d/%d",
					keywordsOnly, empty, whole.Total, whole.Reachable)
			}
		}

		run, err := directServer(deps).recordGoingRequest(t.Context(), caller.Recorded(), "", "What does the rollout plan say?")
		if err != nil {
			t.Fatalf("record the Going request: %v", err)
		}
		hits, err := served.goingSearchForRequest(origin, "", caller.Recorded(), caller, run.ID)(ctx, word)
		if err != nil {
			t.Fatalf("give the protected passage to Going: %v", err)
		}
		borrowed := false
		for _, hit := range hits {
			if hit.Kind == "issue" && hit.ID == issueAdded.Key && strings.Contains(hit.Snippet, word) {
				borrowed = true
			}
		}
		if !borrowed {
			t.Fatalf("Going received %+v, want the promoted issue's borrowed plan passage", hits)
		}
		var project string
		var copied, targets []string
		if err := database.Pool.QueryRow(t.Context(), `
			select project, copied_project_keys, target_project_keys from going_requests where id = $1::uuid
		`, run.ID).Scan(&project, &copied, &targets); err != nil {
			t.Fatalf("read Going's copied source protection: %v", err)
		}
		if project != "" || !slices.Contains(copied, "PASSAGE") || !slices.Contains(targets, "PASSAGE") {
			t.Fatalf("Going project=%q copied=%v targets=%v, want the passage's PASSAGE protection retained on the unscoped request",
				project, copied, targets)
		}
	})
}

func dumpPlacement(results []displaymodel.SearchResult) string {
	var b strings.Builder
	for i, r := range results {
		snippet := r.Snippet
		if len(snippet) > 60 {
			snippet = snippet[:60]
		}
		b.WriteString("  ")
		b.WriteString(strings.Join([]string{strconv.Itoa(i), r.Kind, r.ID, "owner=" + r.Owner.Key,
			"rank=" + strconv.FormatFloat(r.Rank, 'g', -1, 64), snippet}, " "))
		b.WriteByte('\n')
	}
	return b.String()
}
