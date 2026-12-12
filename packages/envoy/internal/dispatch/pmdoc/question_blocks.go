package pmdoc

import (
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// QuestionBlock is one question block a document's text declares: its id and, for a copy, the
// uuid of the ask settlement wrote into it as copied_from, which the copy's block node's
// copied_from tuple holds too and refs' question map reads first (refs.QuestionMap).
type QuestionBlock struct {
	ID, CopiedFrom string
}

// QuestionBlocks is every question block markdown declares, in document order, the first of each
// id: each typed block of a type that waits on a person (TypeWaitsOnPerson) that holds an id, as
// the one ask-block reader (readAskBlocks of @legion/proof-editor/headless) reads them from the
// engine's syntax tree. A fenced example of a directive is code to the parser, and a line of front
// matter is no Markdown to it, so a `copied_from` either carries names no question of this
// document. refs' question map reads a document's question blocks with it (refs.QuestionMap).
//
// It reads the parser's syntax tree before any schema step, so a stored text a later rule
// refuses still names its questions. An error is the Markdown engine's, such as a read past its
// CPU or heap limit: a read that fails answers no blocks, never an empty list a caller would take
// for a text that holds no question.
func QuestionBlocks(markdown string) ([]QuestionBlock, error) {
	if failure := questionBlocksFailure.Load(); failure != nil {
		return nil, *failure
	}
	policy := serverRead
	policy.TypedBlocks = mdengine.TypedBlocksNone
	policy.SyntaxOnly = true
	reading, err := readMarkdown(markdown, readOptions{policy: policy, frontmatter: true, at: fromStart, syntax: true})
	if err != nil {
		return nil, err
	}
	blocks := make([]QuestionBlock, 0, len(reading.askBlocks))
	for _, block := range reading.askBlocks {
		blocks = append(blocks, QuestionBlock{ID: block.ID, CopiedFrom: block.CopiedFrom})
	}
	return blocks, nil
}

// questionBlocksFailure is the error every QuestionBlocks read answers in place of the engine's
// reading while a test holds one (FailQuestionBlocksForTest), and nil otherwise.
var questionBlocksFailure atomic.Pointer[error]

// FailQuestionBlocksForTest makes every QuestionBlocks read answer err, as a read the Markdown
// engine fails answers its error, until restore is called. A test gives it an engine error, such
// as mdengine.ErrCPULimit, to drive that failure through a reader of question blocks to the caller
// that answers it. It changes what every reader of the process reads, so the test that calls it
// runs alone.
func FailQuestionBlocksForTest(err error) (restore func()) {
	previous := questionBlocksFailure.Swap(&err)
	return func() { questionBlocksFailure.Store(previous) }
}
