package docs

import (
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A write may not grow a document past what one upload of it may hold. One upload sends at most
// pmdoc.MaxDocumentBytes of markdown making at most pmdoc.MaxDocumentElements, but writes add up:
// thirty-two inserts of 900 KB of prose, each within both, grew one document to 29.5 MB, on which a
// one-word edit then held a gigabyte; eighteen inserts of a thousand headings left one whose live
// state the server could no longer load; thirty-two edits of an ask's options grew one to 28.8 MB;
// and thirty-two suggestions of 900 KB, which leave the markdown as it was, took one cold
// websocket load of their document to 296 MiB. So every write a caller makes runs through
// applyLive, or for a comment's or suggestion's margin record through applyMargin, which opens and
// records its operation through the same steps; each refuses one outside a transaction
// (errUnjoined) and weighs what it leaves before it is appended, as SeedText weighs a new
// document's rendering (weighRendering). applyLive weighs a write by every measure below
// (refuseGrowth); a margin record's write leaves the rendering and the anchor marks as they were,
// so of the growth weigh only its margin bound applies (marginWatch), and the live state is
// checked as every write's is:
//
//   - its rendering, the markdown GET .../text answers and an upload of it would send, measured as
//     an upload is measured (pmdoc.MeasureDocument): its bytes, and the elements the upload's parse
//     makes of it. So whatever a write leaves, its own text uploads back.
//   - its margin, the comment and suggestion records a browser shows beside the document, which
//     every load builds though no rendering carries them (marginWatch).
//   - the actor ids its anchor marks carry, which no rendering carries either (anchorWatch).
//   - the live state it leaves, whose complete update ygo must still decode within its
//     1,048,576-struct cap (refuseUndecodable).
//
// A write that leaves the document no bigger and no heavier than it was passes, so a document
// already past the bound - stored before it, or grown by browser edits, which no server write
// carries - can still be trimmed or split. Each refusal is ErrDocumentTooLarge, served as 413
// CAP_EXCEEDED. An answer is no text of the document's: it is held on its ask's node alone, and
// while another build serves the server keeps a copy of it in the
// block for that build's pages (rollWindowAskAttributes), whose words the answer route and
// settlement each leave out of a block the document has no room for, as the release before does
// (KeepAskBlockInStep, withholdAnswersWithoutRoom). The text routes serve no answer in the
// markdown, so an agent's read uploads back as its rendering does: they take the server-owned
// attributes off every ask block and answer each ask beside the text (TextWithAsks). Of the
// other writes that run through none of these, a rebuild weighs the
// markdown a caller supplies as SeedText weighs a new document's, and restores a latest version
// whatever it weighs, since that is the server's own text (RebuildDocument); the block-id backfill
// (stampBlockIDs) and the sweep of unrecorded marks (unmarkExpired) add no caller text. None of
// these calls refuseGrowth, so none reaches refuseUndecodable either: a document already past the
// decode cap still accepts them, unrefused (LEGION-545). Each is a narrow trigger: the block-id
// backfill runs only for a duplicate or missing id a browser edit left (LEGION-487's gap), and the
// mark sweep only for a mark a browser race left with no comment, ask or suggestion row to match.
// What the bound weighs is the document a write leaves, not the history its store keeps - that
// is now compaction's (LEGION-496), which folds the document's rows older than compactTail into
// its state once they are due (the compaction queue, checkCompaction) and at the hourly sweep
// (RunCompactionSweep); what grows between those is bounded by the rows a document stores while a
// row waits to fold, about 75 minutes at most, not by how many versions or replies it has had.

// growth is what one write leaves a document, as refuseGrowth weighs it. The live state it leaves
// is checked apart (refuseUndecodable), once the write has let go of the tree before it.
type growth struct {
	before, after string
	// beforeLayout and afterLayout are what the whole render or splice that wrote each of those
	// renderings recorded of its top-level blocks, nil where no layout stands for it: the
	// measure then reads each block's own weight, node count and table padding from the layout
	// rather than parsing the document again (pmdoc.Layout.Measure, the plan's P8b), so a write
	// weighs itself with no parse of an untouched block.
	beforeLayout, afterLayout *pmdoc.Layout
	unchanged                 bool
	// margin is the margin records the write changed, and anchors the actor ids its anchor marks
	// gained.
	margin  *marginWatch
	anchors anchorWatch
	// serverState reports whether the write changed the document's tree only in the state the
	// server keeps on its typed blocks (pmdoc.EqualOutsideServerState). Such a write is weighed as
	// one that left the rendering as it was, so an ask on a document already past the bound can
	// still be answered, resolved or retracted while another build serves and its block is kept in
	// step with the answer.
	serverState func() bool
}

// refuseGrowth is the refusal of the write g describes, or nil: applyLive's weigh. Its rendering
// is weighed by weighRendering. A rendering the write left as it was - an anchor mark, an
// attribute no rendering carries - is not measured again, and one that changed only the server's
// state of a typed block (serverState) is taken whatever the measures say of it. Every write is
// then still refused when the live state it leaves could not be decoded (refuseUndecodable, the
// first step of the operation's record, recordLiveOperation).
func refuseGrowth(g growth) error {
	if err := g.margin.refusal(); err != nil {
		return err
	}
	if err := g.anchors.refusal(); err != nil {
		return err
	}
	if !g.unchanged && !g.serverState() {
		if err := weigh(renderingWithLayout(g.before, g.beforeLayout), renderingWithLayout(g.after, g.afterLayout)); err != nil {
			return err
		}
	}
	return nil
}

func weighRendering(before, after string) error {
	return weigh(renderingOf(before), renderingOf(after))
}

// renderingWithLayout is markdown measured from layout, the record of the render that wrote it:
// the summed weight, node count and table padding of its blocks, which is what
// pmdoc.MeasureDocument answers of the same markdown. A rendering with no layout is parsed whole
// (renderingOf), as every caller outside an edit's path measures it.
func renderingWithLayout(markdown string, layout *pmdoc.Layout) rendering {
	if layout == nil {
		return renderingOf(markdown)
	}
	return rendering{bytes: len(markdown), measured: sync.OnceValue(func() pmdoc.DocumentSize {
		_, _, _, size := layout.Measure(markdown)
		return size
	})}
}

type rendering struct {
	bytes    int
	measured func() pmdoc.DocumentSize
}

func renderingOf(markdown string) rendering {
	return rendering{bytes: len(markdown), measured: sync.OnceValue(func() pmdoc.DocumentSize { return pmdoc.MeasureDocument(markdown) })}
}

// size is what an upload's parse measures of r.
func (r rendering) size() pmdoc.DocumentSize {
	size := r.measured()
	size.Bytes = r.bytes
	return size
}

// weigh is the refusal of after against before: after is refused past either of an upload's
// limits when it is bigger than before by that measure - longer than before past
// pmdoc.MaxDocumentBytes, heavier than before past pmdoc.MaxDocumentElements. A rendering refused by
// its bytes is not parsed, and before is measured only when a refusal turns on its elements.
func weigh(before, after rendering) error {
	if after.bytes > pmdoc.MaxDocumentBytes && after.bytes > before.bytes {
		return fmt.Errorf("%w: a markdown document is at most %s (%d bytes), and this change would make the document's markdown %d bytes (it was %d); shorten the change, or split the document",
			ErrDocumentTooLarge, binarySize(pmdoc.MaxDocumentBytes), pmdoc.MaxDocumentBytes, after.bytes, before.bytes)
	}
	size := after.size()
	if size.TooHeavy() && heavier(before.size(), size) {
		return fmt.Errorf("%w: this change would make the document's markdown make %s elements, past the %d one document may hold (it made %s); shorten the change, or split the document",
			ErrDocumentTooLarge, elements(size), pmdoc.MaxDocumentElements, elements(before.size()))
	}
	return nil
}

// maxMarginBytes is the most text a document's margin may hold: the records of every comment and
// suggestion it has had, live in its marks map, which a browser shows beside the document and
// every load of it builds. That is as much as its markdown may hold: thirty-two open suggestions
// of 900 KB took one cold websocket load of their document to 296 MiB, and sixty-four took four
// cold reads at once to 1,223 MiB, past the production task's 1,024 MiB.
const maxMarginBytes = pmdoc.MaxDocumentBytes

// MaxMarginSizeText formats the document-wide limit on comment and suggestion text.
func MaxMarginSizeText() string { return binarySize(maxMarginBytes) }

// maxMarginRecordBytes is the most text one margin record may hold: a comment's body and its
// replies, or a suggestion's and the replacement it proposes. A record is written whole every time
// it changes - a reply, an edit, a resolve, an accept - so it also bounds what each of those writes
// adds to the document's stored history.
const maxMarginRecordBytes = 256 << 10

// MaxMarginRecordSizeText formats the text limit for one comment or suggestion record.
func MaxMarginRecordSizeText() string { return binarySize(maxMarginRecordBytes) }

// marginWatch is the margin records one write changes on its transaction's fork, each as it was
// before the write. A comment's or suggestion's projection (ProjectMark) is the only server write
// of one, and its write (applyMargin) shares the steps that open and record an applyLive
// operation but is weighed by this bound alone: it leaves the rendering and the anchor marks as
// they were.
// marginWatch is what one operation changed in the document's margin, read inside that
// operation's own speculation (applyMargin): was and now are the record each key the operation
// wrote held before and after it, and held is the text the whole margin holds after it, read
// there and 0 where no record grew, since only a margin that grew can be refused by its bound.
// The speculation's rollback puts the old records back, so every value here is read before it.
type marginWatch struct {
	was, now map[string]any
	held     int
}

// refusal is the margin bound's refusal of what the operation wrote, or nil. An operation that
// wrote no margin record has no watch at all, and refuses nothing.
func (w *marginWatch) refusal() error {
	if w == nil {
		return nil
	}
	grew := 0
	for key, was := range w.was {
		text, wasText := marginText(w.now[key]), marginText(was)
		if text > maxMarginRecordBytes && text > wasText {
			return fmt.Errorf("%w: a comment's margin record - its body, its replies and its suggestion's replacement - holds at most %s (%d bytes) of text, and this change would make one hold %d bytes (it held %d); shorten the comment or the suggestion, or start a new thread",
				ErrDocumentTooLarge, binarySize(maxMarginRecordBytes), maxMarginRecordBytes, text, wasText)
		}
		grew += text - wasText
	}
	if grew <= 0 {
		return nil
	}
	if w.held > maxMarginBytes {
		return fmt.Errorf("%w: a document's margin holds at most %s (%d bytes) of comment and suggestion text, and this change would make it hold %d bytes (it held %d); shorten the comment or the suggestion. A document keeps every comment it has had, so one whose margin is full takes more once it is split",
			ErrDocumentTooLarge, binarySize(maxMarginBytes), maxMarginBytes, w.held, w.held-grew)
	}
	return nil
}

// maxAnchorBytes is the most text the anchor marks on a document's text may hold. The mark of each
// comment, suggestion and ask carries its id and who made it (MarkSpec), which no rendering carries
// and every load of the document builds, and an ask's mark has no margin record to weigh it: thirty
// asks anchored by a session whose id was 200 KB left a 210-byte rendering over six megabytes of
// live document. It is as much as the margin may hold.
const maxAnchorBytes = maxMarginBytes

// MaxAnchorSizeText formats the document-wide limit on anchor mark IDs and authors.
func MaxAnchorSizeText() string { return binarySize(maxAnchorBytes) }

// anchorWatch is a write's document tree before it and after it, whose anchor marks refusal
// weighs. before is nil for a write that repairs a tree outside the schema (applyLive), whose marks
// are weighed as a new document's would be: against none.
//
// An agent edit reads only the blocks it touches, so a walk of its trees would see the marks of
// those blocks alone. Such a batch hands the two sums its token passes read instead
// (anchorMarkSum, pmdoc.StreamDocumentTokenAndMarks), which are the sums anchorText takes of the
// whole document, and leaves the trees nil.
type anchorWatch struct {
	before, after *pmdoc.Node
	// beforeSum and afterSum are the sums the token passes read, and summed says they are the
	// ones to weigh.
	beforeSum, afterSum int
	summed              bool
}

// text is the anchor-mark text of the document tree stands for: the sum the token pass read for
// a sparse batch, and a walk of the tree otherwise.
func (w anchorWatch) text(tree *pmdoc.Node, sum int) int {
	if w.summed {
		return sum
	}
	return anchorText(tree)
}

func (w anchorWatch) refusal() error {
	held := w.text(w.after, w.afterSum)
	if held <= maxAnchorBytes {
		return nil
	}
	was := w.text(w.before, w.beforeSum)
	if held <= was {
		return nil
	}
	return fmt.Errorf("%w: the marks a document's comments, suggestions and asks hold on its text carry at most %s (%d bytes) of ids and authors, and this change would make them carry %d bytes (they carried %d); anchor fewer, or split the document",
		ErrDocumentTooLarge, binarySize(maxAnchorBytes), maxAnchorBytes, held, was)
}

// markKey is one mark identity, its type and its id: a key a repeat visit looks up without
// building a string.
type markKey struct{ typ, id string }

// anchorMarkSum is a visitor for the document token's streaming pass that sums what anchorText
// sums over a tree: the text of the attributes of the first occurrence of each comment, ask and
// suggestion mark identity. It keeps a key for each identity it has seen and nothing of the
// document's text.
func anchorMarkSum() (visit pmdoc.MarkVisitor, sum func() int) {
	seen := map[markKey]bool{}
	text := 0
	return func(markType string, attrs pmdoc.MarkAttrs) {
			switch MarkKind(markType) {
			case MarkAsk, MarkComment, MarkSuggestion:
			default:
				return
			}
			key := markKey{typ: markType, id: attrs.ID().Value()}
			if seen[key] {
				return
			}
			seen[key] = true
			for value := range (pmdoc.Mark{Type: markType, Attrs: attrs}).Strings() {
				text += len(value)
			}
		}, func() int {
			return text
		}
}

func anchorText(tree *pmdoc.Node) int {
	seen := map[markKey]bool{}
	text := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			switch MarkKind(mark.Type) {
			case MarkAsk, MarkComment, MarkSuggestion:
			default:
				continue
			}
			if key := (markKey{typ: mark.Type, id: mark.Attrs.ID().Value()}); !seen[key] {
				seen[key] = true
				for value := range mark.Strings() {
					text += len(value)
				}
			}
		}
		return true
	})
	return text
}

