package pmdoc

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text/smalltextcases"
)

func TestTheBlockScanReadsTheAsksOfTheSmallTexts(t *testing.T) {
	for _, c := range smalltextcases.Read(t, "../text/testdata/cases/small-texts.json") {
		want := c.GoCopy
		if _, err := Parse(c.Text); (err != nil) != c.GoRefuses {
			t.Errorf("%s: Parse(%q) = %v, want it refused %t", c.Name, c.Text, err, c.GoRefuses)
		}
		var questions [][2]string
		for _, block := range QuestionBlocks(c.Text) {
			questions = append(questions, [2]string{block.ID, block.CopiedFrom})
		}
		if !slices.Equal(questions, want.Questions) {
			t.Errorf("%s: QuestionBlocks(%q) reads %q, want %q", c.Name, c.Text, questions, want.Questions)
		}
		var answers []string
		for _, span := range AnswerAttributeSpans(c.Text) {
			answers = append(answers, c.Text[span.Start:span.End])
		}
		if !slices.Equal(answers, want.Answers) {
			t.Errorf("%s: AnswerAttributeSpans(%q) reads %q, want %q", c.Name, c.Text, answers, want.Answers)
		}
	}
}
