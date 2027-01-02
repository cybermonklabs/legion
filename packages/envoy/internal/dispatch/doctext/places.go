package doctext

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Places is where the constructs of a piece stand, in bytes of Piece.Markdown and in the order of the
// text. They are read from the text and not from its blocks, so a piece that Read refuses has them too.
//
// Code is each code block and each code span. Links is each link and picture that is written in
// brackets, with an address or by a definition. Questions is each typed block that waits on a person,
// nested ones too: an id that stands twice is listed once, and a block without an id is not listed.
// Answers is the value of each attribute that holds a person's answer, in the first line of each such
// block. Decision is the first top-level block that is such a block or holds one, and its Position is
// 0 where the piece has none.
type Places struct {
	Code      []text.CodeRange
	Links     []text.LinkRange
	Questions []pmdoc.QuestionBlock
	Answers   []pmdoc.AnswerSpan
	Decision  pmdoc.DecisionCard
}
