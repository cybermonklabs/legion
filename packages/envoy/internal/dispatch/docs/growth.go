package docs

import (
	"errors"
	"fmt"
	"sync"

	"github.com/reearth/ygo/crdt"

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
// carries - can still be trimmed or split. A write that what this build adds to it takes past the
// rendering's bound, where the base's bytes of the same write fit (pmdoc.BaseBytes: no linked
// image's link, and the five verbatim writers as the base writes them), is taken within the bytes
// the base's weigh allows, its nodes holding those writers' shapes in their fallback spellings and
// then, where a linked image's link still does not fit, in the base's form; one the decode cap
// refuses in this build's spelling is taken with the tree as written, and one it refuses in this
// build's form, where the base's form fits, in that form (formRetry). Each refusal is
// ErrDocumentTooLarge, served as 413 CAP_EXCEEDED. An answer is no text of the document's: it is
// held on its ask's node alone,
// and while another build serves the server keeps a copy of it in the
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
	unchanged     bool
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
	// boundRefused is what a refusal of the write's rendering by weigh answers: the refusal itself,
	// or a formRetry where the write may be taken in another form (applyLiveOperationIn's
	// admission). It is asked only of a refusal. A placement trial sets none, and its refusal is
	// the refusal itself (refuseWrittenTree).
	boundRefused func(refusal error) error
}

// refuseGrowth is the refusal of the write g describes, or nil: applyLive's weigh. Its rendering
// is weighed by weighRendering. A rendering the write left as it was - an anchor mark, an
// attribute no rendering carries - is not measured again, and one that changed only the server's
// state of a typed block (serverState) is taken whatever the measures say of it. A rendering
// refused is answered as boundRefused answers it. Every write is then still refused when the live
// state it leaves could not be decoded (refuseUndecodable, the first step of the operation's
// record, recordLiveOperation).
func refuseGrowth(g growth) error {
	if g.margin != nil {
		if err := g.margin.refusal(); err != nil {
			return err
		}
	}
	if g.anchors.after != nil {
		if err := g.anchors.refusal(); err != nil {
			return err
		}
	}
	if !g.unchanged && !g.serverState() {
		if err := weighRendering(g.before, g.after); err != nil {
			if g.boundRefused == nil {
				return err
			}
			return g.boundRefused(err)
		}
	}
	return nil
}

// formRetry is the refusal of a write in one form by a bound the same write may pass in another,
// next, in which applyLiveOperation runs it again from a fork built again (abandon, forkLive):
//
//   - A rendering past the byte bound whose base's bytes fit (pmdoc.BaseBytes): the verbatim
//     writers' spellings can write a title or a language longer than the base did, and a linked
//     image's link adds bytes the base does not write. The write runs again within the bytes the
//     base's weigh allows (pmdoc.Form.Within), each node holding those writers' shapes taking its
//     fallback from the document's end until the rendering fits (pmdoc.Spell), and, where a link
//     still does not fit, in the base's form (pmdoc.BaseForm), every image without its link and
//     link title. A write the base's bytes do not fit is refused as the base refuses it.
//   - A live state past the decode cap (refuseUndecodable) of a write that spelled its tree
//     otherwise than written (spellWrite): the update that brings the history to the spelled tree
//     is skipped, and the write runs again with the tree as written (pmdoc.Form.Unspelled), whose
//     rendering, the nearest spelling, is what the store holds while the history keeps the
//     written tree. One whose tree the base's form writes otherwise (pmdoc.BaseFormDiffers) runs
//     again in that form: that link, or the "" the live document holds for either key of an image
//     with none, adds items to the live history. Where neither applies, or the run again is
//     refused too, its own refusal is the write's, as that release refuses it, and an upload
//     rebuilds its history where that release's would (rebuildUpload).
//
// A write that writes no tree of its own - an anchor mark, an unmark - is the same write in every
// form, and so is refused again. It reaches no caller: a write that fits runs once.
type formRetry struct {
	refusal error
	next    pmdoc.Form
}

func (r *formRetry) Error() string { return r.refusal.Error() }

func (r *formRetry) Unwrap() error { return r.refusal }

func weighRendering(before, after string) error {
	return weigh(renderingOf(before), renderingOf(after))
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
	if err := bytesRefusal(before.bytes, after.bytes); err != nil {
		return err
	}
	size := after.size()
	if size.TooHeavy() && heavier(before.size(), size) {
		return fmt.Errorf("%w: this change would make the document's markdown make %s elements, past the %d one document may hold (it made %s); shorten the change, or split the document",
			ErrDocumentTooLarge, elements(size), pmdoc.MaxDocumentElements, elements(before.size()))
	}
	return nil
}

