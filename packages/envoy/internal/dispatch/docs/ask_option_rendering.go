package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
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

// AskRenderings is AskBlockRenderings over the document's current reading, read once for every
// block. A reading keeps its tree only where the document holds an ask. Only a failure to read
// the document is an error.
func (s *Service) AskRenderings(ctx context.Context, artifactID string, blockIDs []string) (map[string]AskBlockRendering, error) {
	read, tree, err := s.readDocumentForAsks(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if tree == nil && read != nil {
		tree = read.tree
	}
	return askBlockRenderings(tree, blockIDs), nil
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

// editedVersionsBack bounds how many versions before the latest a settled edit reads for the
// wording it replaced (editedFromVersion).
const editedVersionsBack = 8

// editedFromVersion is the block blockID as the newest of the versions before the version latest
// renders it where that version holds previous, the wording a settled edit of its ask replaced:
// a route that edits a document (the edits route) writes its version before the settlement that
// reconciles the ask, so the latest version can hold the new wording already. It reads at most
// editedVersionsBack versions; none holding the wording, or one that does not parse, gives none.
func editedFromVersion(ctx context.Context, tx pgx.Tx, artifactID string, latest int, blockID string, previous model.AskEditPrevious) (AskBlockRendering, bool, error) {
	rows, err := tx.Query(ctx, `
		select markdown, renderer_version from artifact_versions
		where artifact_id = $1 and number < $2
		order by number desc limit $3`, artifactID, latest, editedVersionsBack)
	if err != nil {
		return AskBlockRendering{}, false, fmt.Errorf("read the versions an ask edit replaced: %w", err)
	}
	type version struct {
		markdown string
		stamp    *int
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (version, error) {
		var read version
		err := row.Scan(&read.markdown, &read.stamp)
		return read, err
	})
	if err != nil {
		return AskBlockRendering{}, false, fmt.Errorf("read the versions an ask edit replaced: %w", err)
	}
	for _, read := range versions {
		if rendering, held := AskBlockRenderings(read.markdown, []string{blockID}, read.stamp)[blockID]; held && rendering.holds(previous) {
			return rendering, true, nil
		}
	}
	return AskBlockRendering{}, false, nil
}

// EditSources is the native source of each text of previous, the wording a block ask's edit
// replaced, that this rendering of the block holds with a formula (model.AskEditSources): the
// question's where the block's question is previous's, and each option's label and description
// where the block's options are previous's, as a read of the ask draws them (api's
// resolveNativeAsks). It is nil where no text keeps one.
func (block AskBlockRendering) EditSources(previous model.AskEditPrevious) *model.AskEditSources {
	sources := model.AskEditSources{}
	if block.QuestionText == previous.Question && block.Question.Formula {
		sources.Question = block.Question.source()
	}
	if block.holdsOptions(previous.Options) {
		options := make([]model.AskOptionSources, len(block.Options))
		for index, option := range block.Options {
			if option.Label.Formula {
				options[index].Label = option.Label.source()
			}
			if option.Description.Formula {
				options[index].Description = option.Description.source()
			}
			if options[index] != (model.AskOptionSources{}) {
				sources.Options = options
			}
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
