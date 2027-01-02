//go:build testhooks

package changeplan

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	checklistMarkdown = "# Release checklist\n\n1. Freeze main.\n2. Bump the version.\n3. Write the changelog.\n4. Tag the release.\n"
	specEditedAtEnd   = `POST artifacts/a-spec/block-edits {"edits":[{"block":"b-4","markdown":"Fast to read.\n\n` + columnSentence + `"}],"version":3}`
	scanWritten       = `{"blocks":{"4":"Fast to read and to scan."},"summary":"Says the board is also fast to scan."}`
	scanSuggested     = `POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Fast to read."},"body":"Says the board is also fast to scan.",` +
		`"suggestion":{"replace_with":"Fast to read and to scan."}}`
)

func TestADocumentChangeIsASuggestionUnlessTheWordsAskForADirectEdit(t *testing.T) {
	t.Parallel()
	summarySpec := "# Board columns\n\n## Summary\n\nThe board shows columns.\n\nFast to read.\n"
	unsaid := map[string]float64{none: 0.86, "suggest": 0.09, "direct": 0.05}
	direct := map[string]float64{"direct": 0.96, none: 0.03, "suggest": 0.01}
	for name, tc := range map[string]struct {
		markdown string
		words    string
		how      map[string]float64
		block    string
		want     string
	}{
		"a sentence added at the end": {specMarkdown, specWords, unsaid, "", specAtEnd},
		"a sentence added under a heading": {summarySpec, "In the spec of DEMO-7, add this sentence under the Summary heading: “" + columnSentence + "”",
			unsaid, "", specAtEnd},
		"a sentence replaced": {specMarkdown, "In the spec of DEMO-7, replace “Fast to read.” with “Fast to read and to scan.”", unsaid, "block:3",
			scanSuggested},
		"the planner is in doubt of an edit": {specMarkdown, "Edit the spec of DEMO-7 directly: add at its end “" + columnSentence + "”",
			map[string]float64{"direct": 0.45, none: 0.4, "suggest": 0.15}, "", specAtEnd},
		"the text changed now": {specMarkdown, "Change the text now: in the spec of DEMO-7, add this sentence at its end: “" + columnSentence + "”",
			direct, "", specEditedAtEnd},
		"an edit made directly": {specMarkdown, "Edit the spec of DEMO-7 directly, no suggestion: add this sentence at its end: “" + columnSentence + "”",
			direct, "", specEditedAtEnd},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documentedAs(tc.markdown, specEntry), "")
			source.scores = map[string]float64{"edit:direct": 0.95}
			source.odds = map[string]map[string]float64{"edit:direct": tc.how}
			if tc.block != "" {
				source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:where"] = tc.block, "change", none
				source.titles = scanWritten
			}
			_, got := plannedListed(t, source, Request{Words: tc.words, Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
			if !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
			asked := false
			for _, questions := range *source.asked {
				_, asked = questions["edit:direct"]
				if asked {
					break
				}
			}
			if !asked {
				t.Error("no typed judgment was asked whether the words ask for a direct edit")
			}
		})
	}
}

