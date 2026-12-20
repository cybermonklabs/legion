package docs

import (
	"errors"
	"fmt"
	"math"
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
// whatever it weighs, since that is the server's own text (RebuildDocument). Three more add no
// caller text and call no refuseGrowth, so they never reach refuseUndecodable either: the block-id
// stamp of settlement and of the backfill (stampBlockIDs), the sweep of unrecorded marks
// (unmarkExpired), and settlement's repairs of the typed blocks it reconciles - an ask's state,
// answer or invalid flag, a decided ask's wording, a copy's state from its source, a new ask's
// attributes, a decision's server attributes and a check's broken ci_check or ci_repo
// (withholdRepairsPastDecodeCap). Each writes into the live document itself rather than a fork it
// could drop, so each asks before it writes whether the document its write would leave stays
// within the cap (Service.leavesPastDecodeCap), and leaves one it would carry past as it was
// (LEGION-545): settlement writes none of its repairs that can add a struct, so each ask keeps its
// answer or resolution, the store each decision's attributes, and the settlement counts no
// failure, while a repair that only deletes attributes adds no struct and is still written - the
// deletion of a check's broken ci_check or ci_repo, and of the stored attributes of an invalid ask
// block with no ask row that is no copy; an ask block whose id is missing or repeated is left out
// of the reconciliation until the stamp gives it one; the stamp and the sweep write nothing,
// settlement carries on without them, and the backfill reports the document skipped. The stamp
// and the sweep log it once a room rather than on every pass (errPastDecodeCap,
// logPastDecodeCap), and settlement logs each pass that withholds
// repairs. An issue's close, reopen or repair of its ask blocks writes through applyLive, whose
// refusal it takes the same way: it goes on without that document, logged once a room
// (writeDocumentAskStates).
// Asking of the document as it stands would not do: one at exactly the cap decodes, and each of
// the three would push it past. The question is asked first of the
// document's own struct total, which costs neither an encode nor a decode, and only where that
// cannot clear the write is the write made on a copy and counted there (leavesPastDecodeCap gives
// the steps). The total is ygo's own count of the structs its store holds with what the room has
// parked, not a count of characters (structCeiling, crdt.Doc.StructCount): a string's length is
// its UTF-16 length (ContentString.Len, crdt/content.go:122 in cybermonklabs/ygo
// v1.55.1-legion.18), and one struct holds a whole run of typing, so a sum of the state vector's
// clocks - each client's last item's clock plus that item's length (StructStore.StateVector,
// crdt/store.go:493-502) - bounds the structs from above and clears nothing past the cap. Measured
// on 2026-10-25, the shape room_heap_test.go builds, typed over as benchmarkLiveDocument types,
// sums to 52,575 clocks at 51 KiB, 538,306 at 524 KiB and 1,050,470 at a mebibyte, past the
// 1,048,576 cap, where it holds 77,600 structs; a 256 KiB document after a mebibyte of typing and
// deleting sums to 1,310,720, and 1.5 MiB written in 1 KiB inserts to 1,572,864; and every one of
// them decodes. A document's clocks never fall, so refusing on the sum alone would stop the stamp,
// the sweep and settlement's repairs for good on the documents people work in hardest. Each
// write's trigger is narrow: the stamp runs only for a duplicate or missing id a browser edit left
// (LEGION-487's gap), the sweep only for a mark a browser race left with no comment, ask or
// suggestion row to match, and the repairs only for a typed block settlement finds out of step
// with what the store holds of it, or breaking a rule of its type. A rebuild is not asked: it
// replaces the document's history with one fresh update of the server's own text rather than
// adding to it.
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
}

// refuseGrowth is the refusal of the write g describes, or nil: applyLive's weigh. Its rendering
// is weighed by weighRendering. A rendering the write left as it was - an anchor mark, an
// attribute no rendering carries - is not measured again, and one that changed only the server's
// state of a typed block (serverState) is taken whatever the measures say of it. Every write is
// then still refused when the live state it leaves could not be decoded (refuseUndecodable, the
// first step of the operation's record, recordLiveOperation).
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
			return err
		}
	}
	return nil
}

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

