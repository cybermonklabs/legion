package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type batchRemoval struct {
	operation int
	parent    string
	cascaded  bool
}

type operationValidator func(*batchTree, model.EditOp) error

func removedBlockError(blockID string, removal batchRemoval) error {
	reason := fmt.Sprintf(`block %q was removed by operation %d with delete {block:%q}`, blockID, removal.operation, removal.parent)
	if removal.cascaded {
		reason = fmt.Sprintf(`block %q was removed by operation %d as a cascade of delete {block:%q}`, blockID, removal.operation, removal.parent)
	}
	return &ErrInvalidOp{Field: "block", Reason: reason + "; remove it from the atomic batch"}
}

type editBatch struct {
	tree         *pmdoc.Node
	beforeTree   *pmdoc.Node
	unchanged    []int
	operations   int
	written      []operationWrite
	removedMarks map[pmdoc.MarkRef]markRecord
	moveBlocks   map[string]bool
	backs        *blockReadBacks
	linked       bool
	kept         *pmdoc.WrittenReadBack
	distinctIDs  bool
	editor       *editorEdit
}

type operationWrite struct {
	ids []string
}

func (b editBatch) writes(candidates map[string]struct{}) []map[string]struct{} {
	if b.operations == 1 {
		return []map[string]struct{}{candidates}
	}
	written := make([]map[string]struct{}, len(b.written))
	claimed := map[string]struct{}{}
	for index, write := range b.written {
		written[index] = make(map[string]struct{}, len(write.ids))
		for _, id := range write.ids {
			if _, wanted := candidates[id]; !wanted {
				continue
			}
			written[index][id] = struct{}{}
			claimed[id] = struct{}{}
		}
	}
	for id := range candidates {
		if _, named := claimed[id]; named {
			continue
		}
		for index := range written {
			written[index][id] = struct{}{}
		}
	}
	return written
}

func (b editBatch) outcome(applied int) (EditOutcome, pmdoc.ValidDocument, error) {
	valid, err := pmdoc.ValidateDocument(b.tree, "the edit's outcome")
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	same, err := pmdoc.SameToken(b.beforeTree, b.tree)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	after, err := validToken(valid)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	return EditOutcome{
		Applied:        applied,
		Changed:        !same,
		Unchanged:      b.unchanged,
		Token:          after,
		AddedAskBlocks: addedAskBlocks(b.beforeTree, b.tree),
		reworded:       rewordedAskBlocks(b.beforeTree, b.tree),
	}, valid, nil
}

func (b editBatch) storedRefusal(ops []model.EditOp, written pmdoc.ValidDocument, verdict pmdoc.StoredVerdict) error {
	index := b.operationWriting(written, verdict.Block)
	if index < 0 {
		return &ErrInvalidOp{Field: "ops", Reason: verdict.Refusal.Error()}
	}
	return stampOperation(index, &ErrInvalidOp{Field: writtenField(ops[index]), Reason: verdict.Refusal.Error()})
}

func (b editBatch) operationWriting(written pmdoc.ValidDocument, blockID string) int {
	if b.operations == 1 {
		return 0
	}
	if blockID == "" {
		return -1
	}
	ids, err := written.BlockDescendantIDs(blockID)
	if err != nil {
		return -1
	}
	inside := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		inside[id] = struct{}{}
	}
	for index, write := range b.written {
		for _, id := range write.ids {
			if _, held := inside[id]; held {
				return index
			}
		}
	}
	return -1
}

func writtenField(op model.EditOp) string {
	switch {
	case op.Op == "replace":
		return "with"
	case op.Op == "insert":
		return "markdown"
	case op.Op == "retype":
		return "type"
	case op.Op == "delete" && op.Block == "":
		return "find"
	}
	return "block"
}

const editReadBackBound = 2000

func (b editBatch) readBack(written *pmdoc.Node, markdown string, offsets []pmdoc.BlockOffset) string {
	return boundedReadBack(b.readBackEntries(written, markdown, offsets))
}