func binarySize(bytes int) string {
	switch {
	case bytes%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", bytes>>20)
	case bytes%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", bytes>>10)
	}
	return fmt.Sprintf("%d bytes", bytes)
}

// marginText is how much text a margin record holds: every string in it, at any depth, but the
// state the server keeps beside a comment's text - its kind, when it was made, a suggestion's
// status (MarkRecord) - which no caller writes and which an accept or a reject rewrites.
func marginText(record any) int {
	fields, ok := record.(map[string]any)
	if !ok {
		return textIn(record)
	}
	text := 0
	for name, value := range fields {
		switch name {
		case "kind", "createdAt", "status":
		default:
			text += textIn(value)
		}
	}
	return text
}

func textIn(value any) int {
	text := 0
	switch value := value.(type) {
	case string:
		text = len(value)
	case []any:
		for _, item := range value {
			text += textIn(item)
		}
	case map[string]any:
		for _, item := range value {
			text += textIn(item)
		}
	}
	return text
}

func heavier(before, after pmdoc.DocumentSize) bool {
	switch {
	case after.Counted && before.Counted:
		return after.Elements > before.Elements
	case after.Counted:
		return false
	case before.Counted:
		return true
	default:
		return after.Bytes > before.Bytes
	}
}

func elements(size pmdoc.DocumentSize) string {
	if size.Counted {
		return fmt.Sprint(size.Elements)
	}
	return fmt.Sprintf("more than %d", pmdoc.MaxDocumentElements)
}

// refuseUndecodable is the refusal of a write that leaves the document a state ygo could not
// decode as one update, or nil. read is what the write's own speculation read of the state it
// left (speculation): ygo decodes at most maxUpdateItems structs in one update, and each struct
// takes at least one clock tick, so a state whose clocks sum to no more than that is not
// decoded. Past that sum the verdict is the number of structs the document's full encode would
// write, which the speculation reports without encoding anything
// (crdt.WithEncodeStructCount): ygo refuses an update of more than maxUpdateItems structs, so
// that count against the cap is the decode's own verdict, with no encode, decode or copy. A
// state past the cap is refused whether or not the write grew the document: storing it would
// leave every read unable to load it. An upload's state past the cap is stored as a fresh
// history instead, unless a room of the document may be open in a case holdRoomForRebuild names
// (recordLiveOperation, rebuildUpload).
func refuseUndecodable(read speculation) error {
	if read.clocks <= maxUpdateItems || read.structs <= maxUpdateItems {
		return nil
	}
	return fmt.Errorf("%w: this change would leave the document's live state past the %d items ygo decodes in one update; shorten the change, or split the document",
		ErrDocumentTooLarge, maxUpdateItems)
}
