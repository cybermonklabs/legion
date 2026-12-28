package pmdoc

import (
	"crypto/sha256"
	"math"
	"slices"
	"strings"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The splice of a layout: the change it reads (BlockRun), its entry points (Splice, AgentSplice,
// SpliceSum), the declines it takes before a byte of the new document is written, and the pass
// that writes the new document block by block through a splicer (layout_splicer.go).

// BlockEdit is what a change to a document did to a run of its top-level blocks (BlockRun). The
// zero BlockEdit is none of them, so a zero BlockRun is no change Splice reads.
type BlockEdit uint8

const (
	// BlockKept: old blocks the new document holds unchanged, in their old order.
	BlockKept BlockEdit = iota + 1
	// BlockChanged: old blocks the new document holds changed: as many new blocks as old ones, each
	// new block standing in the place of the old block it changes.
	BlockChanged
	// BlockInserted: new blocks that stand for no old block.
	BlockInserted
	// BlockDeleted: old blocks the new document no longer holds.
	BlockDeleted
)

// BlockRun is Blocks top-level blocks in a row, at least one, that a change to a document left as
// Edit says. Splice reads a change as its runs in document order: each run takes its blocks from
// the old document (BlockDeleted), from the new one (BlockInserted), or as many from each
// (BlockKept, BlockChanged), and the runs take every old block once, so the blocks they take from
// the new document are all of its blocks, in order. A block moved is a deletion and an insertion.
// Runs of the edits above, each of at least one block, that take each old block once are a change
// Splice reads; it declines any other (G1).
type BlockRun struct {
	Edit   BlockEdit
	Blocks int
}

// AppendBlockRun is runs with blocks more blocks of edit after them: the last run grown where it
// is of edit, a new run after it otherwise. A caller that walks a document block by block hands
// Splice one run for each stretch of blocks the change left alike.
func AppendBlockRun(runs []BlockRun, edit BlockEdit, blocks int) []BlockRun {
	if last := len(runs) - 1; last >= 0 && runs[last].Edit == edit {
		runs[last].Blocks += blocks
		return runs
	}
	return append(runs, BlockRun{Edit: edit, Blocks: blocks})
}

// The cause of each decline: the case an agent edit renders its document whole for. Every decline
// of AgentSplice answers one, which the agent edit's write path logs.
const (
	// causeRefusedContent: the document holds content the transaction reader refuses
	// (TransactionReaderRefused), which an agent edit's splice declines.
	causeRefusedContent = "refused content"
	// causeNotSpliceable: the rendering, the offsets or the change is not one a splice
	// continues for a reason none of the other causes names (G0, G1).
	causeNotSpliceable = "the rendering is not one a splice continues"
	// causeFewerThanTwoBlocks: the new document holds fewer than two top-level blocks (G2).
	causeFewerThanTwoBlocks = "fewer than two blocks"
	// causeRuleFirst: the new document's first block is a rule (G3).
	causeRuleFirst = "a rule first or becoming first"
	// causeLabelChanged: the change adds or removes a footnote label (G4).
	causeLabelChanged = "a footnote label added or removed"
	// causeSpansPastTheBudget: the budget cut a table a rendered block writes short, or the
	// rendering spliced into holds such a table (G6).
	causeSpansPastTheBudget = "table spans past their budget"
	// causeBlankEmptyCode: a rendered block writes a blank empty code block (G7).
	causeBlankEmptyCode = "a blank empty code block"
	// causeBlockRefused: a block does not read, validate or render (G8).
	causeBlockRefused = "a block does not read, validate or render"
	// causeFirstBlockChanged: the change moves which block is the document's first and that
	// block holds front matter, which an agent edit's splice declines (G9).
	causeFirstBlockChanged = "the document's first block changed"
)

// Splice is the markdown, block offsets and layout of the document after a change to its top-level
// blocks, from markdown and offsets, the rendering l was recorded with, rendering only the blocks
// the change touched: exactly what RenderWithLayout writes, answers and records for the new
// document, or ok false, telling the caller to render the document whole. l, markdown and offsets
// stay valid; the answered offsets and layout are valid with the answered markdown, and a kept
// block's offsets share their Attributes with offsets. Runs that keep every block and do nothing
// else answer markdown, offsets and l themselves when the stored task inventory's parser context
// still matches, or the layout has no inventory. The layout answered keeps l's stored task
// inventory (StoredTaskIDs) as it stands, an admission, an exact refusal or neither, only where
// the change inserts, deletes and moves no block, every block the splice renders writes the bytes
// that block held in markdown, and the inventory's parser context has the identity of the context
// the splice renders with; any other inventory it answers holds no document admission until its
// caller admits it.
//
// runs is the change, in document order (BlockRun); the caller guarantees that no block they keep
// changed. read answers the new document's top-level block at an index, as ReadBlockForRendering
// reads it: Splice reads each changed and inserted block, each kept block whose other-list-marker
// flag the change flips (G5) and the block whose place as the document's first the change changed
// (G9), through it, and keeps none of them. It reads no kept block for the footnote labels it
// defines: the layout keeps them. offsets is what RenderWithLayout or Splice answered with
// markdown and l. The markdown and the layout answered do not depend on it, so a caller that keeps
// no block offsets passes nil and drops the offsets answered, which then name only the blocks
// Splice rendered.
//
// Each rendered block k is rendered in context: by a renderer whose buffer holds the new markdown
// up to the block, as a whole render's does there, so every read back of the bytes before it
// (endsWith, closesAfterPunctuation, wwwMayFollow, endLine's line and the line before it) reads
// what a whole render reads; with the document's footnote labels, the layout's for the blocks the
// change leaves alone and read for the ones it touched; with block k's other-list-marker flag,
// from the marker classes of the blocks before it, as otherListMarkers gives it; and with the
// span budget the whole one less the charges of the blocks the change keeps and of the blocks
// rendered before it leaves. Each kept block is its old bytes, after the separator that ends the
// block before it. Splice answers ok false unless every guard holds, each with the cause
// AgentSplice names it with:
//   - G0 l is incremental (finish), declining where it is not with the cause its render recorded
//     (Layout.wholeCause), markdown is as long as l says, and offsets, in order, each lie inside
//     the old blocks of one run;
//   - G1 every run is of an edit BlockRun names and of at least one block, and the runs take each of
//     l's blocks once;
//   - G2 the new document holds at least two top-level blocks (finish);
//   - G3 the new first block is not a rule (finish), whether it is changed, inserted or an old block
//     the change left first; l's first block was none, since l is incremental;
//   - G4 the document defines the same set of footnote labels before and after, so the label set
//     every block's escapes read is the one it was: a kept block's labels are the ones the layout
//     keeps and a changed or inserted block's are read as it now stands, and a label added or
//     removed declines, where a label another block also defines, added or removed, does not; and
//     the blocks' own parses at their places define the same set of labels as their source bytes
//     spell them (Layout.sources), which every block's parse reads its calls against: a block
//     whose own parse defines other labels than its old block did is recorded under them, and a
//     label that leaves or joins the document's set declines with the same cause;
//   - G5 declines nothing: a block whose marker class (blockMarkerClass) the change changed is
//     rendered as the change's own blocks are, and so is every later block whose other-list-marker
//     flag that then flips, which AgentSplice answers apart;
//   - G6 no table a rendered block writes is cut short for want of budget (spansCutShort): a
//     rendered block has the whole budget less the kept blocks' charges and the charges of the
//     blocks rendered before it, which is what a whole render of the new document has there or
//     less, so a block that writes its spans whole here writes them whole there, and the new
//     total is the kept blocks' charges and the new ones;
//   - G7 no rendered block writes a blank empty code block, so the whole render of the new document
//     takes no second pass (render);
//   - G8 each rendered block reads, is a block, validates as Validate validates it under the
//     document (depth 1; Validate checks nothing across blocks), and renders without error or
//     panic, leaving the renderer carrying nothing past it (carriesNothingPastABlock);
//   - G9 a block the change makes the document's first, or leaves no longer first, carries the
//     flags it carries there: front matter opens on a document's first line and nowhere else, so
//     the same node elsewhere writes markdown that reads as a rule and the lines after it, and
//     the splice reads that one block again for the flag (movedFlags). It is the one block whose
//     flags its place decides; AgentSplice declines where the move sets that flag, as it declines
//     every document holding such text. A new first block that opens front matter its own bytes
//     leave open declines, rendered or kept, since such a document is not incremental (finish);
//   - G10 declines nothing: a kept block whose old bytes start with a U+FEFF of its text and that
//     moves into the first place or out of it - an old block other than the first that the change
//     leaves first and whose bytes start with the character itself, or the old first block, behind
//     a block now, while markdown starts with the reference `&#xFEFF;` (leadingMarkReference) - is
//     rendered as the change's own blocks are, and its records measured anew at its place: the
//     renderer writes that character as the reference where it would be the rendering's first
//     character and as itself elsewhere (writeInlineText), so such a block's kept bytes are not
//     what a whole render writes in its new place.
//
// The narrowed flag of verbatim text (blockVerbatimText) is decided again for each block the
// writer rule marks that the splice renders, for each kept one whose place as the first the
// change changed, and for each kept one whose following block the change changed (splicer.follow),
// from its rendering read together with its new follower (declinesAt); every other kept block
// keeps its flag, since its bytes, its follower's bytes and the labels both are read with are
// what they were. Splice records the flag and declines nothing for it.
//
// Why the rest of what a renderer carries across blocks is exact:
//   - The bytes of a block do not depend on the bytes of the blocks before it, and depend on
//     whether any block stands before it only where they start with a U+FEFF of its text (G10,
//     rendered): every read back of the markdown written stops at the line feed that ends the
//     separator before the block reading (each inline run's lines start no earlier than its
//     block, and a line's start is found by scanning back to a line feed), so it reads the
//     separator's line feed whatever block stands before it, changed, inserted, or the one a
//     deletion left there.
//   - footnoteLineAt and footnoteLabel: a block compares footnoteLineAt with the start of a line it
//     writes, at or after its own start, and a definition in a block before it began before its
//     separator, so the comparison fails whatever offset it carries. A rendered block that holds a
//     definition sets them for its own lines, where a whole render sets them too.
//   - labelBrackets is read only under an open link mark (writeInlineRun), and every inline run
//     starts with no mark open and sets it when it opens a link, so a value carried from an earlier
//     block is never read.
//   - asteriskRule, heldLineStart, scopes and the open code span: carriesNothingPastABlock, checked
//     after every block of the whole render (record) and after every block rendered here.
//   - bareEmptyCode and wroteBlankEmptyCode: false in an incremental render (finish) and in each
//     rendered block (G7).
//   - breakLineHTML is computed for each rendered block, so its inline-node keys refer to that
//     block's written tree rather than the previous block's.
//   - blockOffsets do not shape the markdown. The renderer records a rendered block's offsets as a
//     whole render records them there, its buffer holding the new markdown up to the block; a kept
//     block's are its old ones, moved by as many bytes as its start moved, since its bytes are its
//     old ones.
func (l *Layout) Splice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool) {
	spliced, splicedOffsets, layout, ok, _, _ := l.spliceRendering(markdown, offsets, runs, read, false)
	return spliced, splicedOffsets, layout, ok
}

// SpliceWithRendered preserves Splice's non-agent guards and also returns the
// ascending indexes of kept holders rendered again for their list-marker flags.
func (l *Layout) SpliceWithRendered(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, []int) {
	spliced, splicedOffsets, layout, ok, _, again := l.spliceRendering(markdown, offsets, runs, read, false)
	return spliced, splicedOffsets, layout, ok, again
}

// AgentSplice is Splice for an agent edit's write path. Beside Splice's rendering it answers
// the cause of a decline and the
// index in the new document of each block it rendered beyond the change's changed and inserted
// ones, ascending: the later blocks whose other-list-marker flag a marker class the change
// changed flips (G5).
//
// It takes two declines more than Splice: a document whose layout before or after the change
// flags a block (blockVerbatimText: text the renderer writes as it stands that does not read back
// at its place, the narrowed rule of VerbatimTextCause) renders whole, with the cause "verbatim
// text", and one whose blocks' parses define two labels that fold to one key (folded) renders
// whole with the cause of a footnote label added or removed. A room's commit calls Splice, which
// records the flag and splices beside a flagged block.
func (l *Layout) AgentSplice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int) {
	return l.spliceRendering(markdown, offsets, runs, read, true)
}

