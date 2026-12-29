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
	read, err := s.readBlockRun(ctx, artifactID, edits)
	if err != nil {
		return found, err
	}
	tree, valid, first, last, run := read.tree, read.valid, read.first, read.last, read.run
	blockMarkdown, expected := read.blockMarkdown, read.expected
	found.Token, found.Now = read.token, read.now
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

// BlockRewrite is the text that makes block edits in the document itself: the whole document
// after them, the token of the document they were read on, the Markdown of each edited block as
// it stands, in the order of the edits, the ids of the document's top-level blocks as they were
// read, the number of top-level blocks no edit names, and each run of adjacent edited blocks, in
// document order.
type BlockRewrite struct {
	Markdown string
	Token    string
	Now      []string
	Order    []string
	Kept     int
	Runs     []RewrittenRun
}

// RewrittenRun is one run of adjacent edited blocks of a BlockRewrite: the run's Markdown before
// and after the edit, and the Markdown of the blocks beside it, empty at either end of the
// document. Written is the index of the run's first top-level block in the document after the
// edit, and Blocks the number of top-level blocks the run's After makes.
type RewrittenRun struct {
	Before   string
	After    string
	Previous string
	Next     string
	Written  int
	Blocks   int
}

type rewritePlace struct {
	first, last int
	written     []string
}

// RewriteBlocks reads the live document and returns the text that makes edits of its top-level
// blocks, named in document order, in the document itself. Adjacent edited blocks make one run,
// and each run changes its own blocks alone. It refuses blocks that are not top-level or not in
// document order, and edits that would also change the blocks beside them.
func (s *Service) RewriteBlocks(ctx context.Context, artifactID string, edits []BlockEdit) (BlockRewrite, error) {
	read, err := s.readBlockPlaces(ctx, artifactID, edits)
	if err != nil {
		return BlockRewrite{}, err
	}
	rewrite := BlockRewrite{Token: read.token, Now: read.now, Kept: len(read.tree.Children) - len(edits),
		Runs: make([]RewrittenRun, len(read.places))}
	for _, child := range read.tree.Children {
		rewrite.Order = append(rewrite.Order, child.ID())
	}
	current := read.markdown
	for index := len(read.places) - 1; index >= 0; index-- {
		place := read.places[index]
		from, to := read.spans[read.tree.Children[place.first].ID()][0], read.spans[read.tree.Children[place.last].ID()][1]
		head, tail, run := current[:from], current[to:], joinedBlocks(place.written...)
		if run == "" {
			head, tail = strings.TrimRight(head, "\n"), strings.TrimLeft(tail, "\n")
			if head != "" && tail != "" {
				head += "\n\n"
			}
		}
		expected, err := canonicalMarkdown(head + run + tail)
		if err != nil {
			return BlockRewrite{}, err
		}
		if !strings.HasPrefix(expected, head) || !strings.HasSuffix(expected, tail) || len(expected) < len(head)+len(tail) {
			return BlockRewrite{}, &ErrInvalidOp{Field: "edits", Reason: besideReason}
		}
		written := RewrittenRun{Before: read.markdown[from:to], After: expected[len(head) : len(expected)-len(tail)]}
		if place.first > 0 {
			written.Previous = read.blockMarkdown(place.first - 1)
		}
		if place.last < len(read.tree.Children)-1 {
			written.Next = read.blockMarkdown(place.last + 1)
		}
		if written.Blocks, err = topLevelBlocks(written.After); err != nil {
			return BlockRewrite{}, err
		}
		rewrite.Runs[index], current = written, expected
	}
	total, shift := rewrite.Kept, 0
	for index, place := range read.places {
		rewrite.Runs[index].Written = place.first + shift
		shift += rewrite.Runs[index].Blocks - (place.last - place.first + 1)
		total += rewrite.Runs[index].Blocks
	}
	after, err := topLevelBlocks(current)
	if err != nil {
		return BlockRewrite{}, err
	}
	if after != total {
		return BlockRewrite{}, &ErrInvalidOp{Field: "edits", Reason: besideReason}
	}
	rewrite.Markdown = current
	return rewrite, nil
}

func topLevelBlocks(markdown string) (int, error) {
	if strings.TrimSpace(markdown) == "" {
		return 0, nil
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
	}
	return len(tree.Children), nil
}

