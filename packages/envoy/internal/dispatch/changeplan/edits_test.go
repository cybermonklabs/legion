package changeplan

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func TestADocumentEditIsPlacedWhereTheWordsSay(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		words, place, text string
		want               string
	}{
		"at its end": {specWords, placeEnd, columnSentence,
			`{"ops":[{"after":"end","markdown":"` + columnSentence + `","op":"insert"}]}`},
		"at its start": {"In the spec of DEMO-7, add this sentence at its start: “" + columnSentence + "”", placeStart, columnSentence,
			`{"ops":[{"before":"start","markdown":"` + columnSentence + `","op":"insert"}]}`},
		"after a named heading": {"In the spec of DEMO-7, add “" + columnSentence + "” under the Goals heading", placeHeading + "Goals", columnSentence,
			`{"ops":[{"after":"heading:Goals","markdown":"` + columnSentence + `","op":"insert"}]}`},
		"in place of a quoted sentence": {"In the spec of DEMO-7, replace “Fast to read.” with “" + columnSentence + "”", placeQuote + "Fast to read.", columnSentence,
			`{"ops":[{"find":"Fast to read.","op":"replace","with":"` + columnSentence + `"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := hearing(documented(specEntry), "")
			source.choices[editPlace], source.choices[editText] = tc.place, tc.text
			_, got := plannedListed(t, source, Request{Words: tc.words, Issue: "DEMO-7", Project: "DEMO"})
			if want := []string{"POST artifacts/a-spec/edits " + tc.want}; !slices.Equal(got, want) {
				t.Fatalf("plan = %s, want %s", got, want)
			}
			var place map[string]string
			for _, questions := range *source.asked {
				if question, held := questions[editPlace]; held {
					if err := json.Unmarshal(question.Criteria, &place); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, option := range []string{placeStart, placeEnd, placeHeading + "Board columns", placeHeading + "Goals"} {
				if _, held := place[option]; !held {
					t.Errorf("the place choice offers %v; want the start, the end and each heading of the spec", place)
				}
			}
		})
	}
}

func TestTheWordsOfADocumentEditAreWrittenOnlyWhereTheyAreNotQuoted(t *testing.T) {
	t.Parallel()
	source := hearing(documented(specEntry), `{"text":"Each person keeps their own column order."}`)
	source.choices[editText] = editWritten
	_, got := plannedListed(t, source, Request{Words: "In the spec of DEMO-7, add at its end that each person keeps their own column order", Issue: "DEMO-7", Project: "DEMO"})
	want := `POST artifacts/a-spec/edits {"ops":[{"after":"end","markdown":"Each person keeps their own column order.","op":"insert"}]}`
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("plan = %s, want %s", got, want)
	}
	if len(*source.wrote) != 1 || !strings.Contains((*source.wrote)[0], "each person keeps their own column order") {
		t.Errorf("the writer was asked %q; want once, with the request", *source.wrote)
	}

	unplaced := hearing(documented(specEntry), "")
	unplaced.choices[editPlace] = none
	_, got = plannedListed(t, unplaced, Request{Words: "In the spec of DEMO-7, add “" + columnSentence + "”", Issue: "DEMO-7", Project: "DEMO"})
	if want := []string{"Where in the spec of DEMO-7 should it go: at the start, at the end, or after one of its headings, “Board columns” or “Goals”?"}; !slices.Equal(got, want) {
		t.Fatalf("plan = %s, want %s", got, want)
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
	outcome, err := PlanChosen(t.Context(), source, Request{Words: "comment that it shipped on Monday", Issue: "DEMO-1", Project: "DEMO"}, catalogue)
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
