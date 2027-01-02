package advice_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	wire "github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/dispatchwire/search"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
)

func link(href string) string { return "https://dispatch.example" + href }

func check(text string) advice.Check {
	return advice.Check{Project: "DSP", Text: text, Link: link}
}

func issueHit(key, status, title, href string) advice.Hit {
	return advice.Hit{Kind: "issue", Owner: search.SearchOwner{Kind: "issue", Key: key, Title: title, Status: status}, Href: href}
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRelatedCheckWithNoResultNamesASearchOfTheFirstThreeLongWords(t *testing.T) {
	got := advice.RelatedCheckLines(nil, check("Fix the big native workspace support for x11"))
	wantLines(t, got, "No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'native workspace support'")
}

func TestRelatedCheckNotMadeUsesTheServersQueryAndQuotesIt(t *testing.T) {
	got := advice.RelatedCheckLines(&advice.Suggestions{Outcome: "not_made", Missing: "the search timed out", SearchQuery: "it's words"}, check("Native workspace"))
	wantLines(t, got, `No related-item check was made: the search timed out. Search before you rely on this being new: dispatch search --project DSP --query 'it'\''s words'`)
}

func TestRelatedCheckWithNoLongWordAsksForWordsAsQuery(t *testing.T) {
	got := advice.RelatedCheckLines(&advice.Suggestions{Missing: "no index"}, check("a to be"))
	wantLines(t, got, "No related-item check was made: no index. Search before you rely on this being new: dispatch search --project DSP with two or three of its words as --query")
}

func TestRelatedCheckListsItemsWithTheirModeAndAskStates(t *testing.T) {
	document := advice.Hit{Kind: "document", Owner: search.SearchOwner{Kind: "document", Project: "DSP", Slug: "notes", Name: "Notes"}, Href: "/projects/DSP/documents/notes"}
	open := issueHit("DSP-2", "todo", "Open question", "/issues/DSP-2/asks/a1")
	open.Kind, open.ID, open.Ask = "ask", "a1", &search.RelatedAsk{State: "open"}
	answered := issueHit("DSP-3", "done", "Answered", "/issues/DSP-3/asks/a2")
	answered.Kind, answered.ID, answered.Ask = "ask", "a2", &search.RelatedAsk{State: "answered"}
	resolved := issueHit("DSP-4", "done", "Resolved", "/issues/DSP-4/asks/a3")
	resolved.Kind, resolved.ID, resolved.Ask = "ask", "a3", &search.RelatedAsk{State: "resolved"}
	unknown := issueHit("DSP-5", "done", "Unknown", "/issues/DSP-5/asks/a4")
	unknown.Kind, unknown.ID = "ask", "a4"
	got := advice.RelatedCheckLines(&advice.Suggestions{
		Outcome: "found", Search: "keywords_only", SearchNote: "meaning search is off",
		Related: []advice.Hit{issueHit("DSP-1", "todo", "Native workspace", "/issues/DSP-1"), document, open, answered, resolved, unknown},
	}, check("Native workspace"))
	wantLines(t, got,
		"Related items (searched by keywords only: meaning search is off):",
		"- DSP-1 [todo] Native workspace → https://dispatch.example/issues/DSP-1",
		"- Notes (DSP/notes) → https://dispatch.example/projects/DSP/documents/notes",
		"- DSP-2 [todo] Open question → https://dispatch.example/issues/DSP-2/asks/a1",
		"  Open: no answer yet.",
		"- DSP-3 [done] Answered → https://dispatch.example/issues/DSP-3/asks/a2",
		"  Answered. Open the link to read the answer.",
		"- DSP-4 [done] Resolved → https://dispatch.example/issues/DSP-4/asks/a3",
		"  Closed. Open the link to read the ask.",
		"- DSP-5 [done] Unknown → https://dispatch.example/issues/DSP-5/asks/a4",
		"  Answer state not reported. Open the link to read the ask.",
	)
}

func TestRelatedCheckTakesAnswerLinesTheCallerRead(t *testing.T) {
	hit := issueHit("DSP-2", "todo", "Q", "/issues/DSP-2/asks/a1")
	hit.Kind, hit.ID, hit.Ask = "ask", "a1", &search.RelatedAsk{State: "answered"}
	c := check("Native workspace")
	c.Answers = map[string][]string{"a1": {"  Answered: yes, ship it."}}
	got := advice.RelatedCheckLines(&advice.Suggestions{Outcome: "found", Search: "meaning_and_keywords", Related: []advice.Hit{hit}}, c)
	wantLines(t, got, "Related items (searched by meaning and keywords):", "- DSP-2 [todo] Q → https://dispatch.example/issues/DSP-2/asks/a1", "  Answered: yes, ship it.")
}

func TestRelatedCheckThatFoundNothingSaysSo(t *testing.T) {
	wantLines(t, advice.RelatedCheckLines(&advice.Suggestions{Outcome: "none", Search: "meaning_and_keywords"}, check("x")),
		"Related-item check searched (meaning and keywords) and found nothing.")
	wantLines(t, advice.RelatedCheckLines(&advice.Suggestions{Outcome: "found"}, check("x")),
		"Related-item check searched and found nothing.")
}

func TestRelatedCheckWithNoOutcomeAndNoItemsWasNotMade(t *testing.T) {
	wantLines(t, advice.RelatedCheckLines(&advice.Suggestions{}, check("Native workspace")),
		"No related-item check was made: the server did not say whether it searched. Search before you rely on this being new: dispatch search --project DSP --query 'Native workspace'")
	wantLines(t, advice.RelatedCheckLines(&advice.Suggestions{Outcome: "later"}, check("Native workspace")),
		"No related-item check was made: the server answered an outcome this client does not know (later). Search before you rely on this being new: dispatch search --project DSP --query 'Native workspace'")
}

func TestRelatedCheckNamesOtherProjectsDuplicatesAndForcedNearCopies(t *testing.T) {
	other := issueHit("OPS-9", "done", "Their answer", "/issues/OPS-9/asks/a9")
	other.Kind, other.ID, other.Ask = "ask", "a9", &search.RelatedAsk{State: "answered"}
	other.Owner.Project = "OPS"
	got := advice.RelatedCheckLines(&advice.Suggestions{
		Outcome: "none", OtherProjects: []advice.Hit{other},
		LikelyDuplicate: &search.DuplicateCandidate{Key: "DSP-7", Status: "todo", Title: "Same", Href: "/issues/DSP-7"},
		NearCopyCheck:   "the check timed out",
		TitleMatches:    []search.DuplicateCandidate{{Key: "DSP-8", Status: "backlog", Title: "Near", Href: "/issues/DSP-8"}},
	}, check("x"))
	wantLines(t, got,
		"Related-item check searched and found nothing.",
		"Answered questions in other projects:",
		"- OPS: OPS-9 [done] Their answer → https://dispatch.example/issues/OPS-9/asks/a9",
		"  Answered. Open the link to read the answer.",
		"Likely duplicate: DSP-7 [todo] Same → https://dispatch.example/issues/DSP-7",
		"Read it. If it is the same work, fold this issue into it by the duplicate rule of skill://using-dispatch.",
		"No near-copy check was made: the check timed out.",
		"Near copy you forced past: DSP-8 [backlog] Near → https://dispatch.example/issues/DSP-8",
	)
}

func TestRelatedCheckWithoutALinkFunctionPrintsTheHref(t *testing.T) {
	got := advice.RelatedCheckLines(&advice.Suggestions{Outcome: "found", Related: []advice.Hit{issueHit("DSP-1", "todo", "T", "/issues/DSP-1")}}, advice.Check{Project: "DSP"})
	wantLines(t, got, "Related items:", "- DSP-1 [todo] T → /issues/DSP-1")
}

func TestDecisionBlockLinesCheckEachNewBlock(t *testing.T) {
	a := &advice.Advice{EditBlocks: &wire.EditBlocks[advice.Hit]{DecisionBlocksAdded: 2, DecisionBlockChecks: []wire.DecisionBlockCheck[advice.Hit]{
		{BlockID: "b1", Question: "Which database?", Suggestions: &advice.Suggestions{Outcome: "none"}},
		{BlockID: "b2", Question: "Ship it now?"},
	}}}
	wantLines(t, advice.DecisionBlockLines(a, check("ignored")),
		"Ask block b1:",
		"Related-item check searched and found nothing.",
		"Ask block b2:",
		"No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'Ship'",
	)
}

func TestDecisionBlockLinesWithoutChecksCountTheNewBlocks(t *testing.T) {
	one := &advice.Advice{EditBlocks: &wire.EditBlocks[advice.Hit]{DecisionBlocksAdded: 1}}
	wantLines(t, advice.DecisionBlockLines(one, check("Native workspace")),
		"1 new ask block:",
		"No related-item check was made: the server sent no check result. Search before you rely on this being new: dispatch search --project DSP --query 'Native workspace'")
	two := &advice.Advice{EditBlocks: &wire.EditBlocks[advice.Hit]{DecisionBlocksAdded: 2}}
	if got := advice.DecisionBlockLines(two, check("x")); len(got) != 2 || got[0] != "2 new ask blocks:" {
		t.Errorf("two new blocks: %q", got)
	}
	if got := advice.DecisionBlockLines(&advice.Advice{}, check("x")); len(got) != 0 {
		t.Errorf("no new block: %q, want none", got)
	}
	if got := advice.DecisionBlockLines(nil, check("x")); len(got) != 0 {
		t.Errorf("no advice: %q, want none", got)
	}
}

func TestDeclinedAskLinesNameEachQuestionAndNote(t *testing.T) {
	one := &advice.Advice{DeclinedAsks: []wire.AdviceDeclinedAsk{{ID: "a 1", Question: "Pick a name?", Note: ""}}}
	wantLines(t, advice.DeclinedAskLines(one, "DSP-1", link),
		"This issue holds a question a person declined to answer. Ask it again only if the facts have changed:",
		"- Declined: Pick a name? → https://dispatch.example/issues/DSP-1/asks/a%201")
	two := &advice.Advice{DeclinedAsks: []wire.AdviceDeclinedAsk{{ID: "a1", Question: "One?", Note: "not now"}, {ID: "a2", Question: "Two?"}}}
	wantLines(t, advice.DeclinedAskLines(two, "DSP-1", link),
		"This issue holds 2 questions a person declined to answer. Ask one again only if the facts have changed:",
		"- Declined: One? → https://dispatch.example/issues/DSP-1/asks/a1",
		"  Their note: not now",
		"- Declined: Two? → https://dispatch.example/issues/DSP-1/asks/a2")
	if got := advice.DeclinedAskLines(&advice.Advice{}, "DSP-1", link); len(got) != 0 {
		t.Errorf("no declined ask: %q", got)
	}
}

func TestDecisionSupportLineIsTodaysLine(t *testing.T) {
	const want = "Before asking a person, run skill://dispatch-decision-support; post none of its list, nor a summary, in an ask, reply, comment, message or document."
	if advice.DecisionSupportLine != want {
		t.Errorf("DecisionSupportLine = %q", advice.DecisionSupportLine)
	}
}

func TestAdviceDecodesTheServersMembers(t *testing.T) {
	var a advice.Advice
	body := `{"issue_status":"triage","your_open_asks":[{"id":"a1","question":"Q"}],"decision_blocks":0,"decision_blocks_added":1,` +
		`"decision_block_checks":[{"block_id":"b1","question":"Q","suggestions":{"outcome":"none","related":[{"kind":"issue","owner":{"kind":"issue","key":"DSP-1"},"snippet_tree":{"t":1},"href":"/issues/DSP-1"}]}}],` +
		`"suggestions":{"outcome":"found","related":[]}}`
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatal(err)
	}
	if a.IssueStatus != "triage" || a.DocumentBlocks == nil || a.EditBlocks == nil || a.DecisionBlocksAdded != 1 ||
		len(a.DecisionBlockChecks) != 1 || a.DecisionBlockChecks[0].Suggestions.Related[0].Owner.Key != "DSP-1" || a.Suggestions.Outcome != "found" {
		t.Errorf("decoded %+v", a)
	}
}
