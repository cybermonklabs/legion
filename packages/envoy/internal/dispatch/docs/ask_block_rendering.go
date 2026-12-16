package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// AskTextRendering is renderer-written text with the grammar it reads in. Formula says whether
// the text holds a formula of its own, and a text that does is written in the math grammar; a
// build that creates math writes every text in that grammar, so the grammar alone does not say so.
type AskTextRendering struct {
	Markdown string
	Read     pmdoc.RenderingRead
	Formula  bool
}

type AskOptionRendering struct {
	Option      model.AskOption
	Label       AskTextRendering
	Description AskTextRendering
}

// AskBlockRendering is an ask block's question and options as its document renders them.
// QuestionText is the question as the ask's row stores it, the flat text of the block's
// paragraphs, which a reader compares with its row before it draws Question.
type AskBlockRendering struct {
	QuestionText string
	Question     AskTextRendering
	Options      []AskOptionRendering
}

// AskBlockRenderings reads the question and the options of each named ask block of a stored
// version, keyed by block id. A block the version does not hold, or that settlement cannot read,
// has no entry, and neither does any block of a version that does not parse: each is a state of
// the document, whose reader keeps the ask row's texts.
func AskBlockRenderings(markdown string, blockIDs []string, stamp *int) map[string]AskBlockRendering {
	tree, err := pmdoc.ParseStoredRendering(markdown, stamp)
	if err != nil {
		return map[string]AskBlockRendering{}
	}
	return askBlockRenderings(tree, blockIDs)
}

// ErrAskBlocksNotRead is AskRenderings' answer where it did not read the document for a reason
// that is no state of the document and no failure of its store or room: a fold of the stored
// history that failed on its own (errFoldFault), among others. It names no block, as a state of the
// document does, but a reader that draws the asks' rows for it has drawn them where the document
// might have answered, so its answer stands for this read alone.
var ErrAskBlocksNotRead = errors.New("the document's ask blocks were not read")

// AskRenderings is AskBlockRenderings over the document's current reading, read once for every
// block. A reading keeps its tree only where the document holds an ask. A failure to read the
// document fails it where a store or a room could not serve the document
// (ErrServiceUnavailable) or the request has gone away. A stored history that does not load, a
// tree this build's schema refuses and an element only a newer build knows are states of the
// document, as a block settlement cannot read is, and give no block and no error even where a
// failed room carries them. Any other failure, a fold of the stored history that failed on its own
// (errFoldFault) among them, is logged with the document's id and answered ErrAskBlocksNotRead,
// unless it left the transaction the read joined unable to run another statement
// (transactionAborted). A read joined to a write's transaction runs the document owner's lock on
// it (joinRead), whose failure comes back as the store's own error, and a write that drew the
// rows past it would fail at its next statement under the transaction's abort instead; so that
// failure is the store's, ErrServiceUnavailable, and logged, since a 503 reaches no server log.
func (s *Service) AskRenderings(ctx context.Context, artifactID string, blockIDs []string) (map[string]AskBlockRendering, error) {
	read, tree, err := s.readDocumentForAsks(ctx, artifactID)
	switch {
	case err == nil:
	case errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrDocOutsideSchema) || errors.Is(err, ErrDocNewerContent):
		return map[string]AskBlockRendering{}, nil
	case ctx.Err() != nil || errors.Is(err, ErrServiceUnavailable) && !errors.Is(err, errFoldFault):
		return nil, err
	case transactionAborted(ctx):
		s.log().Warn("dispatch: a read of a document's asks failed the transaction it joined",
			"artifact", artifactID, "error", LoggedError(err))
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	default:
		s.log().Warn("dispatch: read a document's asks from their rows: the document read failed",
			"artifact", artifactID, "error", LoggedError(err))
		return nil, fmt.Errorf("%w: %w", ErrAskBlocksNotRead, err)
	}
	if tree == nil && read != nil {
		tree = read.tree
	}
	return askBlockRenderings(tree, blockIDs), nil
}

// transactionAborted reports whether ctx joins a transaction that can run no further statement:
// one a failed statement aborted, or whose connection has closed. At a cut it answers no: a cut's
// transaction (store.cutTx) refuses Conn, and no write, whose failed statement this asks about,
// runs at a cut.
func transactionAborted(ctx context.Context) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return false
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return false
	}
	conn := tx.Conn()
	return conn.IsClosed() || conn.PgConn().TxStatus() == 'E'
}

// askBlockRenderings leaves out each block it cannot read whole: a missing block, one
// settlement cannot parse, every block of a document holding a duplicate ask id, and a block
// whose question or an option of which does not render.
func askBlockRenderings(tree *pmdoc.Node, blockIDs []string) map[string]AskBlockRendering {
	renderings := make(map[string]AskBlockRendering, len(blockIDs))
	if tree == nil {
		return renderings
	}
	blocks, invalid, err := collectAskBlocksForSettlement(tree)
	if err != nil {
		return renderings
	}
	for _, blockID := range blockIDs {
		block, _, err := editableAskBlock(blocks, invalid, blockID)
		if err != nil {
			continue
		}
		question, err := questionRendering(block)
		if err != nil {
			continue
		}
		if options, err := blockOptionRenderings(block); err == nil {
			renderings[blockID] = AskBlockRendering{QuestionText: block.question, Question: question, Options: options}
		}
	}
	return renderings
}

