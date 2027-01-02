package docs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// BlockEdit is one top-level block of a document and the Markdown that replaces it. An empty
// After takes the block out.
type BlockEdit struct {
	Block string
	After string
}

// BlockRewrite is the text that makes block edits in the document itself: the whole document
// after them, the token of the document they were read on, each edited block in document order,
// the ids of the document's top-level blocks as they were read, the number of top-level blocks no
// edit names, and each run of adjacent edited blocks, in document order. IDs names, by the index of
// a top-level block of Markdown, the id of the edited block whose edit writes that one block alone,
// in each run whose edits together write the blocks of its After.
type BlockRewrite struct {
	Markdown string
	Token    string
	Edits    []RewrittenBlock
	Order    []string
	Kept     int
	Runs     []RewrittenRun
	IDs      map[int]string
}

// RewrittenBlock is one edited block of a BlockRewrite: its id, the Markdown it held when the
// edits were read, and the Markdown that replaces it, empty where the edit takes it out.
type RewrittenBlock struct {
	Block  string
	Before string
	After  string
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

type placedEdit struct {
	at      int
	block   string
	written string
}

const besideReason = "the edits would also change the blocks beside them"

const rewriteWork = 16 << 20

const askReason = "the edits would write, change or take out an ask block: a block edit leaves the ask blocks of a document as they are, " +
	"because an ask block there opens an ask to people; ask with POST /api/v2/issues/{key}/asks instead"

// RewriteBlocks reads the live document and returns the text that makes edits of its top-level
// blocks in the document itself. It takes the edits in document order, whatever order they are
// named in. Adjacent edited blocks make one run, and each run changes its own blocks alone. It
// refuses a block the document does not hold (ErrBlockNotFound), a block inside another block, a
// block named twice, edits that would also change the blocks beside them, and edits that change
// no block.
func (s *Service) RewriteBlocks(ctx context.Context, artifactID string, edits []BlockEdit) (BlockRewrite, error) {
	read, err := s.readBlockPlaces(ctx, artifactID, edits)
	if err != nil {
		return BlockRewrite{}, err
	}
	if most := rewriteWork / max(len(read.markdown), 1); len(read.places) > most {
		return BlockRewrite{}, &ErrInvalidOp{Field: "edits", Reason: fmt.Sprintf("the edits make %d runs of blocks apart from each other, and each run renders the whole "+
			"document again: a document of %d bytes takes at most %d runs in one edit, so edit it in several parts or edit adjacent blocks together",
			len(read.places), len(read.markdown), most)}
	}
	rewrite := BlockRewrite{Token: read.token, Kept: len(read.tree.Children) - len(edits),
		Runs: make([]RewrittenRun, len(read.places))}
	for _, child := range read.tree.Children {
		rewrite.Order = append(rewrite.Order, child.ID())
	}
	for _, edit := range read.edits {
		after, err := canonicalBlocks(edit.written)
		if err != nil {
			return BlockRewrite{}, err
		}
		rewrite.Edits = append(rewrite.Edits, RewrittenBlock{Block: edit.block, Before: read.blockMarkdown(edit.at), After: after})
	}
	current := read.markdown
	for index := len(read.places) - 1; index >= 0; index-- {
		if err := ctx.Err(); err != nil {
			return BlockRewrite{}, err
		}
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
		written := RewrittenRun{Before: read.markdown[from:to], After: strings.Clone(expected[len(head) : len(expected)-len(tail)])}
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
	rewrite.IDs = map[int]string{}
	for index, place := range read.places {
		run := &rewrite.Runs[index]
		run.Written = place.first + shift
		shift += run.Blocks - (place.last - place.first + 1)
		total += run.Blocks
		kept, at := map[int]string{}, run.Written
		for offset, written := range place.written {
			blocks, err := topLevelBlocks(written)
			if err != nil {
				return BlockRewrite{}, err
			}
			if blocks == 1 {
				kept[at] = read.tree.Children[place.first+offset].ID()
			}
			at += blocks
		}
		if at == run.Written+run.Blocks {
			maps.Copy(rewrite.IDs, kept)
		}
	}
	after, asks, err := askBlocks(current)
	if err != nil {
		return BlockRewrite{}, err
	}
	_, held, err := askBlocks(read.markdown)
	if err != nil {
		return BlockRewrite{}, err
	}
	switch {
	case after != total:
		return BlockRewrite{}, &ErrInvalidOp{Field: "edits", Reason: besideReason}
	case current == read.markdown:
		return BlockRewrite{}, &ErrInvalidOp{Field: "edits", Reason: "the edits change no block: each block already holds the markdown its edit gives"}
	case !slices.Equal(asks, held):
		return BlockRewrite{}, &ErrInvalidOp{Field: "edits", Reason: askReason}
	}
	rewrite.Markdown = current
	return rewrite, nil
}

// WriteBlockRewrite writes the text of rewrite as WriteDocumentText writes a replacement, and each
// block that replaces an edited block of its type keeps that block's id (BlockRewrite.IDs), so what
// hangs on the id, as a comment, an ask or a link, stays on it.
func WriteBlockRewrite(ctx context.Context, documents API, artifactID string, rewrite BlockRewrite, actor model.Actor, precondition *model.EditPrecondition) (WrittenText, error) {
	return WriteDocumentText(context.WithValue(ctx, keptBlockIDsKey{}, rewrite.IDs), documents, artifactID, rewrite.Markdown, actor, nil, false, precondition)
}

type keptBlockIDsKey struct{}

func writtenParser(ctx context.Context) uploadParser {
	if kept, _ := ctx.Value(keptBlockIDsKey{}).(map[int]string); len(kept) != 0 {
		return pmdoc.ParseWrittenKeeping(kept)
	}
	return pmdoc.ParseWritten
}

func canonicalBlocks(markdown string) (string, error) {
	if markdown == "" {
		return "", nil
	}
	canonical, err := canonicalMarkdown(markdown)
	return strings.TrimRight(canonical, "\n"), err
}

func askBlocks(markdown string) (int, []string, error) {
	if strings.TrimSpace(markdown) == "" {
		return 0, nil, nil
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
	}
	var asks []string
	var walk func(*pmdoc.Node) error
	walk = func(node *pmdoc.Node) error {
		for _, child := range node.Children {
			if !pmdoc.TypeWaitsOnPerson(child.Type) {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			ask, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{child}})
			if err != nil {
				return fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
			}
			asks = append(asks, ask)
		}
		return nil
	}
	if err := walk(tree); err != nil {
		return 0, nil, err
	}
	slices.Sort(asks)
	return len(tree.Children), asks, nil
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
	named := make(map[string]bool, len(edits))
	for _, edit := range edits {
		at := topLevelBlock(read.tree, edit.Block)
		switch {
		case at < 0:
			return read, blockNotTopLevel(read.tree, edit.Block)
		case named[edit.Block]:
			return read, &ErrInvalidOp{Field: "edits", Reason: fmt.Sprintf("block %q is named twice: give each block one edit", edit.Block)}
		}
		named[edit.Block] = true
		read.edits = append(read.edits, placedEdit{at: at, block: edit.Block, written: BlockEditText(edit.After)})
	}
	slices.SortFunc(read.edits, func(a, b placedEdit) int { return cmp.Compare(a.at, b.at) })
	last := -1
	for _, edit := range read.edits {
		if edit.at == last+1 && len(read.places) != 0 {
			place := &read.places[len(read.places)-1]
			place.last, place.written = edit.at, append(place.written, edit.written)
		} else {
			read.places = append(read.places, rewritePlace{first: edit.at, last: edit.at, written: []string{edit.written}})
		}
		last = edit.at
	}
	return read, nil
}

// BlockEditText is the Markdown that RewriteBlocks writes for the After of an edit: its line
// feeds made one kind and the space around it taken off.
func BlockEditText(after string) string {
	return strings.TrimSpace(pmdoc.LineFeeds(after))
}

func blockNotTopLevel(tree *pmdoc.Node, block string) error {
	path, err := pmdoc.BlockPathOf(tree, block)
	if err != nil || len(path.Path) < 2 {
		return &ErrBlockNotFound{Block: block, Field: "edits"}
	}
	return &ErrInvalidOp{Field: "edits", Reason: fmt.Sprintf("block %q is inside block %q: name the top-level block that holds it", block, path.Path[0].ID)}
}

type blockRun struct {
	tree            *pmdoc.Node
	token, markdown string
	spans           map[string][2]int
	edits           []placedEdit
	places          []rewritePlace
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
	valid, err := pmdoc.ValidateDocument(tree, "RewriteBlocks")
	if err != nil {
		return read, err
	}
	if read.token, err = validToken(valid); err != nil {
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

func joinedBlocks(blocks ...string) string {
	var kept []string
	for _, block := range blocks {
		if block != "" {
			kept = append(kept, block)
		}
	}
	return strings.Join(kept, "\n\n")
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