// SpliceSum is the SHA-256 of the markdown AgentSplice answers for the same change, which is
// sha256.Sum256 of that markdown, with ok and the cause AgentSplice's: a decline sums nothing.
//
// It builds the new document once, in the renderer's own buffer, where each block it renders
// reads back the bytes before it as a whole render's does, and sums those bytes in place: no
// string of the new document is made, and nothing of it is copied for the sum, so a caller that
// wants only the sum holds no second document. A change that keeps every block sums the
// rendering l was recorded with, through one buffer of its own.
func (l *Layout) SpliceSum(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) ([32]byte, bool, string) {
	spliced, kept, cause := l.spliceDecision(markdown, offsets, runs, read, true, true)
	switch {
	case cause != "":
		return [32]byte{}, false, cause
	case kept:
		return markdownSum(markdown), true, ""
	}
	return spliced.sum, true, ""
}

// spliceRendering is Splice, and AgentSplice where agent says so.
func (l *Layout) spliceRendering(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error), agent bool) (string, []BlockOffset, *Layout, bool, string, []int) {
	spliced, kept, cause := l.spliceDecision(markdown, offsets, runs, read, agent, false)
	switch {
	case cause != "":
		return "", nil, nil, false, cause, nil
	case kept:
		return markdown, offsets, l, true, "", nil
	}
	return spliced.markdown, spliced.offsets, spliced.layout, true, "", spliced.rendered
}

