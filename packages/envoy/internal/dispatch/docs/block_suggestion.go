package docs

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// BlockEdit is one top-level block of a document that a suggestion changes: the block, its
// Markdown as the caller read it, and its Markdown after. An empty After takes the block out.
type BlockEdit struct {
	Block  string
	Before string
	After  string
}

// BlockSuggestion is the one suggestion that makes a run of block edits: its quote and the
// occurrence of that quote, its replacement, the document's token, and the Markdown that each
// edited block holds now, in the order of the edits.
type BlockSuggestion struct {
	Quote       string
	Occurrence  *int
	ReplaceWith string
	Token       string
	Now         []string
}

type blockSuggestionTry struct {
	first, last int
	with        string
}

// SuggestBlocks reads the live document and turns edits of adjacent top-level blocks, in
// document order, into the suggestion that makes them. The suggestion may quote a block beside
// the run and give it back unchanged, where a quote of the run alone cannot make the change. It
// refuses blocks that are not adjacent or not top-level, and edits that no suggestion makes
// exactly: once accepted, the suggestion leaves the document as it is now with each edited
// block replaced by its After, and every other block as it is.
func (s *Service) SuggestBlocks(ctx context.Context, artifactID string, edits []BlockEdit) (BlockSuggestion, error) {
	var found BlockSuggestion
	if len(edits) == 0 {
		return found, &ErrInvalidOp{Field: "edits", Reason: "name at least one block"}
	}
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return found, err
	}
	if tree == nil {
		return found, &ErrInvalidOp{Field: "edits", Reason: "the document has no live content"}
	}
	valid, err := pmdoc.ValidateDocument(tree, "SuggestBlocks")
	if err != nil {
		return found, err
	}
	if found.Token, err = validToken(valid); err != nil {
		return found, err
	}
	markdown, offsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		return found, err
	}
	spans := make(map[string][2]int, len(offsets))
	for _, offset := range offsets {
		spans[offset.ID] = [2]int{offset.From, offset.To}
	}
	blockMarkdown := func(index int) string {
		span := spans[tree.Children[index].ID()]
		return markdown[span[0]:span[1]]
	}
	first := -1
	written := make([]string, 0, len(edits))
	for index, edit := range edits {
		at := topLevelBlock(tree, edit.Block)
		switch {
		case at < 0:
			return found, &ErrInvalidOp{Field: "edits", Reason: fmt.Sprintf("block %q is not a top-level block of the document", edit.Block)}
		case index == 0:
			first = at
		case at != first+index:
			return found, &ErrInvalidOp{Field: "edits", Reason: "the edited blocks must be adjacent and in document order"}
		}
		found.Now = append(found.Now, blockMarkdown(at))
		written = append(written, strings.TrimSpace(pmdoc.LineFeeds(edit.After)))
	}
	last := first + len(edits) - 1
	from, to := spans[edits[0].Block][0], spans[edits[len(edits)-1].Block][1]
	head, tail := markdown[:from], markdown[to:]
	run := joinedBlocks(written...)
	if run == "" {
		head, tail = strings.TrimRight(head, "\n"), strings.TrimLeft(tail, "\n")
		if head != "" && tail != "" {
			head += "\n\n"
		}
	}
	expected, err := canonicalMarkdown(head + run + tail)
	if err != nil {
		return found, err
	}
	if !strings.HasPrefix(expected, head) || !strings.HasSuffix(expected, tail) || len(expected) < len(head)+len(tail) {
		return found, &ErrInvalidOp{Field: "edits", Reason: "the edits would also change the blocks beside them"}
	}
	var tries []blockSuggestionTry
	if inner, ok := innerReplacement(tree.Children[first].Type, run); ok && first == last {
		tries = append(tries, blockSuggestionTry{first, last, inner})
	}
	if run != "" {
		tries = append(tries, blockSuggestionTry{first, last, run})
	}
	if first > 0 {
		tries = append(tries, blockSuggestionTry{first - 1, last, joinedBlocks(blockMarkdown(first-1), run)})
	}
	if last < len(tree.Children)-1 {
		tries = append(tries, blockSuggestionTry{first, last + 1, joinedBlocks(run, blockMarkdown(last+1))})
	}
	if first > 0 && last < len(tree.Children)-1 {
		tries = append(tries, blockSuggestionTry{first - 1, last + 1, joinedBlocks(blockMarkdown(first-1), run, blockMarkdown(last+1))})
	}
	finder := valid.QuoteFinder()
	for _, try := range tries {
		quote, covered, ok := pmdoc.BlocksQuote(tree, try.first, try.last)
		if !ok {
			continue
		}
		occurrence, matches, held := finder.OccurrenceOf(quote, covered)
		if !held {
			continue
		}
		var named *int
		if matches > 1 {
			named = &occurrence
		}
		match, err := pmdoc.FindQuote(tree, quote, named, nil)
		if err != nil || match != covered {
			continue
		}
		next, err := acceptedSuggestionTree(valid, match, "", try.with)
		if err != nil {
			continue
		}
		if accepted, err := renderTree(next); err != nil || accepted != expected {
			continue
		}
		found.Quote, found.Occurrence, found.ReplaceWith = quote, named, try.with
		return found, nil
	}
	return found, &ErrInvalidOp{Field: "edits", Reason: "no suggestion makes exactly these block changes"}
}

func joinedBlocks(blocks ...string) string {
	var kept []string
	for _, block := range blocks {
		if block != "" {
			kept = append(kept, block)
		}
	}
	return strings.Join(kept, "\n\n")
}

func innerReplacement(blockType, after string) (string, bool) {
	lines := strings.Split(after, "\n")
	switch blockType {
	case "blockquote":
		for index, line := range lines {
			if !strings.HasPrefix(line, ">") {
				return "", false
			}
			lines[index] = strings.TrimPrefix(strings.TrimPrefix(line, ">"), " ")
		}
		return strings.Join(lines, "\n"), true
	case "code_block":
		if len(lines) < 2 || !strings.HasPrefix(lines[0], "```") || strings.TrimSpace(lines[len(lines)-1]) != "```" {
			return "", false
		}
		return strings.Join(lines[1:len(lines)-1], "\n"), true
	}
	return "", false
}

func topLevelBlock(tree *pmdoc.Node, id string) int {
	for index, child := range tree.Children {
		if child.ID() == id {
			return index
		}
	}
	return -1
}

func canonicalMarkdown(markdown string) (string, error) {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
	}
	return renderTree(tree)
}