// refuseUndecodable is the refusal of an operation of write's transaction that would leave the
// room's live document past the decode cap, or nil: a struct total (structCeiling) past the
// maxUpdateItems structs ygo decodes in one update. The operation ran on fork, its transaction's
// copy of the room, and recorded updates there; write.updates are the transaction's earlier
// operations, which are in the fork and in no room until the transaction publishes, and the
// publish applies every one of them to the room (publishLiveWrite), so the question is asked of
// all of them together. An upload's state past the cap, or the decisions step's own write
// (applyDecisionsStep), is stored as a fresh history instead, unless a room of the document may be
// open in a case holdRoomForRebuild names (recordLiveOperation, rebuildUpload).
//
// The fork cannot answer for the room. It is a decode of the room's state, and a decode merges
// into one struct each run of typing it delivers at once, where the room, which took them
// keystroke by keystroke, holds a struct a keystroke (leavesPastDecodeCap, which names ygo's
// merge and what the difference measures), so a fork can count far below the room it was forked
// from, and a write the fork's count clears could carry the room past the cap once published.
// The room is asked instead, by leavesPastDecodeCap's two steps, as the server's own writes
// outside applyLive ask it: its own struct total with what the transaction's updates added to the
// fork (updatesAdd), then the transaction's updates applied to a copy of the room, the second step
// answering only where the first cannot (structsAfter). Nothing the
// operation holds here is a transaction on the room: it wrote the fork, and the fork's read of
// the room ended before the operation began (warmFork), so the copy can take the room document's
// lock. A browser's edit landing between the count and the publish is the peer update hook's to
// bound.
//
// A write with no room behind it - a cold fork, built from the store while no room held the
// document (coldFork), or a room evicted since the fork read it - reaches a room that loads from
// the store once it publishes, and a load decodes the store's state in one update, the way the
// fork was decoded, with the transaction's updates folded into it, where the fork took each as a
// transaction of its own and so merged no run a decode would not. So the fork's own total answers
// for that room: its structs as the next load's decode meets them (structCeiling), which costs
// neither an encode nor a walk.
//
// A state past the cap is refused whether or not the write grew the document: storing it would
// leave every read unable to load it. The refusal is ErrDocumentTooLarge, and it is
// errPastDecodeCap too, so a writer of the server's own state into a block can leave the block as
// it was rather than fail its caller (KeepAskBlockInStep).
func (s *Service) refuseUndecodable(write *liveWrite, fork *crdt.Doc, updates [][]byte) error {
	if !s.leavesRoomPastDecodeCap(write, fork, updates, 0) {
		return nil
	}
	return undecodableRefusal()
}

// undecodableRefusal is the refusal of a write the decode cap refuses (refuseUndecodable,
// refuseRetryPastDecodeCap).
func undecodableRefusal() error {
	return pastDecodeCapRefusal{fmt.Errorf("%w: this change would leave the document's live state past the %d items ygo decodes in one update; shorten the change, or split the document",
		ErrDocumentTooLarge, maxUpdateItems)}
}

// pastDecodeCapRefusal is refuseUndecodable's refusal: ErrDocumentTooLarge, with its message,
// and errPastDecodeCap to errors.Is, so a writer of the server's own state into a block can tell
// it apart and leave the block as it was: an ask route's (KeepAskBlockInStep) and an issue's
// close, reopen or repair of its ask blocks (writeDocumentAskStates).
type pastDecodeCapRefusal struct{ error }

func (r pastDecodeCapRefusal) Unwrap() error { return r.error }

func (pastDecodeCapRefusal) Is(target error) bool { return target == errPastDecodeCap }