// spliceDecision is what Splice, AgentSplice and SpliceSum share: the declines a change takes
// before a byte of it is written, the change that keeps every block, which is the rendering l
// was recorded with itself (kept, with no splice made), and the splice otherwise, summed in
// place of written out where summed says so. cause is the decline, "" where there is none.
func (l *Layout) spliceDecision(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error), agent, summed bool) (*splicedRendering, bool, string) {
	if agent {
		if l.TransactionReaderRefused() {
			return nil, false, causeRefusedContent
		}
		if cause := l.verbatimCause(); cause != "" {
			return nil, false, cause
		}
		if l != nil && l.folded {
			return nil, false, causeLabelChanged
		}
	}
	if l != nil && keepsEvery(runs, len(l.ends)) && (l.tasks == nil || l.tasks.schema == l.schemaContext().Identity()) {
		return nil, true, ""
	}
	spliced, err := l.splice(markdown, offsets, runs, read, agent, summed)
	switch {
	case err != nil || spliced == nil:
		// A panic the recovery caught: a bug here, not a shape of the change (recoverPanic).
		return nil, false, causeBlockRefused
	case spliced.cause != "":
		return nil, false, spliced.cause
	}
	return spliced, false, ""
}

// markdownSum is sha256.Sum256 of markdown, read into the sum through one buffer on the stack:
// a document of any size costs those bytes and no copy of itself.
func markdownSum(markdown string) [32]byte {
	sum := sha256.New()
	var buffer [4096]byte
	for at := 0; at < len(markdown); at += len(buffer) {
		sum.Write(buffer[:copy(buffer[:], markdown[at:])])
	}
	return [32]byte(sum.Sum(nil))
}

