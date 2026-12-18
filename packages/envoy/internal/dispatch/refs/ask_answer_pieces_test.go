package refs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An answer part's text splits into the pieces it joins: each chosen label, the answerer's own
// words, and the text between them. A head of the part, as an excerpt cuts one, splits up to the
// cut, the piece the cut falls inside cut to what the head holds of it; a text the answer did not
// make splits into nothing. The pieces join into the part's text whatever the answer holds, an
// answer whose one label is empty among them.
func TestAnAnswerPartSplitsIntoItsLabelsItsJoinsAndItsWords(t *testing.T) {
	t.Parallel()
	words := "Use $x$"
	answer := model.AskAnswer{User: "bob", Selected: []string{"Pick $n$", "No"}, Text: &words}
	whole := askAnswerText(answer)
	if whole != "Pick $n$, No - Use $x$" {
		t.Fatalf("the answer part's text is %q", whole)
	}
	show := func(pieces []AskAnswerPiece) []string {
		shown := make([]string, len(pieces))
		for index, piece := range pieces {
			shown[index] = fmt.Sprintf("%d:%q:%d:%t", piece.Kind, piece.Text, piece.Label, piece.Cut)
		}
		return shown
	}
	for _, split := range []struct {
		name, text string
		want       []AskAnswerPiece
		ok         bool
	}{
		{"whole", whole, []AskAnswerPiece{
			{Kind: AskAnswerLabel, Text: "Pick $n$"}, {Kind: AskAnswerJoin, Text: ", "},
			{Kind: AskAnswerLabel, Text: "No", Label: 1}, {Kind: AskAnswerJoin, Text: " - "},
			{Kind: AskAnswerWritten, Text: "Use $x$"},
		}, true},
		{"a head inside the words", "Pick $n$, No - Use $", []AskAnswerPiece{
			{Kind: AskAnswerLabel, Text: "Pick $n$"}, {Kind: AskAnswerJoin, Text: ", "},
			{Kind: AskAnswerLabel, Text: "No", Label: 1}, {Kind: AskAnswerJoin, Text: " - "},
			{Kind: AskAnswerWritten, Text: "Use $", Cut: true},
		}, true},
		{"a head inside a label", "Pick $", []AskAnswerPiece{{Kind: AskAnswerLabel, Text: "Pick $", Cut: true}}, true},
		{"a head inside a join", "Pick $n$,", []AskAnswerPiece{
			{Kind: AskAnswerLabel, Text: "Pick $n$"}, {Kind: AskAnswerJoin, Text: ",", Cut: true},
		}, true},
		{"a head at a label's end", "Pick $n$", []AskAnswerPiece{{Kind: AskAnswerLabel, Text: "Pick $n$"}}, true},
		{"an earlier answer's part", "Pick $n$ - Use $y$", nil, false},
		{"no text", "", nil, false},
	} {
		pieces, ok := AskAnswerPieces(split.text, answer)
		if ok != split.ok || !slices.Equal(show(pieces), show(split.want)) {
			t.Errorf("%s: AskAnswerPieces(%q) = %q, %t; want %q, %t", split.name, split.text, show(pieces), ok, show(split.want), split.ok)
		}
	}

	for _, joined := range []struct {
		answer model.AskAnswer
		text   string
	}{
		{model.AskAnswer{Selected: []string{"Yes"}}, "Yes"},
		{model.AskAnswer{Text: &words}, "Use $x$"},
		{model.AskAnswer{Selected: []string{""}, Text: &words}, "Use $x$"},
		{model.AskAnswer{Selected: []string{"", ""}, Text: &words}, ",  - Use $x$"},
		{model.AskAnswer{Selected: []string{}}, ""},
	} {
		if text := askAnswerText(joined.answer); text != joined.text {
			t.Errorf("askAnswerText(%+v) = %q, want %q", joined.answer, text, joined.text)
		}
		if joined.text == "" {
			continue
		}
		pieces, ok := AskAnswerPieces(joined.text, joined.answer)
		var rejoined string
		for _, piece := range pieces {
			rejoined += piece.Text
		}
		if !ok || rejoined != joined.text {
			t.Errorf("AskAnswerPieces(%q) = %q, %t; want pieces joining into it", joined.text, show(pieces), ok)
		}
	}
}