func (b editBatch) readBackEntries(written *pmdoc.Node, markdown string, offsets []pmdoc.BlockOffset) []readBackEntry {
	was, now, previous := b.changedStretch(written)
	before, after := documentBlockNodes(was), documentBlockNodes(now)
	held := make(map[string]*pmdoc.Node, len(before))
	for _, block := range before {
		held[block.id] = block.node
	}
	standing := make(map[string]struct{}, len(after))
	for _, block := range after {
		standing[block.id] = struct{}{}
	}
	spans := make(map[string]pmdoc.BlockOffset, len(after))
	for _, offset := range offsets {
		if _, stands := standing[offset.ID]; !stands {
			continue
		}
		if _, found := spans[offset.ID]; !found {
			spans[offset.ID] = offset
		}
	}
	var arrived map[string]struct{}
	for _, block := range after {
		if _, kept := held[block.id]; !kept {
			if arrived == nil {
				arrived = map[string]struct{}{}
			}
			arrived[block.id] = struct{}{}
		}
	}
	wasNested := nestedBlockParents(was, arrived)
	first, gone := goneDocumentBlocks(before, standing, now)
	moved := movedDocumentBlocks(before, after, b.moveBlocks)
	within := movesBelowTheRoot(was, now, b.moveBlocks)
	entries := make([]readBackEntry, 0, len(after)+len(first))
	entries = append(entries, first...)
	for _, block := range after {
		prior, kept := held[block.id]
		parent, nested := wasNested[block.id]
		changed := !kept || !block.node.Equal(prior)
		if !kept && nested {
			earlier := lastChildWithID(parent, block.id)
			changed = earlier == nil || !block.node.Equal(earlier)
		}
		switch {
		case !changed && (nested || moved[block.id]):
			if previous == "" {
				entries = append(entries, block.named("moved to the start of the document"))
				break
			}
			entries = append(entries, block.named("moved after "+previous))
		case changed:
			text := strings.TrimRight(markdown[spans[block.id].From:spans[block.id].To], "\n")
			if strings.TrimSpace(text) != "" {
				entries = append(entries, readBackEntry{text: text, of: block.id})
				break
			}
			if kept || nested {
				entries = append(entries, block.named("emptied"))
				break
			}
			entries = append(entries, block.named("empty"))
		}
		entries = append(entries, gone[block.id]...)
		entries = append(entries, within[block.id]...)
		previous = block.id
	}
	return entries
}

func (b editBatch) changedStretch(written *pmdoc.Node) (before, after []*pmdoc.Node, previous string) {
	if b.beforeTree != nil {
		before = b.beforeTree.Children
	}
	if written != nil {
		after = written.Children
	}
	if !b.distinctIDs {
		return before, after, ""
	}
	first, end := pmdoc.ChangedBlocks(before, after)
	for named := len(b.moveBlocks) == 0; !named && end < len(after); end++ {
		named = after[end].ID() != ""
	}
	for index := first - 1; index >= 0 && previous == ""; index-- {
		previous = after[index].ID()
	}
	return before[first : len(before)-len(after)+end], after[first:end], previous
}

func nestedBlockParents(blocks []*pmdoc.Node, wanted map[string]struct{}) map[string]*pmdoc.Node {
	if len(wanted) == 0 {
		return nil
	}
	parents := make(map[string]*pmdoc.Node, len(wanted))
	var walk func(parent *pmdoc.Node)
	walk = func(parent *pmdoc.Node) {
		for _, child := range parent.Children {
			id := child.ID()
			if _, asked := wanted[id]; asked {
				parents[id] = parent
			}
			walk(child)
		}
	}
	for _, block := range blocks {
		walk(block)
	}
	return parents
}

func lastChildWithID(parent *pmdoc.Node, id string) *pmdoc.Node {
	var found *pmdoc.Node
	for _, child := range parent.Children {
		if child.ID() == id {
			found = child
		}
	}
	return found
}

func movesBelowTheRoot(before, written []*pmdoc.Node, moveBlocks map[string]bool) map[string][]readBackEntry {
	if len(moveBlocks) == 0 {
		return nil
	}
	wanted := make(map[string]struct{}, len(moveBlocks))
	for id := range moveBlocks {
		wanted[id] = struct{}{}
	}
	was := nestedBlockParents(before, wanted)
	if len(was) == 0 {
		return nil
	}
	lines := map[string][]readBackEntry{}
	var walk func(top, holder *pmdoc.Node)
	walk = func(top, holder *pmdoc.Node) {
		for _, child := range holder.Children {
			id := child.ID()
			if earlier, nested := was[id]; nested && moveBlocks[id] && holder.ID() != "" && earlier.ID() != holder.ID() {
				lines[top.ID()] = append(lines[top.ID()], documentBlock{id: id, node: child}.named("moved into "+holder.Type+" "+holder.ID()))
			}
			walk(top, child)
		}
	}
	for _, top := range written {
		walk(top, top)
	}
	return lines
}