// verbatimCause is "verbatim text" where a block of l is flagged by the narrowed rule
// (blockVerbatimText), and "" where none is.
func (l *Layout) verbatimCause() string {
	if l == nil || !l.holdsFlaggedBlock() {
		return ""
	}
	return verbatimTextCause
}

// keepsEvery reports whether runs keep each of blocks old blocks and do nothing else.
func keepsEvery(runs []BlockRun, blocks int) bool {
	for _, run := range runs {
		if run.Edit != BlockKept || run.Blocks <= 0 || run.Blocks > blocks {
			return false
		}
		blocks -= run.Blocks
	}
	return blocks == 0
}

// newBlocks is how many top-level blocks the new document holds after runs, a change to a document
// of old blocks: ok false where a run is of no edit BlockRun names or of no block, or where the
// runs do not take each old block once (G1).
func newBlocks(runs []BlockRun, old int) (blocks int, ok bool) {
	for _, run := range runs {
		if run.Blocks <= 0 || run.Blocks > math.MaxInt32-blocks {
			return 0, false
		}
		switch run.Edit {
		case BlockKept, BlockChanged, BlockDeleted:
			if run.Blocks > old {
				return 0, false
			}
			old -= run.Blocks
			if run.Edit != BlockDeleted {
				blocks += run.Blocks
			}
		case BlockInserted:
			blocks += run.Blocks
		default:
			return 0, false
		}
	}
	return blocks, old == 0
}

// keptSpanCells is the cells the spans of the old blocks runs keeps charged in l's rendering,
// which a splice reserves before it renders the change's blocks (G6).
func (l *Layout) keptSpanCells(runs []BlockRun) int {
	cells, old, at := 0, 0, 0
	for _, run := range runs {
		if run.Edit == BlockInserted {
			continue
		}
		old += run.Blocks
		for ; at < len(l.charges) && int(l.charges[at].block) < old; at++ {
			if run.Edit == BlockKept {
				cells += int(l.charges[at].cells)
			}
		}
	}
	return cells
}

type splicedRendering struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
	// rendered is the index in the new document of each block the splice rendered beyond the
	// change's changed and inserted ones, ascending (G5).
	rendered []int
	// sum is sha256.Sum256 of the new document's bytes, taken where the caller asked for the
	// sum in place of the markdown (SpliceSum), which leaves markdown "".
	sum [32]byte
	// cause is why the splice declined, "" where it did not.
	cause string
}