// leavesRoomPastDecodeCap is refuseUndecodable's question: whether updates, with write's earlier
// updates, leave the room write's fork was read from past the decode cap. pending bounds what
// updates add that fork does not hold: none for an operation's own updates, which ran on fork, and
// what a placement retry's trial added to its copy of fork (refuseRetryPastDecodeCap).
func (s *Service) leavesRoomPastDecodeCap(write *liveWrite, fork *crdt.Doc, updates [][]byte, pending uint64) bool {
	live := write.forkedFrom.Value()
	if live == nil {
		return plusCapped(structCeiling(fork), pending) > maxUpdateItems
	}
	unapplied := false
	counted := serverWrite{adds: plusCapped(write.updatesAdd(fork), pending), bounded: true, apply: func(copied *crdt.Doc) {
		transaction := append(append(make([][]byte, 0, len(write.updates)+len(updates)), write.updates...), updates...)
		if err := applyTransactionWrites(copied, transaction); err != nil {
			// Each update applied to the fork, a decode of the same room; one that does not
			// apply to the copy leaves a count that cannot be trusted to hold all of it.
			s.log().Error("dispatch: apply a transaction's writes to a copy of its room to count them", "room", write.artifactID, "error", err)
			unapplied = true
		}
	}}
	// unapplied is set only by apply, which runs only on the copy, before || reads it.
	return s.leavesPastDecodeCap(live, counted) || unapplied
}

// updatesAdd is how many structs the transaction's own writes have added to fork, its copy of
// the room: what fork holds now (structCeiling) less what it held when it was built
// (liveWrite.forkStructs), never below nothing. Every struct the transaction wrote is in the
// fork, since the fork is where its operations ran, so the two counts either side of them are
// what they added, splits of items the fork already held included, and the same items
// integrate into the room when the transaction publishes.
//
// It is read from the two counts rather than from the updates themselves because a count costs
// a walk of the store's client slices and the updates would cost a decode of every struct they
// carry. A split the room makes that the fork did not is seen by the next write's count rather
// than guessed at by this one.
func (w *liveWrite) updatesAdd(fork *crdt.Doc) uint64 {
	held := structCeiling(fork)
	if held <= w.forkStructs {
		return 0
	}
	return held - w.forkStructs
}

// plusCapped is a + b, capped at the largest uint64 rather than wrapped, so a bound that
// overflowed reads as the largest, never as a small one.
func plusCapped(a, b uint64) uint64 {
	if sum := a + b; sum >= a {
		return sum
	}
	return math.MaxUint64
}

// structCeiling is how many items doc is weighed at against the decode cap, the one measure of a
// document against that cap that costs neither an encode nor a decode: the structs its store
// holds (crdt.Doc.StructCount, a walk of the handful of client slices), with each struct its
// pending queue holds counted twice. Every sum here is capped rather than wrapped (plusCapped).
// It is read on a live write's fork, the copy a server write's count is taken on (structsAfter),
// and the room that count compares with that copy (leavesPastDecodeCap), which must weigh the two
// alike.
//
// The pending queue's structs are in the state a load decodes - ygo encodes them beside what its
// store holds, and the room stores the bytes that parked them (storeParked) - so each counts once
// against the cap where a load meets it, though the state vector counts none of them. And each
// can still split a struct the store holds once what it waits for arrives, so each counts once
// more for that split. The guarded queue's structs are in no state encode (crdt.PendingStats,
// crdt/doc.go:2220-2222 in cybermonklabs/ygo v1.55.1-legion.18), so no load decodes them, and they
// are not counted. A parked delete range adds no struct to what the store holds, so it is counted
// nowhere here.
func structCeiling(doc *crdt.Doc) uint64 {
	parked := uint64(doc.PendingStats().Items)
	return plusCapped(plusCapped(uint64(doc.StructCount()), parked), parked)
}