func TestASuggestionReplacesTheWordsOfTheChosenBlockAndTheWriterSeesNoOther(t *testing.T) {
	t.Parallel()
	source := hearing(documented(specEntry), "")
	source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:where"] = "block:3", "change", none
	source.titles = scanWritten
	var input string
	source.scripted.wrote = &input
	_, got := plannedListed(t, source, Request{Words: "suggest in the spec of DEMO-7 that it is fast to read and to scan", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	if !slices.Equal(got, []string{scanSuggested}) {
		t.Fatalf("plan = %s, want %s", got, scanSuggested)
	}
	if !strings.Contains(input, "Fast to read.") || strings.Contains(input, "The board shows columns.") {
		t.Errorf("the writer saw %s; want the chosen block alone", input)
	}
	for _, questions := range *source.asked {
		if _, held := questions["edit:do:1"]; held {
			t.Errorf("a change in one place asked about each block; want one question for the block")
		}
	}
}

func TestADirectEditByOpsHoldsEachBlockItReadToTheTokenItRead(t *testing.T) {
	t.Parallel()
	source := hearing(documented(specEntry), "")
	var blocks []map[string]any
	if err := json.Unmarshal([]byte(rangesOf(specMarkdown)), &blocks); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, block := range blocks {
		block["token"] = "token-of-" + block["id"].(string)
		want = append(want, `{"id":"`+block["id"].(string)+`","token":"token-of-`+block["id"].(string)+`"}`)
	}
	read, _ := json.Marshal(blocks)
	source.reads["/api/v2/artifacts/a-spec"] = `{"id":"a-spec","issue_key":"DEMO-7","slug":"spec","name":"spec.md","kind":"doc","markdown":` +
		quotedJSON(specMarkdown) + `,"blocks":` + string(read) + `}`
	source.scores = map[string]float64{"edit:direct": 0.95}
	source.odds = map[string]map[string]float64{"edit:direct": {"direct": 0.96, none: 0.03, "suggest": 0.01}}
	_, got := plannedListed(t, source, Request{Words: "Edit the spec of DEMO-7 directly, no suggestion: add this sentence at its end: “" + columnSentence + "”",
		Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	guard := `"precondition":{"blocks":[` + strings.Join(want, ",") + `]}`
	if len(got) != 1 || !strings.HasPrefix(got[0], "POST artifacts/a-spec/edits ") || !strings.Contains(got[0], guard) {
		t.Fatalf("plan = %s, want one edit by ops that holds %s", got, guard)
	}
}

func TestADirectEditByOpsOverAReadWithNoBlockTokensHoldsTheDocumentToItsToken(t *testing.T) {
	t.Parallel()
	source := hearing(documented(specEntry), "")
	source.reads["/api/v2/artifacts/a-spec"] = `{"id":"a-spec","issue_key":"DEMO-7","slug":"spec","name":"spec.md","kind":"doc","markdown":` +
		quotedJSON(specMarkdown) + `,"token":"token-of-the-document","blocks":` + rangesOf(specMarkdown) + `}`
	source.scores = map[string]float64{"edit:direct": 0.95}
	source.odds = map[string]map[string]float64{"edit:direct": {"direct": 0.96, none: 0.03, "suggest": 0.01}}
	_, got := plannedListed(t, source, Request{Words: "Edit the spec of DEMO-7 directly, no suggestion: add this sentence at its end: “" + columnSentence + "”",
		Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	guard := `"precondition":{"document":"token-of-the-document"}`
	if len(got) != 1 || !strings.HasPrefix(got[0], "POST artifacts/a-spec/edits ") || !strings.Contains(got[0], guard) {
		t.Fatalf("plan = %s, want one edit by ops that holds %s", got, guard)
	}
}

func TestEachPlaceOfASuggestionIsARowAndADirectEditOfThemIsOne(t *testing.T) {
	t.Parallel()
	written := `{"blocks":{"2":"The board shows its columns.","4":"Quick to read."},"summary":"Rewords two sentences."}`
	for name, tc := range map[string]struct {
		direct string
		want   []string
	}{
		"suggested": {none, []string{
			`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"The board shows columns."},"body":"Rewords two sentences.","suggestion":{"replace_with":"The board shows its columns."}}`,
			`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Fast to read."},"body":"Rewords two sentences.","suggestion":{"replace_with":"Quick to read."}}`,
		}},
		"edited directly": {"direct", []string{
			`POST artifacts/a-spec/block-edits {"edits":[{"block":"b-2","markdown":"The board shows its columns."},{"block":"b-4","markdown":"Quick to read."}],"version":3}`,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documented(specEntry), "")
			source.choices["edit:do:1"], source.choices["edit:do:3"], source.choices["edit:where"] = "change", "change", none
			source.choices["edit:direct"], source.scores = tc.direct, map[string]float64{"edit:several": 1}
			source.titles = written
			if got := filledRows(t, source, Request{Words: "reword both sentences of the spec of DEMO-7", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, tc.want) {
				t.Fatalf("rows = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAMovedStepIsTakenFromItsPlaceAndPutWhereTheWordsSay(t *testing.T) {
	t.Parallel()
	source := hearing(documentedAs(checklistMarkdown, specEntry), "")
	source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:to:3"] = "block:3", "move", "before:2"
	source.titles = `{"insert":"2. Write the changelog.","summary":"Moves the changelog step before the version bump."}`
	want := []string{
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Write the changelog."},"body":"Moves the changelog step before the version bump.","suggestion":{"replace_with":""}}`,
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Freeze main."},"body":"Moves the changelog step before the version bump.","suggestion":{"replace_with":"Freeze main.\n2. Write the changelog."}}`,
	}
	if got := filledRows(t, source, Request{Words: "suggest moving the changelog step before the version bump", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Fatalf("rows = %s, want %s", got, want)
	}
}

func TestAMoveWhoseWordsCannotBeReadIsAnErrorAndNoRemoval(t *testing.T) {
	t.Parallel()
	for name, written := range map[string]string{
		"a reply that is no JSON":     "Moves the changelog step before the version bump.",
		"a reply that holds no words": `{"summary":"Moves the changelog step before the version bump."}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documentedAs(checklistMarkdown, specEntry), "")
			source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:to:3"] = "block:3", "move", "before:2"
			source.titles = written
			got := filledRows(t, source, Request{Words: "suggest moving the changelog step before the version bump", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
			if len(got) != 1 || !strings.HasPrefix(got[0], "error: ") {
				t.Fatalf("rows = %s, want the error that the moved words could not be read, and no row that takes the step out", got)
			}
		})
	}
}

func TestASwapOfTwoStepsMovesTheStepThatTheWordsPutBeforeTheOther(t *testing.T) {
	t.Parallel()
	source := hearing(documentedAs(checklistMarkdown, specEntry), "")
	source.choices["edit:how"] = "move"
	source.odds = map[string]map[string]float64{
		"edit:block": {"block:2": 0.51, "block:3": 0.44, none: 0.05},
		"edit:to:2":  {"before:4": 0.41, "before:1": 0.3, "end": 0.2},
		"edit:to:3":  {"before:2": 0.83, "before:1": 0.1, "end": 0.04},
		"edit:move":  {"block:3:before:2": 0.7, "block:2:before:4": 0.2, "block:2:before:1": 0.1},
	}
	source.titles = `{"insert":"2. Write the changelog.","summary":"Moves the changelog step before the version bump."}`
	var input string
	source.scripted.wrote = &input
	rows := filledRows(t, source, Request{Words: "suggest moving the changelog step before the version bump", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	if len(rows) != 2 || !strings.Contains(rows[0], `"quote":"Write the changelog."`) || !strings.Contains(rows[1], `"quote":"Freeze main."`) {
		t.Fatalf("rows = %s, want the changelog step taken out and put after the freeze", rows)
	}
	if !strings.Contains(input, `"do":"move"`) {
		t.Errorf("the writer saw %s; want the step marked as moved", input)
	}
}

func TestTwoMovesThatAreAboutAsLikelyAreWeighedAgainstEachOther(t *testing.T) {
	t.Parallel()
	spec := "# Back-links in issue specs\n\n## Summary\n\nEach spec shows a link back to its issue.\n\n## Requirements\n\n" +
		"- A back-link to the issue.\n- A back-link to the parent.\n- Back-links update.\n\n## Back-link\n\nPart of DEMO-3. Parent: none.\n"
	for name, tc := range map[string]struct {
		odds map[string]map[string]float64
		asks bool
	}{
		"close": {map[string]map[string]float64{
			"edit:block": {"block:8": 0.34, none: 0.23, "block:2": 0.14, "block:7": 0.14, "block:4": 0.05},
			"edit:to:2":  {"before:1": 0.74, "before:0": 0.19, "before:4": 0.04, "before:7": 0.01},
			"edit:to:7":  {"before:3": 0.35, "before:1": 0.33, "before:2": 0.16, "before:0": 0.12},
			"edit:to:8":  {"before:0": 0.29, "before:1": 0.26, "before:3": 0.25, "before:2": 0.08},
			"edit:move":  {"block:8:before:1": 0.55, "block:8:before:0": 0.25, "block:2:before:1": 0.15, "block:8:before:3": 0.05},
		}, true},
		"clear": {map[string]map[string]float64{
			"edit:block": {"block:8": 0.8, none: 0.1, "block:2": 0.1},
			"edit:to:2":  {"before:1": 0.74, "before:0": 0.19},
			"edit:to:8":  {"before:1": 0.8, "before:0": 0.2},
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documentedAs(spec, specEntry), "")
			source.choices["edit:how"], source.odds = "move", tc.odds
			source.titles = `{"insert":"Part of DEMO-3. Parent: none.","summary":"Puts the back-link first."}`
			want := []string{
				`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Part of DEMO-3. Parent: none."},"body":"Puts the back-link first.","suggestion":{"replace_with":""}}`,
				`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Back-links in issue specs"},"body":"Puts the back-link first.",` +
					`"suggestion":{"replace_with":"Back-links in issue specs\n\nPart of DEMO-3. Parent: none."}}`,
			}
			if got := filledRows(t, source, Request{Words: "suggest an edit of the spec so the back-link comes first", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, want) {
				t.Fatalf("rows = %s, want %s", got, want)
			}
			asked := false
			for _, questions := range *source.asked {
				_, held := questions["edit:move"]
				asked = asked || held
			}
			if asked != tc.asks {
				t.Errorf("the moves were weighed against each other: %v, want %v", asked, tc.asks)
			}
		})
	}
}

func TestABlockThatHoldsTheWholeDocumentGetsNoQuestionOfWhereItMoves(t *testing.T) {
	t.Parallel()
	source := hearing(documentedAs(checklistMarkdown, specEntry), "")
	source.choices["edit:how"] = "move"
	source.odds = map[string]map[string]float64{
		"edit:block": {"block:3": 0.75, "block:0": 0.2, none: 0.05},
		"edit:to:0":  {"end": 1},
		"edit:to:3":  {"before:2": 0.9, "end": 0.1},
	}
	source.titles = `{"insert":"2. Write the changelog.","summary":"Moves the changelog step before the version bump."}`
	rows := filledRows(t, source, Request{Words: "suggest moving the changelog step before the version bump", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	if len(rows) != 2 || !strings.Contains(rows[0], `"quote":"Write the changelog."`) {
		t.Fatalf("rows = %s, want the changelog step moved", rows)
	}
	for _, questions := range *source.asked {
		for id, question := range questions {
			var offered map[string]string
			if question.Type == "choice" && (json.Unmarshal(question.Criteria, &offered) != nil || len(offered) == 0) {
				t.Errorf("%s is a choice with no option: %s", id, question.Criteria)
			}
		}
	}
}

func TestAMovedSectionIsItsHeadingWithItsWordsAndLeavesItsPlaceFirst(t *testing.T) {
	t.Parallel()
	source := hearing(documentedAs("# Back-links\n\n## Summary\n\nShort.\n\n## Back-link\n\nPart of DEMO-3.\n", specEntry), "")
	source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:to:3"] = "block:3", "move", "before:1"
	source.titles = `{"insert":"## Back-link\n\nPart of DEMO-3.","summary":"Puts the back-link first."}`
	want := []string{
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","occurrence":1,"quote":"Back-link"},"body":"Puts the back-link first.","suggestion":{"replace_with":""}}`,
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Part of DEMO-3."},"body":"Puts the back-link first.","suggestion":{"replace_with":""}}`,
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Back-links"},"body":"Puts the back-link first.","suggestion":{"replace_with":"Back-links\n\n## Back-link\n\nPart of DEMO-3."}}`,
	}
	if got := filledRows(t, source, Request{Words: "suggest an edit of the spec so the back-link comes first", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Fatalf("rows = %s, want %s", got, want)
	}
	for _, questions := range *source.asked {
		if question, held := questions["edit:block"]; held && !strings.Contains(string(question.Criteria), "Part of DEMO-3.") {
			t.Errorf("the block question offers %s; want the heading shown with the words of its section", question.Criteria)
		}
	}
}

func TestAMoveAsksWhereTheLikelyBlockGoesAndNotWhereAnyBlockGoes(t *testing.T) {
	t.Parallel()
	source := hearing(documentedAs("# Back-links\n\n## Summary\n\nEach spec links back to its issue.\n\n## Back-link\n\nPart of DEMO-3.\n", specEntry), "")
	source.choices["edit:how"] = "move"
	source.odds = map[string]map[string]float64{
		"edit:block": {"block:4": 0.30, none: 0.20, "block:2": 0.18, "block:3": 0.16, "block:1": 0.1},
		"edit:to":    {"before:2": 0.24, "before:1": 0.22, "before:4": 0.15, "before:0": 0.14},
		"edit:to:4":  {"before:1": 0.7, "before:0": 0.2, "before:2": 0.1},
		"edit:to:3":  {"before:1": 0.6, "before:0": 0.3},
		"edit:to:2":  {"before:1": 0.5, "end": 0.3},
	}
	source.titles = `{"insert":"Part of DEMO-3.","summary":"Puts the back-link first."}`
	want := []string{
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Part of DEMO-3."},"body":"Puts the back-link first.","suggestion":{"replace_with":""}}`,
		`POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Back-links"},"body":"Puts the back-link first.","suggestion":{"replace_with":"Back-links\n\nPart of DEMO-3."}}`,
	}
	if got := filledRows(t, source, Request{Words: "suggest an edit of the spec so the back-link comes first", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, want) {
		t.Fatalf("rows = %s, want %s", got, want)
	}
}

func TestANewItemOfAListGoesRightAfterTheItemBeforeIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		direct string
		want   string
	}{
		"suggested": {none, `POST DEMO-7/comments {"anchor":{"artifact":"a-spec","quote":"Write the changelog."},"body":"Adds a smoke test step before tagging.",` +
			`"suggestion":{"replace_with":"Write the changelog.\n4. Run the export smoke test."}}`},
		"edited directly": {"direct", `POST artifacts/a-spec/block-edits {"edits":[{"block":"b-2","markdown":"1. Freeze main.\n2. Bump the version.\n3. Write the changelog.\n` +
			`4. Run the export smoke test.\n4. Tag the release."}],"version":3}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documentedAs(checklistMarkdown, specEntry), "")
			source.choices["edit:where"], source.choices["edit:direct"] = "before:4", tc.direct
			source.titles = `{"insert":"4. Run the export smoke test.","summary":"Adds a smoke test step before tagging."}`
			_, got := plannedListed(t, source, Request{Words: "add a step to run the export smoke test before tagging", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
			if !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAQuoteThatStandsTwiceInTheDocumentNamesWhichOne(t *testing.T) {
	t.Parallel()
	source := hearing(documentedAs("# Board columns\n\nFast to read.\n\n## Goals\n\nFast to read.\n", specEntry), "")
	source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:where"] = "block:3", "change", none
	source.titles = scanWritten
	want := `POST DEMO-7/comments {"anchor":{"artifact":"a-spec","occurrence":1,"quote":"Fast to read."},"body":"Says the board is also fast to scan.",` +
		`"suggestion":{"replace_with":"Fast to read and to scan."}}`
	if _, got := plannedListed(t, source, Request{Words: "under Goals, suggest it is fast to read and to scan", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, []string{want}) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestAQuoteCountsItsPlacesInTheTextAsTheServerFindsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		first, last, titles, with, occurrence string
	}{
		"bold words in the first place": {"Fast **to** read.", "Fast to read.", scanWritten, "Fast to read and to scan.", `"occurrence":1,`},
		"the words in a link's address": {"[Board](https://example.com/Fast) rules.", "Fast",
			`{"blocks":{"4":"Fast to scan."},"summary":"Says the board is also fast to scan."}`, "Fast to scan.", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documentedAs("# Board columns\n\n"+tc.first+"\n\n## Goals\n\n"+tc.last+"\n", specEntry), "")
			source.choices["edit:block"], source.choices["edit:how"], source.choices["edit:where"] = "block:3", "change", none
			source.titles = tc.titles
			want := `POST DEMO-7/comments {"anchor":{"artifact":"a-spec",` + tc.occurrence + `"quote":` + quotedJSON(tc.last) + `},"body":"Says the board is also fast to scan.",` +
				`"suggestion":{"replace_with":` + quotedJSON(tc.with) + `}}`
			if _, got := plannedListed(t, source, Request{Words: "under Goals, suggest it is fast to read and to scan", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}); !slices.Equal(got, []string{want}) {
				t.Fatalf("plan = %s, want %s", got, want)
			}
		})
	}
}

func TestAPlaceTheDocumentDoesNotHaveIsSaidInTheQuestion(t *testing.T) {
	t.Parallel()
	missing := hearing(documented(specEntry), "")
	missing.choices["edit:where"] = "missing"
	_, got := plannedListed(t, missing, Request{Words: "In the spec of DEMO-7, add this sentence under the Summary heading: “" + columnSentence + "”", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	want := "The spec of DEMO-7 has no heading or words where you asked for it. Where in the spec of DEMO-7 should it go: at the start, at the end, or after one of its headings, “Board columns” or “Goals”?"
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("plan = %s, want %s", got, want)
	}

	unplaced := hearing(documented(specEntry), "")
	unplaced.choices["edit:where"] = none
	_, got = plannedListed(t, unplaced, Request{Words: "In the spec of DEMO-7, add “" + columnSentence + "”", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
	if want := []string{"Where in the spec of DEMO-7 should it go: at the start, at the end, or after one of its headings, “Board columns” or “Goals”?"}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestASuggestionInAProjectDocumentIsACommentOfThatDocument(t *testing.T) {
	t.Parallel()
	runbook := `{"id":"a-runbook","slug":"cert-runbook","name":"Cert runbook","kind":"doc","created_by":{"kind":"person","id":"ana@example.com"}}`
	source := hearing(scripted{
		choices: map[string]string{"route": documentText, "path:id": "a-runbook", "edit:block": "block:2", "edit:how": "change", "edit:where": none},
		titles:  `{"blocks":{"3":"2. Copy it to /etc/certs/current/server.pem."},"summary":"Step 2 copies it to the current path."}`,
		reads: map[string]string{
			"/api/v2/projects/OPS/artifacts": `{"items":[` + runbook + `]}`,
			"/api/v2/artifacts/a-runbook": `{"id":"a-runbook","slug":"cert-runbook","name":"Cert runbook","kind":"doc","markdown":` +
				quotedJSON("# Runbook\n\n1. Announce it.\n2. Copy it to /etc/certs/old/server.pem.\n3. Check it.\n") + `}`,
		},
		notes: &[]string{},
	}, "")
	want := `POST artifacts/a-runbook/comments {"anchor":{"artifact":"a-runbook","quote":"Copy it to /etc/certs/old/server.pem."},"body":"Step 2 copies it to the current path.",` +
		`"suggestion":{"replace_with":"Copy it to /etc/certs/current/server.pem."}}`
	if _, got := plannedListed(t, source, Request{Words: "step 2 of the cert runbook has the old path, suggest /etc/certs/current/server.pem", Page: going.Page{Project: "OPS", Path: "/projects/OPS/documents/cert-runbook"}}); !slices.Equal(got, []string{want}) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
}

func TestTheDocumentOfThePageIsTheOneTheWordsChange(t *testing.T) {
	t.Parallel()
	guide := `{"id":"a-guide","slug":"board-style-guide","name":"Board style guide","kind":"doc"}`
	rules := `{"id":"a-rules","slug":"api-guidelines","name":"API guidelines","kind":"doc"}`
	want := `POST artifacts/a-guide/comments {"anchor":{"artifact":"a-guide","quote":"Column headers use grey-600 on white."},` +
		`"body":"Uses grey-700 for column headers.","suggestion":{"replace_with":"Column headers use grey-700 on white."}}`
	for _, words := range []string{
		"suggest grey-700 for column headers instead of grey-600, for contrast",
		"in the board style guide suggest grey-700 for column headers instead of grey-600, for contrast",
	} {
		source := hearing(scripted{
			choices: map[string]string{"route": documentText, "edit:block": "block:1", "edit:how": "change", "edit:where": none},
			titles:  `{"blocks":{"2":"Column headers use grey-700 on white."},"summary":"Uses grey-700 for column headers."}`,
			reads: map[string]string{
				"/api/v2/projects/DEMO/artifacts": `{"items":[` + rules + `,` + guide + `]}`,
				"/api/v2/artifacts/a-guide": `{"id":"a-guide","slug":"board-style-guide","name":"Board style guide","kind":"doc","markdown":` +
					quotedJSON("# Board style\n\nColumn headers use grey-600 on white.\n") + `}`,
			},
			notes: &[]string{},
		}, "")
		if _, got := plannedListed(t, source, Request{Words: words, Page: going.Page{Project: "DEMO", Path: "/projects/DEMO/documents/board-style-guide"}}); !slices.Equal(got, []string{want}) {
			t.Errorf("%q: plan = %s, want %s", words, got, want)
		}
	}
}

func TestACommentWriteWhoseWordsGiveNewWordingIsASuggestionInTheDocument(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		suggests bool
		want     string
	}{
		"new wording":    {true, specAtEnd},
		"only a comment": {false, `POST DEMO-7/comments {"body":"The order should be saved for each person."}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documented(specEntry), `{"body":"The order should be saved for each person."}`)
			source.choices["route"], source.choices["path:key"], source.choices["path:id"] = issueSuggestion, "DEMO-7", "a-spec"
			source.yes = map[string]bool{"edit:suggests": tc.suggests, "touch:body": true}
			_, got := plannedListed(t, source, Request{Words: "suggest in the spec that the column order is saved for each person", Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}})
			if !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("plan = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestTheBlocksOfADocumentAreItsHeadingsParagraphsItemsAndCode(t *testing.T) {
	t.Parallel()
	markdown := "# Title\n\nOne line\nand its next line.\n\n- [ ] A task\n  that goes on.\n2. Second\n\n---\n\n> Quoted\n> words.\n\n```go\nx := 1\n```\n"
	type shown struct{ Markdown, Marker, Words string }
	var got []shown
	for _, b := range documentBlocks(markdown) {
		got = append(got, shown{b.markdown, b.marker, b.words})
		if b.marker != "" && strings.Index(markdown[b.at:], strings.SplitN(b.words, "\n", 2)[0]) != 0 {
			t.Errorf("block %q starts its words at %d, where the markdown holds %q", b.words, b.at, markdown[b.at:min(len(markdown), b.at+10)])
		}
	}
	want := []shown{
		{"# Title", "# ", "Title"},
		{"One line\nand its next line.", "", "One line\nand its next line."},
		{"- [ ] A task\n  that goes on.", "- [ ] ", "A task\nthat goes on."},
		{"2. Second", "2. ", "Second"},
		{"> Quoted\n> words.", "> ", "Quoted\nwords."},
		{"```go\nx := 1\n```", "", "x := 1"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("blocks = %+v, want %+v", got, want)
	}
}

func TestAWriteNeverFillsTheSessionItsCallIsMadeIn(t *testing.T) {
	t.Parallel()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: postComment, Method: "POST", Pattern: "/api/v2/issues/{key}/comments", Group: "issues", Row: "Comment on", Words: map[string]string{"body": "comment"},
			Query: []goingapi.Parameter{{Name: "session", Schema: json.RawMessage(`{"type":"string"}`)}},
			Body:  json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string"}}}`)},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := hearing(commenting("touch:query:session"), `{"body":"`+commentSaid+`","query:session":"s-1"}`)
	outcome, err := PlanChosen(t.Context(), source, Request{Words: "comment that it shipped on Monday", Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}}, catalogue)
	if err != nil || outcome.Proposal == nil {
		t.Fatalf("plan = %+v (%v), want the comment", outcome, err)
	}
	if arguments := string(outcome.Proposal.Changes[0].Arguments); strings.Contains(arguments, "session") {
		t.Errorf("the call is %s; want no session, which the server gives the call it makes as the person", arguments)
	}
	for _, questions := range *source.asked {
		if _, asked := questions["touch:query:session"]; asked {
			t.Error("a judgment was asked whether the words give the session of the call")
		}
	}
}

func filledRows(t *testing.T, source Source, request Request) []string {
	t.Helper()
	catalogue := listedCatalogue(t)
	operation, held := catalogue.Named(editDocument)
	if !held {
		t.Fatal("the catalogue holds no edit of a document")
	}
	changes, _, err := fillOperations(t.Context(), source, catalogue, operation, request)
	var asked askError
	switch {
	case errors.As(err, &asked):
		return []string{asked.question}
	case err != nil:
		return []string{"error: " + err.Error()}
	}
	var rows []string
	for _, change := range changes {
		rows = append(rows, shownCall(t, change))
	}
	return rows
}