func (l *Layout) splice(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error), agent, summed bool) (spliced *splicedRendering, err error) {
	defer recoverPanic(&spliced, &err, "splicing a document's blocks")
	if l == nil || read == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return &splicedRendering{cause: causeNotSpliceable}, nil
	}
	if !l.incremental {
		cause := l.wholeCause
		if cause == "" {
			cause = causeNotSpliceable
		}
		return &splicedRendering{cause: cause}, nil
	}
	blocks, ok := newBlocks(runs, len(l.ends))
	if !ok {
		return &splicedRendering{cause: causeNotSpliceable}, nil
	}
	if blocks < 2 {
		return &splicedRendering{cause: causeFewerThanTwoBlocks}, nil
	}
	change, cause := l.readChange(markdown, runs, read)
	if cause != "" {
		return &splicedRendering{cause: cause}, nil
	}
	// The new document defines the labels the old one defines, in the same order, where the
	// change leaves every definition alone (spliceChange.labelsKept), so the set every block it
	// renders escapes against is the one the layout holds, built once for the document. A
	// change that touches a definition reads the new labels' own. The keys every block it
	// measures reads its calls against are the layout's in either case: each block's parse
	// defines the labels it defined (G4), so the labels they are made from are the ones they were.
	footnotes := l.footnotes
	switch {
	case !change.labelsKept:
		footnotes = footnotesOf(change.labels, l.footnoteKeys())
	case !footnotes.made:
		footnotes = footnotesOf(l.FootnoteLabels(), l.footnoteKeys())
	}
	next := newLayout(l.manifest, blocks)
	keptCells := l.keptSpanCells(runs)
	next.spanCells = keptCells
	next.footnotes = footnotes
	next.emptyRootAttrs = l.emptyRootAttrs
	next.bareEmptyCode = l.bareEmptyCode
	// Where the change leaves every definition alone and moves no block's index, the new
	// document defines the labels the old one defines, each under the block that defines it
	// there: the new layout takes the old one's records as they stand and the splice appends
	// none of them, since a Layout is never modified once made. Where it must build them, it
	// builds them at the length it will need, so a document of thousands of definitions is not
	// grown through repeated appends.
	keepIndexes := blocksKeepTheirIndexes(runs)
	keptLabels := change.labelsKept && keepIndexes
	switch {
	case keptLabels:
		next.labels, next.labelsFold = l.labels, l.labelsFold
	case len(l.labels) > 0:
		next.labels = make([]blockLabels, 0, len(l.labels))
	}
	// Where the change moves no block's index, every block of the new document stands under the
	// index it had, so the new layout takes the old one's source records as they stand, as it takes
	// its label records, and the splice appends none of them unless a block it renders defines
	// other labels by its own parse than its old block did (splicer.render), which rebuilds them.
	if keepIndexes {
		next.sources = l.sources
	}
	// A splice of a layout whose records are measured carries them into the new layout and
	// measures the blocks it renders; a splice of one whose records are not reads none of them and
	// answers a layout whose records are not measured either (MeasureBlocks), so a room's
	// keystrokes pay nothing for them.
	oldRecords := l.measuredRecords()
	var records *blockRecords
	if oldRecords != nil {
		records = &blockRecords{blocks: make([]blockRecord, 0, blocks)}
	}
	// A splice of a layout holding totals (WithDocumentTotals) answers one holding the new
	// document's: the totals less the records of the blocks the change replaces or deletes, plus
	// the record of each block the splice renders (splicer.measure). An edit measured each block
	// it replaces when it read it; a room's splice of a browser's commit, which holds no node of a
	// block it replaces, measures that block from its bytes (keptTotalsFromBytes). The version
	// written of the new document stores the totals, so no kept block is ever measured for them.
	// Where a replaced block's record cannot be taken exactly, an agent edit's splice declines, as
	// for a block that does not read, so the version an edit writes is never written from a layout
	// holding neither records nor totals of a document it did not read whole; a room's splice
	// answers a layout holding no totals, and the agent edit after it measures them (the owed
	// index).
	var partial *partialRecords
	if oldRecords == nil && l.HoldsDocumentTotals() {
		kept, measured := l.keptTotalsFromBytes(runs, markdown)
		switch {
		case measured:
			partial = &partialRecords{totals: kept, blocks: map[int]measuredBlock{}}
		case agent:
			return &splicedRendering{cause: causeBlockRefused}, nil
		}
	}
	captured := l.schemaContext()
	s := &splicer{
		l:           l,
		markdown:    markdown,
		offsets:     offsets,
		read:        read,
		r:           &renderer{manifest: captured.manifest, footnoteLabels: footnotes.set, spanBudget: maxSpanCells - keptCells},
		next:        next,
		old:         oldRecords,
		records:     records,
		touched:     change.touched,
		moved:       change.moved,
		agent:       agent,
		footnotes:   footnotes,
		keptLabels:  keptLabels,
		keptSources: keepIndexes,
		pending:     -1,
		partial:     partial,
	}
	if l.tasks != nil {
		manifest := l.tasks.manifest
		s.taskContext = SchemaContext{manifest: manifest}
		next.tasks = &storedTaskInventory{schema: l.tasks.schema, manifest: manifest}
		s.taskIDs = sharedBlockRecords[blockTaskIDs]{old: l.tasks.blocks, next: &next.tasks.blocks, block: func(r blockTaskIDs) int32 { return r.block }}
		s.taskIDs.keep(runs, keepIndexes)
	}
	var census *[]blockCarryUnit
	if oldRecords == nil && l.census != nil {
		// The new layout keeps a carry census as the old one held (renderWithLayout).
		census, s.censused = new([]blockCarryUnit), true
		s.census = sharedBlockRecords[blockCarryUnit]{old: *l.census, next: census, block: func(r blockCarryUnit) int32 { return r.block }}
		s.census.keep(runs, keepIndexes)
	}
	if records != nil {
		s.stored = sharedBlockRecords[blockStored]{old: oldRecords.stored, next: &records.stored, block: func(r blockStored) int32 { return r.block }}
		s.stored.keep(runs, keepIndexes)
		s.carryUnits = sharedBlockRecords[blockCarryUnit]{old: oldRecords.carryUnits, next: &records.carryUnits, block: func(r blockCarryUnit) int32 { return r.block }}
		s.carryUnits.keep(runs, keepIndexes)
	}
	slack := min(len(markdown)/16, max(2048, len(change.touched)*2048))
	s.r.b.Grow(len(markdown) + slack)
	if len(offsets) > 0 {
		offsetSlack := min(len(offsets)/16, max(16, len(change.touched)*16))
		s.r.blockOffsets = make([]BlockOffset, 0, len(offsets)+offsetSlack)
	}
	old := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			ok = s.keep(old, old+run.Blocks)
			old += run.Blocks
		case BlockDeleted:
			if _, ok = s.takeOffsets(old, old+run.Blocks); !ok {
				s.cause = causeNotSpliceable
			}
			old += run.Blocks
		case BlockChanged:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(s.takeTouched(), old)
				old++
			}
		case BlockInserted:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(s.takeTouched(), -1)
			}
		}
		if !ok {
			return &splicedRendering{cause: s.cause}, nil
		}
	}
	// The kept block the writer rule marks that the change left last, or before blocks it
	// deleted, has another follower than it had, or none; each block the splice must decide the
	// narrowed flag of is decided now that every byte of the new document is written. A kept block
	// is read as written through the splice's reader, since no layout keeps its node: a block the
	// reader cannot answer, or one no edit read (a stand-in), leaves its flag undecided, and the
	// splice declines.
	if s.pending >= 0 && s.pendingOld+1 < len(l.ends) {
		s.decide = append(s.decide, blockMarked{block: int32(s.pending)})
	}
	written := s.r.b.Bytes()
	for _, marked := range s.decide {
		node := marked.node
		if node == nil {
			block, err := read(int(marked.block))
			switch {
			case err != nil || block == nil:
				return &splicedRendering{cause: causeBlockRefused}, nil
			case block.unfilled():
				return &splicedRendering{cause: verbatimTextCause}, nil
			}
			node = asWritten(block)
		}
		if next.declinesAt(l.manifest, node, written, int(marked.block), footnotes.keys) {
			next.flags[marked.block] |= blockVerbatimText
		} else {
			next.flags[marked.block] &^= blockVerbatimText
		}
	}
	// Label records the splice wrote itself carry a verdict of their own (Layout.labelsFold).
	if !keptLabels {
		next.labelsFold = foldedLabels(next.FootnoteLabels())
	}
	// A deleted block that defined labels by its own parse, or a rendered block that defines
	// others than its old block did, leaves the new layout's source records its own, rebuilt where
	// the splice took the old ones whole; the labels every block's parse reads its calls against
	// must stay the set they were (G4), and the new layout keys them in the new document's order,
	// as its whole render keys them.
	if change.sourcesChanged || s.sourcesChanged {
		if s.keptSources {
			next.sources = s.rebuiltSources()
		}
		sources := next.SourceLabels()
		if !sameLabels(l.SourceLabels(), sources) {
			return &splicedRendering{cause: causeLabelChanged}, nil
		}
		next.footnotes.keys = keyFootnoteSources(sources)
	}
	// The new document's flags are its own (Layout.recordStructure), and an agent edit's splice
	// declines a document whose blocks read otherwise than their own bytes (AgentSplice).
	next.measuredBlocks = !next.holdsFlaggedBlock()
	if agent && !next.measuredBlocks {
		return &splicedRendering{cause: verbatimTextCause}, nil
	}
	s.r.b.WriteString("\n")
	if len(s.offsets) > 0 || uint64(s.r.b.Len()) > math.MaxUint32 {
		return &splicedRendering{cause: causeNotSpliceable}, nil
	}
	answered := s.r.blockOffsets
	if len(answered) == 0 {
		// A render that identifies no block answers none (RenderWithLayout).
		answered = nil
	}
	next.labels, next.sources = exactLabelRecords(next.labels), exactLabelRecords(next.sources)
	if next.tasks != nil {
		if keepIndexes && !s.changedBytes && l.tasks.schema == captured.Identity() {
			next.tasks = l.tasks
		} else {
			next.tasks.blocks = exactTaskBlocks(next.tasks.blocks)
			next.tasks.spelling = len(next.tasks.blocks) > 0
		}
	}
	if records != nil {
		s.stored.finish()
		s.carryUnits.finish()
		next.records = heldRecords(records)
	} else {
		next.records = &layoutRecords{}
		next.partial = s.partial
		if s.censused {
			if len(*census) == 0 {
				// A render's census of a document no block of which holds a unit is empty, not
				// absent (renderBlocks), and the splice's is the same.
				*census = []blockCarryUnit{}
			}
			next.census = census
		}
	}
	if summed {
		// The sum reads the buffer the splice wrote, so the new document is never copied into
		// a string of its own.
		return &splicedRendering{sum: sha256.Sum256(s.r.b.Bytes()), offsets: answered, layout: s.next, rendered: s.rendered}, nil
	}
	// The markdown is the buffer the splice wrote, taken as a string without a copy, as
	// strings.Builder.String takes its own: the renderer writes through a bytes.Buffer, which it
	// truncates and reads back, so the new document is one copy of its bytes rather than two.
	//
	// That holds only while nothing writes the buffer once the string is taken, and nothing does:
	// the renderer is this splice's own (made above, in the splicer, and pooled nowhere), this is
	// the splice's last use of it, and no value the splice answers holds the renderer, the splicer
	// or a slice of the buffer - every record the splice made of its bytes (measure, carry,
	// declinesAt) compared them or copied them out. A change that keeps the
	// renderer past this line, writes its buffer after it or pools it must take the copy back.
	written = s.r.b.Bytes()
	return &splicedRendering{markdown: unsafe.String(unsafe.SliceData(written), len(written)), offsets: answered, layout: s.next, rendered: s.rendered}, nil
}

