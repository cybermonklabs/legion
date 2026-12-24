package api

import (
	"context"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

// RE9 (dispatch://INFRA-5540/spec#b-re9-placement): a search ranks each issue directly above the
// highest-ranked of its own matching documents, unless it already ranks higher. An issue that is
// not itself a hit is added there, as a row of kind issue; an issue that is itself a hit moves up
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
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})

	// issueAdded is not itself a hit; only its plan holds the word.
	issueAdded := createInteractionIssue(t, handler, "PLACE", "Pelican roster duties", "Weekly crew notes.")
	planAdded := uploadSearchDocument(t, handler, issueAdded.Key, "rollout-plan.md",
		"# Rollout\n\nThe "+word+" rollout schedule for next quarter.\n")

	// issueMoved is a hit through its spec, and its primary-spec document is a hit it ranks below.
	issueMoved := createSearchIssue(t, handler, "PLACE", "Kestrel mapping effort",
		"The "+word+" calibration runs for each cycle.")

	// issueAbove is a title hit that already ranks above its own matching plan document.
	issueAbove := createSearchIssue(t, handler, "PLACE", word+" dashboard", "Status overview.")
	uploadSearchDocument(t, handler, issueAbove, "above-notes.md",
		"# Notes\n\nThe "+word+" rollout checklist for crews.\n")

	// issueAuthor is a hit's owner by alice, whose own plan is written by bob: an author= filter the
	// plan passes but the issue does not must still leave the issue out, since an added issue meets
	// the search's own narrowing. uploadSearchDocument uploads as alice; this one is bob's.
	issueAuthor := createSearchIssue(t, handler, "PLACE", "Falcon ledger upkeep", "Routine notes.")
	uploadAs(t, handler, issueAuthor, "bob-plan.md", "# Ledger\n\nThe "+word+" ledger rollout for the north.\n", "bob")

	// The tie: tieFirst's plan leads the title list (its name is the word alone) and stands second
	// in the body list; tieSecond's leads the body list (its short text holds the word three times)
	// and stands second in the title list.
	tieFirst := createSearchIssue(t, handler, "PLACE", "Heron duty roster", "Harbour crew notes.")
	tieFirstPlan := uploadSearchDocument(t, handler, tieFirst, tieWord+".md",
		"# Heron\n\nA long note on the harbour crews and their many duties, which names "+tieWord+
			" once among a great deal of other words on tides, ropes, lanterns, ledgers, rosters, gulls and the weather.\n")
	tieSecond := createSearchIssue(t, handler, "PLACE", "Osprey duty roster", "Dock crew notes.")
	tieSecondPlan := uploadSearchDocument(t, handler, tieSecond, tieWord+"-rollout-notes.md",
		"# Osprey\n\n"+tieWord+" "+tieWord+" "+tieWord+".\n")

	// Every owner gets its windows, and the added issue's plan gets one that means the query.
	windowOwedOwners(t, deps)
	embedWindowsAs(t, database, embedder, "document_block", planAdded.ID, angledVector(0.9, 2))
	processAllPending(t, database, embedder)

	for _, mode := range []string{"true", "false"} {
		t.Run("keywords_only="+mode, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			results := body.Results

			// The full statement must not degrade to the keyword path: the fused meaning statement
			// (searchBM25MeaningPage) is the one RE9 must also hold.
			if mode == "false" && body.Degraded != "" {
				t.Fatalf("keywords_only=false answered degraded=%q; want the full fused statement, not a keyword fallback", body.Degraded)
			}
			// An issue hit names no block of its own, even when it shows a document's passage.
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

			// (a) The added issue is on the page, directly above its plan document.
			if addedAt < 0 || planAddedAt < 0 {
				t.Fatalf("keywords_only=%s: issue %s at %d and its plan at %d; want both on the page, the issue added above its plan\n%s",
					mode, issueAdded.Key, addedAt, planAddedAt, dumpPlacement(results))
			}
			if addedAt != planAddedAt-1 {
				t.Errorf("keywords_only=%s: issue %s stands at %d and its plan at %d; want the issue directly above its plan\n%s",
					mode, issueAdded.Key, addedAt, planAddedAt, dumpPlacement(results))
			}
			// Its snippet is the plan's matched passage, not the issue's title.
			if hit := &results[addedAt]; !strings.Contains(hit.Snippet, word) || strings.Contains(strings.ToLower(hit.Snippet), "pelican") {
				t.Errorf("keywords_only=%s: added issue snippet %q; want the plan's %q passage, not the issue title", mode, hit.Snippet, word)
			}
			// In the full mode the plan's window gives the plan a matched block, which the plan's hit
			// names and the issue above it, showing the plan's passage, does not: the case can fail
			// only where the plan names a block.
			if mode == "false" {
				if results[planAddedAt].BlockID == nil {
					t.Errorf("the plan %s names no block, so the issue above it decides nothing about borrowing one\n%s", planAdded.ID, dumpPlacement(results))
				}
				if results[addedAt].BlockID != nil {
					t.Errorf("issue %s carries its plan's block_id %q; want none on an issue hit", issueAdded.Key, *results[addedAt].BlockID)
				}
			}

			// (b) The hit issue moves up directly above its own spec document.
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

			// (c) The title-hit issue already ranks above its document and is not pulled down: it
			// leads the page, above the moved and added issues, and above its own plan document.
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
			// It too shows its document's matched passage, not its title: the plan's "checklist".
			if hit := &results[aboveAt]; !strings.Contains(strings.ToLower(hit.Snippet), "checklist") {
				t.Errorf("keywords_only=%s: issue %s snippet %q; want its plan document's passage (holding \"checklist\")", mode, issueAbove, hit.Snippet)
			}

			// With no narrowing, the owner-by-alice of a bob-written plan is added above it too.
			if issuePlace(issueAuthor) < 0 || docPlace(issueAuthor) < 0 {
				t.Errorf("keywords_only=%s: issue %s at %d and its plan at %d; want the unfiltered search to add it above its plan\n%s",
					mode, issueAuthor, issuePlace(issueAuthor), docPlace(issueAuthor), dumpPlacement(results))
			}
		})
	}

	// An author= filter the issue's own created_by fails leaves the issue out, though its own
	// document, by that author, is a hit. The plan bob wrote is answered; the issue alice owns is
	// not added, because the added issue must meet the search's own author narrowing.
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

	// A query that writes conditions - here a phrase - adds no issue at all, since whether the
	// issue's own text meets the conditions cannot be answered without reading its row, a read past
	// main's (dispatch://INFRA-4896/spec#b-r10-cost). The plans that hold the phrase are answered;
	// no issue is.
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

	// Two issues whose plans tie. Each issue stands directly above its own plan, in both modes, and
	// in the keyword mode the two plans' ranks are equal, so the case decides the tie.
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

	t.Run("identity reranking preserves actual issue and document pages", func(t *testing.T) {
		for _, offset := range []string{"0", "1", "2"} {
			query := url.Values{"q": {tieWord}, "limit": {"2"}, "offset": {offset}}.Encode()
			base := searchResponse(t, handler, query)
			if len(base.Results) != 2 || base.Degraded != "" {
				t.Fatalf("control at offset %s must find a full page in meaning search: %+v", offset, base)
			}
			calls := 0
			served.deps.SearchReranking = SearchReranking{Timeout: time.Second, Client: rerankForTest(func(_ context.Context, _ string, input []rerank.Input) ([]int, error) {
				calls++
				order := make([]int, len(input))
				for i := range order {
					order[i] = i
				}
				return order, nil
			})}
			got := searchResponse(t, handler, query)
			served.deps.SearchReranking = SearchReranking{}
			if calls != 1 || got.RerankFallback != "" || !reflect.DeepEqual(got.Results, base.Results) {
				t.Errorf("offset %s: identity reranker calls=%d fallback=%q\ngot:\n%s\nwant:\n%s",
					offset, calls, got.RerankFallback, dumpPlacement(got.Results), dumpPlacement(base.Results))
			}
		}
	})
}

// dumpPlacement renders a search page as one "place kind id owner rank snippet" line each, for a
// failure to read the whole order at once.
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