func questionRendering(block askBlock) (AskTextRendering, error) {
	markdown, math, err := questionMarkdownOf(block.node)
	if err != nil {
		return AskTextRendering{}, err
	}
	return AskTextRendering{
		Markdown: markdown,
		Read:     pmdoc.RenderingRead{Rendered: true, Math: math},
		Formula:  pmdoc.HoldsFormula(questionDocument(block.node)),
	}, nil
}

// Matching is the renderings of this block a read of an ask's row draws: the question's where the
// block's question is question, and the options' where the block's options are options, each
// label and description beside the row's, and else the zero rendering and nil, since the row
// follows the document only when settlement writes it. Both sides are flat text, the row's as
// settlement stored it and the block's as settlement reads it (askBlock.question,
// splitOptionText), so they compare in one grammar.
func (block AskBlockRendering) Matching(question string, options []model.AskOption) (AskTextRendering, []AskOptionRendering) {
	var matched AskTextRendering
	if block.QuestionText == question {
		matched = block.Question
	}
	if !block.holdsOptions(options) {
		return matched, nil
	}
	return matched, block.Options
}

// holds reports whether this rendering of the block holds previous's wording: its question and
// its options.
func (block AskBlockRendering) holds(previous model.AskEditPrevious) bool {
	return block.QuestionText == previous.Question && block.holdsOptions(previous.Options)
}

func (block AskBlockRendering) holdsOptions(options []model.AskOption) bool {
	return slices.EqualFunc(block.Options, options, func(native AskOptionRendering, option model.AskOption) bool {
		return native.Option.Label == option.Label && native.Option.Description == option.Description
	})
}

// EditSources is the native source of each text of previous, the wording a block ask's edit
// replaced, that this rendering of the block holds with a formula (model.AskEditSources), read as
// a read of the ask draws them (Matching). It is nil where no text keeps one.
func (block AskBlockRendering) EditSources(previous model.AskEditPrevious) *model.AskEditSources {
	question, options := block.Matching(previous.Question, previous.Options)
	sources := model.AskEditSources{}
	if question.Formula {
		sources.Question = question.source()
	}
	kept := make([]model.AskOptionSources, len(options))
	for index, option := range options {
		if option.Label.Formula {
			kept[index].Label = option.Label.source()
		}
		if option.Description.Formula {
			kept[index].Description = option.Description.source()
		}
		if kept[index] != (model.AskOptionSources{}) {
			sources.Options = kept
		}
	}
	if sources.Question == nil && sources.Options == nil {
		return nil
	}
	return &sources
}

func (text AskTextRendering) source() *model.AskTextSource {
	return &model.AskTextSource{Markdown: text.Markdown, Math: text.Read.Math}
}

func blockOptionRenderings(block askBlock) ([]AskOptionRendering, error) {
	var options []AskOptionRendering
	for _, list := range askBlockLists(block.node) {
		for _, item := range list.Children {
			line := item.Children[0]
			raw := pmdoc.TextContent(line)
			split := splitOptionText(raw)
			option := AskOptionRendering{Option: split.option}
			var err error
			option.Label, err = optionRangeRendering(line, rawTextOffset(raw, split.labelFrom), rawTextOffset(raw, split.labelTo))
			if err != nil {
				return nil, err
			}
			if split.option.Description != "" {
				option.Description, err = optionRangeRendering(line, rawTextOffset(raw, split.descriptionFrom), rawTextOffset(raw, split.descriptionTo))
				if err != nil {
					return nil, err
				}
			}
			options = append(options, option)
		}
	}
	return options, nil
}

func optionRangeRendering(line *pmdoc.Node, from, to int) (AskTextRendering, error) {
	var children []*pmdoc.Node
	at := 0
	for _, node := range line.Children {
		plain := pmdoc.TextContent(node)
		end := at + len(plain)
		switch {
		case at >= from && end <= to:
			children = append(children, node)
		case end > from && at < to:
			left, right := max(0, from-at), min(len(plain), to-at)
			// A boundary inside a native atom is a cut of its plain projection, not a new formula.
			children = append(children, &pmdoc.Node{Type: "text", Text: pmdoc.LineFeeds(plain[left:right]), Marks: node.Marks})
		}
		at = end
	}
	text := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: children}}}
	markdown, math, err := renderTreeWritingMath(text)
	if err != nil {
		return AskTextRendering{}, err
	}
	return AskTextRendering{
		Markdown: strings.TrimRight(markdown, "\n"),
		Read:     pmdoc.RenderingRead{Rendered: true, Math: math},
		Formula:  pmdoc.HoldsFormula(text),
	}, nil
}