// leadingMarkMoves reports whether old block old, kept at index in the new document, moves into the
// first place or out of it with bytes in markdown, l's rendering, that start with a U+FEFF of its
// text as that place spells it (G10): the character itself for a block other than the first, the
// reference for the first. Such a block's bytes are not what a whole render writes at its new
// place, so the splice renders it.
func (l *Layout) leadingMarkMoves(markdown string, old, index int) bool {
	if (old == 0) == (index == 0) {
		return false
	}
	mark := text.ByteOrderMark
	if old == 0 {
		mark = leadingMarkReference
	}
	return strings.HasPrefix(markdown[l.start(old):], mark)
}

// spliceChange is what one pass over the runs reads of a change before a byte of the new document
// is written (readChange): whether the change leaves the document's footnote labels as they
// stand and, where it does not, the labels it leaves, the blocks the splice renders and the kept
// blocks whose place as the document's first the change changed.
type spliceChange struct {
	// labelsKept says the change renders no block that defines a footnote label and leaves no
	// block that defined one, so the new document defines the labels the old one defines, in
	// document order: the kept blocks are every block that defines one and they keep their
	// order. The splice then takes the set and the keys the layout holds (Layout.footnotes) and
	// labels is empty, so a change beside thousands of definitions lists none of them.
	labelsKept bool
	// sourcesChanged says the change deletes a block that defines a label by its own parse, so the
	// new layout's source records are not the old one's (G4).
	sourcesChanged bool
	labels         []string
	touched        []touchedBlock
	moved          []movedFirstBlock
}