// serverWrite is one of the server's writes into a room's live document outside applyLive - the
// block-id stamp (stampBlockIDs), the sweep of unrecorded marks (unmarkExpired) and settlement's
// repairs (withholdRepairsPastDecodeCap) - as leavesPastDecodeCap asks the decode cap of it, or
// the updates of an applyLive transaction, as refuseUndecodable asks it of them.
type serverWrite struct {
	// adds is the most structs the write can add to the document, derived by its writer from what
	// it writes and stated where it is derived; bounded is false for a write no such count bounds,
	// which is always counted.
	adds    uint64
	bounded bool
	// apply makes the write on doc, a copy of the room's document, as the writer would make it on
	// the room's own. Whatever it leaves there, refused or not, is what is counted, since that is
	// what the same write would leave on the room's.
	apply func(doc *crdt.Doc)
}

// leavesPastDecodeCap reports whether write would leave doc, a room's live document, with a
// struct total (structCeiling) past the decode cap: the question each server write outside
// applyLive asks before it writes (errPastDecodeCap), and the one an API write's transaction
// asks of its updates and the room its fork was read from, by the same two steps
// (leavesRoomPastDecodeCap). The server writes write into the live document itself, where the
// sweep's single transaction (unmarkExpired) cannot be rolled back once it has begun, so the
// question is answered before the write rather than of what it left. Each step answers only where
// the one before cannot:
//
//   - doc's own struct total (structCeiling) and what the write adds at most: within the cap,
//     the write fits. It costs a walk of the document's client slices and nothing else, and
//     clears every document well short of the cap.
//   - the write made on a copy of doc (structsAfter), whose struct total it raises by as much as
//     it would raise doc's at least: within the cap with that added, the write fits.
//
// The copy cannot be counted for doc's own total: it is a decode of doc's state, and ygo merges
// into one struct each run of typing a decode delivers at once (squashRuns, crdt/transaction.go:424
// in cybermonklabs/ygo v1.55.1-legion.18), which the room took keystroke by keystroke and holds a
// struct a keystroke - a thousand one-character transactions counted 1,000 structs on the
// document they were typed into and 1 on its copy. What the write adds to the copy bounds what it
// adds to doc instead. The copy holds doc's structs with some runs merged, so every boundary
// between two of its structs is one of doc's: the write inserts the same items into both, and
// each split it makes in doc, at a point no boundary of doc's holds, it makes in the copy too.
//
// No answer is kept between writes. The question turns on the write, so one write's answer does
// not answer another's. The copy is paid for only by a write on a document already within what
// it adds of the cap, and only by a write that has something to write - an id to mint, an
// expired mark, a repair to make. It lives for the one count and is dropped.
//
// The caller holds no transaction on doc, since the copy encodes doc under its lock. The answer
// is of doc as it is when it is counted: a browser's edit landing between that and the write is
// the peer update hook's to bound. The stamp and the sweep keep what they write within the
// bound they were answered on whatever such an edit leaves (stampBlockIDs, unmarkExpired), and
// each of settlement's repairs lands on the one block its id names (repairLive).
func (s *Service) leavesPastDecodeCap(doc *crdt.Doc, write serverWrite) bool {
	held := structCeiling(doc)
	if held > maxUpdateItems {
		return true
	}
	if write.bounded && plusCapped(held, write.adds) <= maxUpdateItems {
		return false
	}
	return s.structsAfter(doc, write) > maxUpdateItems
}

// structsAfter is the struct total doc, a room's live document, would hold after write: doc's
// own total with what the write added to a copy of doc, the copy's total after the write less
// its total before. A write the copy shows taking structs away is credited none of them. The
// copy is a decode of doc's state into a fresh document with doc's client id, so the write's own
// items take the clocks they would take in doc; it holds a whole second document while it is
// counted, and is dropped when this returns.
func (s *Service) structsAfter(doc *crdt.Doc, write serverWrite) uint64 {
	live := structCeiling(doc)
	copied := newDocumentCopy(crdt.WithClientID(doc.ClientID()))
	if s.afterDecodeCapCopy != nil {
		s.afterDecodeCapCopy()
	}
	if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		// A state whose total is within the cap is within what a decode reads; one that still
		// does not decode cannot be written to and loaded again.
		s.log().Error("dispatch: copy a room's document to count a server write on it", "error", err)
		return maxUpdateItems + 1
	}
	before := structCeiling(copied)
	write.apply(copied)
	return live + max(structCeiling(copied), before) - before
}