// bytesRefusal is weigh's refusal of a rendering after bytes long against one before bytes long,
// by bytes alone: after is refused when it is longer than before past pmdoc.MaxDocumentBytes.
func bytesRefusal(before, after int) error {
	if after > pmdoc.MaxDocumentBytes && after > before {
		return fmt.Errorf("%w: a markdown document is at most %s (%d bytes), and this change would make the document's markdown %d bytes (it was %d); shorten the change, or split the document",
			ErrDocumentTooLarge, binarySize(pmdoc.MaxDocumentBytes), pmdoc.MaxDocumentBytes, after, before)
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
type marginWatch struct {
	marks *crdt.YMap
	was   map[string]any
}

func watchMargin(fork *crdt.Doc) (watch *marginWatch, stop func()) {
	watch = &marginWatch{marks: fork.GetMap(marksMapName)}
	stop = watch.marks.Observe(func(event crdt.YMapEvent) {
		for key, change := range event.Keys {
			if _, seen := watch.was[key]; seen {
				continue
			}
			if watch.was == nil {
				watch.was = map[string]any{}
			}
			watch.was[key] = change.OldValue
		}
	})
	return watch, stop
}

func (w *marginWatch) refusal() error {
	grew := 0
	for key, was := range w.was {
		now, _ := w.marks.Get(key)
		text, wasText := marginText(now), marginText(was)
		if text > maxMarginRecordBytes && text > wasText {
			return fmt.Errorf("%w: a comment's margin record - its body, its replies and its suggestion's replacement - holds at most %s (%d bytes) of text, and this change would make one hold %d bytes (it held %d); shorten the comment or the suggestion, or start a new thread",
				ErrDocumentTooLarge, binarySize(maxMarginRecordBytes), maxMarginRecordBytes, text, wasText)
		}
		grew += text - wasText
	}
	if grew <= 0 {
		return nil
	}
	held := 0
	w.marks.ForEach(func(_ string, record any) { held += marginText(record) })
	if held > maxMarginBytes {
		return fmt.Errorf("%w: a document's margin holds at most %s (%d bytes) of comment and suggestion text, and this change would make it hold %d bytes (it held %d); shorten the comment or the suggestion. A document keeps every comment it has had, so one whose margin is full takes more once it is split",
			ErrDocumentTooLarge, binarySize(maxMarginBytes), maxMarginBytes, held, held-grew)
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
type anchorWatch struct{ before, after *pmdoc.Node }

func (w anchorWatch) refusal() error {
	held := anchorText(w.after)
	if held <= maxAnchorBytes {
		return nil
	}
	was := anchorText(w.before)
	if held <= was {
		return nil
	}
	return fmt.Errorf("%w: the marks a document's comments, suggestions and asks hold on its text carry at most %s (%d bytes) of ids and authors, and this change would make them carry %d bytes (they carried %d); anchor fewer, or split the document",
		ErrDocumentTooLarge, binarySize(maxAnchorBytes), maxAnchorBytes, held, was)
}

func anchorText(tree *pmdoc.Node) int {
	seen := map[string]bool{}
	text := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			switch MarkKind(mark.Type) {
			case MarkAsk, MarkComment, MarkSuggestion:
			default:
				continue
			}
			id := mark.Attrs.ID().Value()
			if key := mark.Type + "\x00" + id; !seen[key] {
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

// refuseUndecodable is the refusal of a write that leaves fork, its transaction's copy of the live
// document, a state ygo could not decode as one update, or nil. ygo decodes at most maxUpdateItems
// structs in one update, and each struct takes at least one clock tick, so a state whose clocks sum
// to no more than that is not decoded. A state past the cap is refused whether or not the write
// grew the document: storing it would leave every read unable to load it. A write whose tree the
// base's form writes otherwise first runs again in that form (formRetry). An upload's state past
// the cap in the form it is then written in, or the decisions step's own write
// (applyDecisionsStep), is stored as a fresh history instead, unless a room of the document may be
// open in a case holdRoomForRebuild names (recordLiveOperation, rebuildUpload).
func refuseUndecodable(fork *crdt.Doc) error {
	var clocks uint64
	for _, clock := range fork.StateVector() {
		clocks += clock
	}
	if clocks <= maxUpdateItems {
		return nil
	}
	state := crdt.EncodeStateAsUpdateV1(fork, nil)
	if err := crdt.ApplyUpdateV1(newDocumentCopy(), state, nil); err != nil {
		return fmt.Errorf("%w: this change would leave the document's live state past the %d items ygo decodes in one update; shorten the change, or split the document",
			ErrDocumentTooLarge, maxUpdateItems)
	}
	return nil
}

// refuseRetryPastDecodeCap is refuseUndecodable's refusal of a placement retry, the identical batch
// at an anchor a refusal names, which writes valid over fork, the request's copy of the live
// document, judged against held, the tree the retry's batch starts from, as the write judges its
// own (pmdoc.UpdateDocument): the record step judges that state once a write has applied, which no
// trial reaches. It writes valid over a private copy of fork, so fork and any room publishing it
// never see the trial, and judges the copy as the record step judges the write. It runs only on the
// refusal path.
func refuseRetryPastDecodeCap(fork *crdt.Doc, valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if fork == nil {
		return errors.New("a placement retry has no live document to weigh against the decode cap")
	}
	if err := refuseUndecodable(fork); err != nil {
		return err
	}
	copied := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(fork, nil), nil); err != nil {
		return err
	}
	// GetXmlFragment takes the document lock, which the transaction holds.
	fragment := copied.GetXmlFragment(fragmentName)
	if err := copied.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, held)
	}); err != nil {
		return err
	}
	return refuseUndecodable(copied)
}