// movedFirstBlock is a kept block the change made the document's first or left no longer first:
// its index in the new document and the flags it carries there, which are the ones the layout
// recorded for it but for a front-matter node's verbatim-text flag, read anew
// (VerbatimTextCause); the narrowed flag of any other block the writer rule marks is decided
// again where the splice carries it (splicer.carry).
type movedFirstBlock struct {
	index   int
	flags   blockFlags
	written *Node
}

// readChange is what the splice must know of runs before it writes: whether the change leaves
// the document's footnote labels as they stand and, where it does not, the labels the document
// defines after it, in document order, the blocks it changed and inserted, read once each and
// kept for the render, the kept blocks whose place as the first the change changed, and the
// cause of a decline the change takes before a byte of it is written. The labels are the ones
// render reads from the document as written (definedFootnoteLabels over asWritten): a kept
// block's are the ones the layout keeps, so no unchanged block is read for them;
// a changed or inserted block's are read as it now stands. A label added to or removed from the
// set declines (G4), as do an old block other than the first that the change makes first and
// that is a rule (G3), and a block that does not read (G8). markdown is l's rendering.
func (l *Layout) readChange(markdown string, runs []BlockRun, read func(index int) (*Node, error)) (spliceChange, string) {
	change := spliceChange{labelsKept: true}
	old, index := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			// Only a run's first block can stand first in one document and not in the other:
			// every later block of the run stands past index 0 in both.
			if run.Blocks > 0 && (old == 0) != (index == 0) {
				moved, cause := l.movedFlags(markdown, read, old, index)
				if cause != "" {
					return spliceChange{}, cause
				}
				change.moved = append(change.moved, moved)
			}
			old, index = old+run.Blocks, index+run.Blocks
		case BlockChanged, BlockInserted:
			for range run.Blocks {
				node, err := read(index)
				if err != nil || node == nil {
					return spliceChange{}, causeBlockRefused
				}
				written := asWritten(node)
				labels := FootnoteDefinitionLabels(written)
				change.touched = append(change.touched, touchedBlock{node: node, written: written, labels: labels})
				change.labelsKept = change.labelsKept && len(labels) == 0
				index++
			}
			if run.Edit == BlockChanged {
				change.labelsKept = change.labelsKept && !l.definesLabels(old, old+run.Blocks)
				old += run.Blocks
			}
		case BlockDeleted:
			if l.definesSources(old, old+run.Blocks) {
				change.sourcesChanged = true
			}
			change.labelsKept = change.labelsKept && !l.definesLabels(old, old+run.Blocks)
			old += run.Blocks
		}
	}
	if change.labelsKept {
		return change, ""
	}
	change.labels = l.spliceLabels(runs, change.touched)
	if !sameLabels(l.FootnoteLabels(), change.labels) {
		return spliceChange{}, causeLabelChanged
	}
	return change, ""
}