type documentBlock struct {
	id   string
	node *pmdoc.Node
}

func (b documentBlock) named(did string) readBackEntry {
	return readBackEntry{text: b.id + " " + b.node.Type + ": " + did}
}

type readBackEntry struct {
	text string
	of   string
}

func (e readBackEntry) named() bool { return e.of == "" }

func documentBlockNodes(blocks []*pmdoc.Node) []documentBlock {
	named := make([]documentBlock, 0, len(blocks))
	for _, block := range blocks {
		if id := block.ID(); id != "" {
			named = append(named, documentBlock{id: id, node: block})
		}
	}
	return named
}

func goneDocumentBlocks(before []documentBlock, standing map[string]struct{}, written []*pmdoc.Node) (first []readBackEntry, after map[string][]readBackEntry) {
	after = map[string][]readBackEntry{}
	var gone map[string]struct{}
	for _, block := range before {
		if _, stands := standing[block.id]; !stands {
			if gone == nil {
				gone = map[string]struct{}{}
			}
			gone[block.id] = struct{}{}
		}
	}
	nested := nestedBlockParents(written, gone)
	anchor := ""
	for _, block := range before {
		if _, stands := standing[block.id]; stands {
			anchor = block.id
			continue
		}
		entry := block.named("removed")
		if parent, held := nested[block.id]; held {
			entry = block.named("moved into " + parent.Type + " " + parent.ID())
		}
		if anchor == "" {
			first = append(first, entry)
			continue
		}
		after[anchor] = append(after[anchor], entry)
	}
	return first, after
}

func movedDocumentBlocks(before, after []documentBlock, moveBlocks map[string]bool) map[string]bool {
	order := make(map[string]int, len(before))
	for index, block := range before {
		order[block.id] = index
	}
	places := make([]int, 0, len(after))
	ids := make([]string, 0, len(after))
	moved := map[string]bool{}
	for index, block := range after {
		place, kept := order[block.id]
		if !kept {
			continue
		}
		if moveBlocks[block.id] {
			previous, previousBefore := "", ""
			if index > 0 {
				previous = after[index-1].id
			}
			if place > 0 {
				previousBefore = before[place-1].id
			}
			moved[block.id] = previous != previousBefore
			continue
		}
		places = append(places, place)
		ids = append(ids, block.id)
	}
	stayed := longestRunInOrder(places)
	for position, id := range ids {
		if !stayed[position] {
			moved[id] = true
		}
	}
	return moved
}

func longestRunInOrder(places []int) map[int]bool {
	var tails, back []int
	for position, place := range places {
		back = append(back, -1)
		length := sort.Search(len(tails), func(index int) bool { return places[tails[index]] >= place })
		if length > 0 {
			back[position] = tails[length-1]
		}
		if length == len(tails) {
			tails = append(tails, position)
			continue
		}
		tails[length] = position
	}
	run := make(map[int]bool, len(tails))
	if len(tails) == 0 {
		return run
	}
	for position := tails[len(tails)-1]; position >= 0; position = back[position] {
		run[position] = true
	}
	return run
}