// errPastDecodeCap is the refusal of a server write outside applyLive - the block-id stamp
// (stampBlockIDs) and the sweep of unrecorded marks (unmarkExpired) - that would leave its live
// document past the decode cap (leavesPastDecodeCap), made before the write so it leaves the
// document as it was. Neither write is a caller's, so neither answers it to one: settlement carries
// on without the write, the backfill reports the document skipped, and each logs it once a room
// (logPastDecodeCap). Settlement's repairs ask the same question, and settlement withholds each
// that can add a struct instead (withholdRepairsPastDecodeCap). refuseUndecodable's refusal of an
// API write is this error too (pastDecodeCapRefusal).
var errPastDecodeCap = fmt.Errorf("the write would leave the document's live state holding more than the %d items ygo decodes in one update", maxUpdateItems)

// logPastDecodeCap logs that write, a write of the server's own - the stamp, the sweep, or an
// applyLive write of an ask's state into its block that the cap refused - left room's document
// alone because the write would carry it past the decode cap (errPastDecodeCap). A document at the
// cap stays there, short of a rebuild or a deletion ygo folds into fewer structs, and these writes
// would otherwise log it on every pass: each write logs it once while the room's state lasts
// (roomState.pastDecodeCap), and again only once a release or a restart has dropped that state.
func (s *Service) logPastDecodeCap(room, write string) {
	state := s.lockState(room)
	_, logged := state.pastDecodeCap[write]
	if !logged {
		if state.pastDecodeCap == nil {
			state.pastDecodeCap = make(map[string]struct{})
		}
		state.pastDecodeCap[write] = struct{}{}
	}
	s.unlockState(room, state)
	if !logged {
		s.log().Warn("dispatch: leave a document the write would carry past the decode cap as it is", "room", room, "write", write, "reason", errPastDecodeCap)
	}
}

// refuseRetryPastDecodeCap is refuseUndecodable's refusal of a placement retry, the identical batch
// at an anchor a refusal names, which writes valid over fork, write's copy of the live document,
// judged against held, the tree the retry's batch starts from, as the write judges its own
// (pmdoc.UpdateDocument): the record step judges that state once a write has applied, which no
// trial reaches. It writes valid over a private copy of fork, so fork and any room publishing it
// never see the trial, and weighs the trial as the record step weighs a write: against the room
// write's fork was read from (leavesRoomPastDecodeCap), with the transaction's earlier updates and
// the trial's own update, and what the trial added to the copy as its bound (leavesPastDecodeCap
// gives why that bounds what it adds to the room). It runs only on the refusal path.
func (s *Service) refuseRetryPastDecodeCap(write *liveWrite, fork *crdt.Doc, valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if write == nil || fork == nil {
		return errors.New("a placement retry has no live document to weigh against the decode cap")
	}
	copied := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(fork, nil), nil); err != nil {
		return err
	}
	before, vector := structCeiling(copied), copied.StateVector()
	// GetXmlFragment takes the document lock, which the transaction holds.
	fragment := copied.GetXmlFragment(fragmentName)
	if err := copied.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, held)
	}); err != nil {
		return err
	}
	trial := crdt.EncodeStateAsUpdateV1(copied, vector)
	if s.leavesRoomPastDecodeCap(write, fork, [][]byte{trial}, max(structCeiling(copied), before)-before) {
		return undecodableRefusal()
	}
	return nil
}