// blocksKeepTheirIndexes reports whether runs leaves every block of the document where it
// stands: it inserts none and deletes none, so the new document's nth top-level block stands
// for the old document's nth, changed or kept. The per-block values the layout keeps under a
// block's index are then the ones it keeps now, under the indexes they hold now.
func blocksKeepTheirIndexes(runs []BlockRun) bool {
	for _, run := range runs {
		if run.Edit != BlockKept && run.Edit != BlockChanged {
			return false
		}
	}
	return true
}

// movedFlags is the flags old block old carries at index, which the change made the document's
// first or left no longer first: the ones the layout recorded for it, with a front-matter node's
// verbatim-text flag read again, since a front-matter node writes front matter the parser reads
// back as such only as the document's first block (VerbatimTextCause) and writes markdown that
// reads as a rule and the lines after it anywhere else. Every other block holds the flags it
// held, and the one block that moved is the one read. A rule the change makes the document's
// first declines (G3), and so does a front-matter node it makes first that its own bytes do not
// close (G9: such a document is not incremental, finish); an agent edit's splice declines the
// block whose flag the move sets, as it declines every block holding verbatim text (G9,
// splicer.keepRun). The block's own parse at its new place, from its bytes in markdown, l's
// rendering, must define the labels it defined at its old one (G4): front matter first hides the
// definitions its lines make anywhere else.
func (l *Layout) movedFlags(markdown string, read func(index int) (*Node, error), old, index int) (movedFirstBlock, string) {
	block, err := read(index)
	if err != nil || block == nil {
		return movedFirstBlock{}, causeBlockRefused
	}
	if index == 0 && block.Type == "hr" {
		return movedFirstBlock{}, causeRuleFirst
	}
	written := asWritten(block)
	if index == 0 && written.Type == "frontmatter" && !closedFrontMatter(written) {
		return movedFirstBlock{}, verbatimTextCause
	}
	if !slices.Equal(l.manifest.sourceLabelsAt(markdown[l.start(old):l.ends[old]], index == 0), l.sourcesOf(old)) {
		return movedFirstBlock{}, causeLabelChanged
	}
	flags := l.flags[old]
	if written.Type == "frontmatter" {
		flags &^= blockVerbatimText
		if VerbatimTextCause(written, index == 0) != "" {
			flags |= blockVerbatimText
		}
	}
	return movedFirstBlock{index: index, flags: flags, written: written}, ""
}

// runsTouchSorted reports whether any BlockChanged run overlaps a record's block index in sorted
// records. Called only when blocksKeepTheirIndexes holds, so every run is BlockKept or BlockChanged.
func runsTouchSorted[T any](runs []BlockRun, records []T, block func(T) int32) bool {
	old := 0
	for _, run := range runs {
		if run.Edit == BlockChanged {
			at, _ := slices.BinarySearchFunc(records, int32(old), func(record T, target int32) int {
				return int(block(record) - target)
			})
			if at < len(records) && int(block(records[at])) < old+run.Blocks {
				return true
			}
		}
		if run.Edit != BlockInserted {
			old += run.Blocks
		}
	}
	return false
}