func boundedReadBack(entries []readBackEntry) string {
	size, length, characters, blocks := 0, 0, 0, 0
	for index, entry := range entries {
		if index > 0 {
			size += 2
			length += 2
		}
		count := utf8.RuneCountInString(entry.text)
		size += len(entry.text)
		length += count
		if !entry.named() {
			blocks++
			characters += count
		}
	}
	lines := len(entries) - blocks
	if length <= editReadBackBound {
		var out strings.Builder
		out.Grow(size)
		for index, entry := range entries {
			if index > 0 {
				out.WriteString("\n\n")
			}
			out.WriteString(entry.text)
		}
		return out.String()
	}
	budget := editReadBackBound - 2 - utf8.RuneCountInString(ReadBackCutLine(characters, blocks, lines))
	kept, used := make([]string, 0, len(entries)+1), 0
	for index, entry := range entries {
		separator := 0
		if index > 0 {
			separator = 2
		}
		count := utf8.RuneCountInString(entry.text)
		if used+separator+count <= budget {
			kept = append(kept, entry.text)
			used += separator + count
			if entry.named() {
				lines--
			} else {
				blocks--
				characters -= count
			}
			continue
		}
		if room := budget - used - separator; room > 0 && !entry.named() {
			kept = append(kept, text.HeadRunes(entry.text, room))
			characters -= room
		}
		break
	}
	return strings.Join(append(kept, ReadBackCutLine(characters, blocks, lines)), "\n\n")
}

func ReadBackCutLine(characters, blocks, lines int) string {
	opening := fmt.Sprintf("the read-back shows at most %d characters; ", editReadBackBound)
	named := fmt.Sprintf("%d %s naming blocks the edit removed, left empty or moved %s not shown", lines, plural(lines, "line"), agree(lines, "is", "are"))
	if blocks == 0 {
		return opening + named + " here"
	}
	markdown := fmt.Sprintf(
		"%d %s of %d %s %s not shown here, and the document holds %s",
		characters, plural(characters, "character"), blocks, plural(blocks, "block"), agree(characters, "is", "are"), agree(characters, "it", "them"),
	)
	if lines == 0 {
		return opening + markdown
	}
	return opening + markdown + "; " + named + " either"
}

func plural(count int, noun string) string {
	if count == 1 {
		return noun
	}
	return noun + "s"
}

func agree(count int, one, other string) string {
	if count == 1 {
		return one
	}
	return other
}

type batchTree struct {
	node             *pmdoc.Node
	prior            pmdoc.ValidDocument
	valid            pmdoc.ValidDocument
	err              error
	done             bool
	quotes           *pmdoc.QuoteFinder
	footnotes        []string
	deferredReadBack string
	wrote            map[string]struct{}
	asRead           *pmdoc.Node
	rendered         *pmdoc.RenderedDocument
	distinctIDs      bool
	codec            doctext.Codec
	editor           *editorEdit
	change           int
}

func newBatchTree(node *pmdoc.Node) *batchTree {
	return &batchTree{node: node}
}

func (t *batchTree) answeredBy(codec doctext.Codec) *batchTree {
	t.codec = codec
	return t
}

