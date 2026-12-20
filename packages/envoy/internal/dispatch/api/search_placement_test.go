package api

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
func TestSearchAddsAnIssueAboveItsOwnDocument(t *testing.T) {
	t.Parallel()
	const word = "zygquxflux"
	handler := newTestHandler(t)

	// issueAdded is not itself a hit; only its plan holds the word.
	issueAdded := createInteractionIssue(t, handler, "PLACE", "Pelican roster duties", "Weekly crew notes.")
	planAdded := uploadSearchDocument(t, handler, issueAdded.Key, "rollout-plan.md",
		"# Rollout\n\nThe "+word+" rollout schedule for next quarter.\n")

	// issueMoved is a hit through its spec, and its primary-spec document is a hit it ranks below.
	issueMoved := createSearchIssue(t, handler, "PLACE", "Kestrel mapping effort",
		"The "+word+" calibration runs for each cycle.")

	// issueAbove is a title hit that already ranks above its own matching plan document.
	issueAbove := createSearchIssue(t, handler, "PLACE", word+" dashboard", "Status overview.")
	planAbove := uploadSearchDocument(t, handler, issueAbove, "above-notes.md",
		"# Notes\n\nThe "+word+" rollout checklist for crews.\n")

	for _, mode := range []string{"true", "false"} {
		t.Run("keywords_only="+mode, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			results := body.Results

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

			// A sanity check that the fixture ids resolve so the slices.Index lookups mean
			// something: the two plan documents are distinct rows.
			if planAdded.ID == planAbove.ID {
				t.Fatalf("the two plan documents share an id %s; the fixture is wrong", planAdded.ID)
			}
		})
	}
}

// dumpPlacement renders a search page as one "rank kind id snippet" line each, for a failure to
// read the whole order at once.
func dumpPlacement(results []displaymodel.SearchResult) string {
	var b strings.Builder
	for i, r := range results {
		snippet := r.Snippet
		if len(snippet) > 60 {
			snippet = snippet[:60]
		}
		b.WriteString("  ")
		b.WriteString(strings.TrimSpace(strings.Join([]string{itoa(i), r.Kind, r.ID, "owner=" + r.Owner.Key, snippet}, " ")))
		b.WriteByte('\n')
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