func (s *Service) readBlockPlaces(ctx context.Context, artifactID string, edits []BlockEdit) (blockRun, error) {
	read, err := s.readDocumentBlocks(ctx, artifactID, edits)
	if err != nil {
		return read, err
	}
	last := -1
	for _, edit := range edits {
		at := topLevelBlock(read.tree, edit.Block)
		switch {
		case at < 0:
			return read, &ErrInvalidOp{Field: "edits", Reason: fmt.Sprintf("block %q is not a top-level block of the document", edit.Block)}
		case at <= last:
			return read, &ErrInvalidOp{Field: "edits", Reason: "the edited blocks must be in document order"}
		}
		written := strings.TrimSpace(pmdoc.LineFeeds(edit.After))
		if at == last+1 && len(read.places) != 0 {
			place := &read.places[len(read.places)-1]
			place.last, place.written = at, append(place.written, written)
		} else {
			read.places = append(read.places, rewritePlace{first: at, last: at, written: []string{written}})
		}
		last = at
		read.now = append(read.now, read.blockMarkdown(at))
	}
	return read, nil
}

type blockRun struct {
	tree                      *pmdoc.Node
	valid                     pmdoc.ValidDocument
	token, markdown           string
	spans                     map[string][2]int
	first, last, from, to     int
	head, tail, run, expected string
	now                       []string
	places                    []rewritePlace
}

func (r blockRun) blockMarkdown(index int) string {
	span := r.spans[r.tree.Children[index].ID()]
	return r.markdown[span[0]:span[1]]
}

func (s *Service) readDocumentBlocks(ctx context.Context, artifactID string, edits []BlockEdit) (blockRun, error) {
	var read blockRun
	if len(edits) == 0 {
		return read, &ErrInvalidOp{Field: "edits", Reason: "name at least one block"}
	}
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return read, err
	}
	if tree == nil {
		return read, &ErrInvalidOp{Field: "edits", Reason: "the document has no live content"}
	}
	read.tree = tree
	if read.valid, err = pmdoc.ValidateDocument(tree, "SuggestBlocks"); err != nil {
		return read, err
	}
	if read.token, err = validToken(read.valid); err != nil {
		return read, err
	}
	markdown, offsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		return read, err
	}
	read.markdown, read.spans = markdown, make(map[string][2]int, len(offsets))
	for _, offset := range offsets {
		read.spans[offset.ID] = [2]int{offset.From, offset.To}
	}
	return read, nil
}

func (s *Service) readBlockRun(ctx context.Context, artifactID string, edits []BlockEdit) (blockRun, error) {
	read, err := s.readDocumentBlocks(ctx, artifactID, edits)
	if err != nil {
		return read, err
	}
	read.first = -1
	written := make([]string, 0, len(edits))
	for index, edit := range edits {
		at := topLevelBlock(read.tree, edit.Block)
		switch {
		case at < 0:
			return read, &ErrInvalidOp{Field: "edits", Reason: fmt.Sprintf("block %q is not a top-level block of the document", edit.Block)}
		case index == 0:
			read.first = at
		case at != read.first+index:
			return read, &ErrInvalidOp{Field: "edits", Reason: "the edited blocks must be adjacent and in document order"}
		}
		read.now = append(read.now, read.blockMarkdown(at))
		written = append(written, strings.TrimSpace(pmdoc.LineFeeds(edit.After)))
	}
	read.last = read.first + len(edits) - 1
	read.from, read.to = read.spans[edits[0].Block][0], read.spans[edits[len(edits)-1].Block][1]
	read.head, read.tail = read.markdown[:read.from], read.markdown[read.to:]
	read.run = joinedBlocks(written...)
	if read.run == "" {
		read.head, read.tail = strings.TrimRight(read.head, "\n"), strings.TrimLeft(read.tail, "\n")
		if read.head != "" && read.tail != "" {
			read.head += "\n\n"
		}
	}
	if read.expected, err = canonicalMarkdown(read.head + read.run + read.tail); err != nil {
		return read, err
	}
	if !strings.HasPrefix(read.expected, read.head) || !strings.HasSuffix(read.expected, read.tail) || len(read.expected) < len(read.head)+len(read.tail) {
		return read, &ErrInvalidOp{Field: "edits", Reason: besideReason}
	}
	return read, nil
}

const besideReason = "the edits would also change the blocks beside them"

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