func (t *batchTree) footnoteLabels(markdown string) []string {
	if !strings.Contains(markdown, "[^") {
		return nil
	}
	labels := pmdoc.FootnoteDefinitionLabels(t.node)
	for _, label := range t.footnotes {
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return labels
}

func (t *batchTree) inlineFootnoteLabels(markdown string, r pmdoc.Range, spelled pmdoc.Spelling) []string {
	labels := t.footnoteLabels(markdown)
	if len(labels) == 0 {
		return nil
	}
	anchors, spans := t.valid.MarksCovering(r)
	for _, mark := range slices.Concat(anchors, t.valid.WithoutWholeLinkWrittenAsItsText(pmdoc.WithoutQuotedMarkup(spans, spelled), r)) {
		if mark.Type == "inlineCode" {
			return nil
		}
	}
	return labels
}

func replacementTargetsCode(tree *batchTree, op model.EditOp) bool {
	_, at, _, _, err := findEditQuote(tree, op)
	return err == nil && at.Node.Type == "code_block"
}

func appendFootnoteLabels(labels, more []string) []string {
	for _, label := range more {
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return labels
}

func (t *batchTree) refuseMisreadWrite(field string, out, fragment *pmdoc.Node, kept *pmdoc.WrittenReadBack) error {
	if t.deferReadBack(field, out, fragment) {
		return nil
	}
	return invalidSchemaOp(field, pmdoc.RefuseMisreadWrite(t.node, out, kept))
}

func (t *batchTree) deferReadBack(field string, out, fragment *pmdoc.Node) bool {
	if !refersAhead(fragment, out, t.footnotes) {
		return false
	}
	t.deferredReadBack = field
	return true
}

func refersAhead(fragment, out *pmdoc.Node, footnotes []string) bool {
	if len(footnotes) == 0 {
		return false
	}
	referred := map[string]struct{}{}
	pmdoc.Walk(fragment, func(node *pmdoc.Node) bool {
		if footnote, ok := node.Attrs.Core.(pmdoc.FootnoteAttrs); ok && node.Type == "footnote_reference" {
			if label, held := footnote.Label.Get(); held {
				referred[pmdoc.FootnoteLabelKey(label)] = struct{}{}
			}
		}
		return true
	})
	if len(referred) == 0 {
		return false
	}
	for _, label := range pmdoc.FootnoteDefinitionLabels(out) {
		delete(referred, pmdoc.FootnoteLabelKey(label))
	}
	return slices.ContainsFunc(footnotes, func(label string) bool {
		_, ahead := referred[pmdoc.FootnoteLabelKey(label)]
		return ahead
	})
}

func (t *batchTree) next(node *pmdoc.Node, ids []string) *batchTree {
	wrote := t.wrote
	if len(ids) > 0 {
		wrote = make(map[string]struct{}, len(t.wrote)+len(ids))
		maps.Copy(wrote, t.wrote)
		for _, id := range ids {
			wrote[id] = struct{}{}
		}
	}
	next := &batchTree{node: node, prior: t.valid, wrote: wrote, footnotes: t.footnotes}
	if t.editor != nil {
		next.editor, next.change = t.editor, t.change+1
		next.valid, next.done = t.editor.steps[t.change].valid, true
	}
	return next
}

func validatedBatchTree(valid pmdoc.ValidDocument) *batchTree {
	return &batchTree{node: valid.Node(), valid: valid.ForEdits(), done: true}
}

func (t *batchTree) validated(operation string) (pmdoc.ValidDocument, error) {
	if !t.done {
		t.done = true
		t.valid, t.err = t.prior.Edited(t.node, operation)
	}
	return t.valid, t.err
}

func (t *batchTree) readByCaller() (pmdoc.ValidDocument, error) {
	if t.asRead != nil {
		return pmdoc.ValidateDocument(t.asRead, "the edit's precondition")
	}
	return t.validated("the edit's precondition")
}

func (t *batchTree) finder() (*pmdoc.QuoteFinder, error) {
	if t.quotes == nil {
		valid, err := t.validated("FindQuote")
		if err != nil {
			return nil, err
		}
		t.quotes = valid.EditQuoteFinder()
	}
	return t.quotes, nil
}

func applyBatch(start *batchTree, ops []model.EditOp, validate operationValidator, working stillWorking) (editBatch, error) {
	batch, err := runBatch(start, ops, validate, newBlockReadBacks(), working)
	if err == nil {
		return batch, nil
	}
	var refusal *ErrInsertDoesNotFit
	if errors.As(err, &refusal) && refusal.operation != nil {
		refusal.tryPlacementRetries(start, ops, *refusal.operation, working)
		if lost := working(); lost != nil {
			return editBatch{}, lost
		}
		for _, retried := range []error{refusal.AheadRefused, refusal.OutsideRefused} {
			if errors.Is(retried, doctext.ErrNoAnswer) {
				return editBatch{}, retried
			}
		}
	}
	return batch, err
}

type placementRetry struct {
	ops   []model.EditOp
	batch editBatch
	valid pmdoc.ValidDocument
}

func (e *ErrInsertDoesNotFit) tryPlacementRetries(start *batchTree, ops []model.EditOp, index int, working stillWorking) {
	e.tried = true
	try := func(field, id string, edit *editorEdit) (*placementRetry, error) {
		retry := slices.Clone(ops)
		retry[index].Before, retry[index].After = "", ""
		if field == "before" {
			retry[index].Before = "block:" + id
		} else {
			retry[index].After = "block:" + id
		}
		again := newBatchTree(start.node).answeredBy(start.codec)
		again.rendered, again.distinctIDs, again.editor = start.rendered, start.distinctIDs, edit
		batch, err := runBatch(again, retry, nil, newBlockReadBacks(), working)
		if err != nil {
			return nil, err
		}
		if err := working(); err != nil {
			return nil, err
		}
		if batch, err = settleBatchTree(batch); err != nil {
			return nil, err
		}
		valid, err := pmdoc.ValidateDocument(batch.tree, "the retry of a placement")
		if err != nil {
			return nil, err
		}
		return &placementRetry{ops: retry, batch: batch, valid: valid}, nil
	}
	if e.ReadingID != "" {
		e.aheadRetry, e.AheadRefused = try("before", e.ReadingID, e.aheadEdit)
	}
	if field, id := e.outsideAnchor(); id != "" {
		e.outsideRetry, e.OutsideRefused = try(field, id, e.outsideEdit)
	}
}

func (r *placementRetry) start() *batchTree {
	start := newBatchTree(r.batch.beforeTree)
	start.editor = r.batch.editor
	return start
}

func (r *placementRetry) rendered(ctx context.Context) (string, []pmdoc.BlockOffset, error) {
	if r.batch.editor == nil {
		return documentMarkdownValidWithOffsets(r.valid)
	}
	rendered, err := r.batch.editor.rendered(ctx)
	if err != nil {
		return "", nil, err
	}
	return rendered.Markdown, rendered.Offsets, nil
}

func settleBatchTree(batch editBatch) (editBatch, error) {
	if batch.editor != nil {
		batch.tree = batch.editor.settled
	} else {
		batch.tree = pmdoc.WithBlockIDs(pmdoc.SettleDerived(batch.beforeTree, batch.tree, batch.backs.edited(batch.beforeTree, batch.tree, batch.distinctIDs)))
	}
	if err := validateEditedAskBlocks(batch.beforeTree, batch.tree); err != nil {
		return editBatch{}, &ErrInvalidAskBlock{Reason: err}
	}
	return batch, nil
}

func runBatch(start *batchTree, ops []model.EditOp, validate operationValidator, backs *blockReadBacks, working stillWorking) (editBatch, error) {
	if start.editor != nil {
		return runBatchWithFootnotes(start, ops, validate, backs, nil, nil, working)
	}
	if err := start.unanswered(); err != nil {
		return editBatch{}, err
	}
	var labels []string
	var replacements map[int][]string
	for index, op := range ops {
		labels = appendFootnoteLabels(labels, pmdoc.DefinedFootnoteLabels(op.Markdown))
		with := pmdoc.DefinedFootnoteLabels(op.With)
		if len(with) == 0 {
			continue
		}
		switch {
		case op.Op != "replace":
			labels = appendFootnoteLabels(labels, with)
		case index == 0:
			if !replacementTargetsCode(start, withLineFeeds(op)) {
				labels = appendFootnoteLabels(labels, with)
			}
		default:
			if replacements == nil {
				replacements = make(map[int][]string)
			}
			replacements[index] = with
		}
	}
	if len(replacements) != 0 {
		predicted := slices.Clone(labels)
		for index := range ops {
			predicted = appendFootnoteLabels(predicted, replacements[index])
		}
		_, _ = runBatchWithFootnotes(newBatchTree(start.node), ops, nil, nil, predicted, replacements, working)
		for index := range ops {
			labels = appendFootnoteLabels(labels, replacements[index])
		}
	}
	if mayDefineFootnotesBesideLinks(ops) {
		if first, err := runBatchWithFootnotes(newBatchTree(start.node), ops, nil, nil, labels, nil, working); err == nil && first.linked {
			labels = appendFootnoteLabels(labels, pmdoc.FootnoteDefinitionLabels(first.tree))
		}
	}
	return runBatchWithFootnotes(start, ops, validate, backs, labels, nil, working)
}

var linkDefinitionLabel = regexp.MustCompile(`(?s)\[(?:[^\]\\^]|\\.)(?:[^\]\\]|\\.)*\]:`)

func mayDefineFootnotesBesideLinks(ops []model.EditOp) bool {
	footnotes, links := false, false
	for _, op := range ops {
		for _, written := range []string{op.Markdown, op.With} {
			footnotes = footnotes || strings.Contains(written, "[^")
			links = links || linkDefinitionLabel.MatchString(written)
		}
	}
	return footnotes && links
}

func runBatchWithFootnotes(start *batchTree, ops []model.EditOp, validate operationValidator, backs *blockReadBacks, labels []string, replacements map[int][]string, working stillWorking) (editBatch, error) {
	tree := start
	tree.footnotes = labels
	beforeTree, distinctIDs := start.node, start.distinctIDs
	budget := pmdoc.NewWriteBudget()
	valid, err := tree.validated("the batch of edits")
	if err != nil {
		return editBatch{}, err
	}
	var kept *pmdoc.WrittenReadBack
	if backs != nil {
		kept, backs.reads = valid.ReadBacksOf(start.rendered), valid.NodeReads()
	}
	removed := make(map[string]batchRemoval)
	var unchanged []int
	written := make([]operationWrite, len(ops))
	tellOperationsApart := len(ops) > 1
	var blockTexts *pmdoc.BlockTexts
	if tellOperationsApart {
		blockTexts = pmdoc.NewBlockTexts(tree.node)
	}
	markSplits := valid.MarkSplits()
	markedBefore := markSplits.Of(tree.node)
	var removedMarks map[pmdoc.MarkRef]markRecord
	deferredAt, deferredField := -1, ""
	for index, op := range ops {
		if err := working(); err != nil {
			return editBatch{}, err
		}
		op = withLineFeeds(op)
		if removal, alreadyRemoved := removed[op.Block]; op.Block != "" && alreadyRemoved {
			return editBatch{}, stampOperation(index, removedBlockError(op.Block, removal))
		}
		if validate != nil {
			if err := validate(tree, op); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
		}
		if _, candidate := replacements[index]; candidate && replacementTargetsCode(tree, op) {
			delete(replacements, index)
		}
		var deleted deleteTarget
		var next *pmdoc.Node
		var err error
		switch {
		case tree.editor != nil:
			deleted, next, err = tree.editorStep()
		case op.Op == "delete":
			deleted, next, err = deleteOperation(tree, op)
		default:
			next, err = applyOperation(tree, op, budget, backs, kept)
		}
		if err != nil {
			return editBatch{}, stampOperation(index, err)
		}
		if replacements != nil && budget.ReadLinkDefinition() {
			return editBatch{}, nil
		}
		if field := tree.deferredReadBack; field != "" {
			tree.deferredReadBack = ""
			if deferredAt < 0 {
				deferredAt, deferredField = index, field
			}
		}
		if next.Equal(tree.node) {
			unchanged = append(unchanged, index)
		}
		var wrote []string
		if tellOperationsApart {
			var added []string
			written[index].ids, added = blockTexts.Next(next)
			switch {
			case index+1 == len(ops):
			case op.Op == "insert":
				wrote = added
			case op.Op == "move":
				valid, err := tree.validated("BlockDescendantIDs")
				if err == nil {
					wrote, err = valid.BlockDescendantIDs(op.Block)
				}
				if err != nil {
					return editBatch{}, stampOperation(index, err)
				}
			}
		}
		if len(markedBefore) > 0 {
			markedAfter := markSplits.Of(next)
			if removedMarks, err = recordRemovedMarkBlocks(removedMarks, tree.node, markedBefore, markedAfter); err != nil {
				return editBatch{}, stampOperation(index, err)
			}
			markedBefore = markedAfter
		}
		if op.Op == "delete" && op.Block != "" {
			for blockID := range deleted.held {
				removed[blockID] = batchRemoval{
					operation: index,
					parent:    op.Block,
					cascaded:  blockID != op.Block,
				}
			}
		}
		tree = tree.next(next, wrote)
	}
	if start.editor != nil && start.editor.refused != nil {
		return editBatch{}, stampOperation(start.editor.refused.change, start.editor.refused.err)
	}
	if deferredAt >= 0 {
		if err := pmdoc.RefuseMisreadWrite(beforeTree, tree.node, kept); err != nil {
			return editBatch{}, stampOperation(deferredAt, invalidSchemaOp(deferredField, err))
		}
	}
	moveBlocks := map[string]bool{}
	for _, op := range ops {
		if op.Op == "move" && op.Block != "" {
			moveBlocks[op.Block] = true
		}
	}
	return editBatch{
		tree:         tree.node,
		beforeTree:   beforeTree,
		unchanged:    unchanged,
		operations:   len(ops),
		written:      written,
		removedMarks: removedMarks,
		moveBlocks:   moveBlocks,
		backs:        backs,
		linked:       budget.ReadLinkDefinition(),
		kept:         kept,
		distinctIDs:  distinctIDs,
		editor:       start.editor,
	}, nil
}
