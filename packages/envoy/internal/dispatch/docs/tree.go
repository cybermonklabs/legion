package docs

import (
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// fragmentName is the fragment of a room's Yjs document that holds the document of a room that is
// its own document, and, in an issue room, the nodes written into the issue rather than into a
// document: the tree artifact's own fragment (D3 of the issue-tree plan). A document
// converted into an issue room holds a fragment of that room named by its own artifact id
// (fragmentOf), so a read of a room names the fragments it reads (treeOfFragments).
const fragmentName = model.ArtifactFragmentOwn
const marksMapName = "marks"

// outsideSchemaRepair ends every refusal of a tree a document holds outside the Proof schema: what
// its one repair, a replacement from markdown, discards, and that a person decides it.
const outsideSchemaRepair = "A replacement from markdown discards every part of the document's current content that the markdown leaves out. A person decides whether to replace the document"

var (
	ErrInvalidMarkdown = errors.New("markdown is not a Proof document")
	ErrDocSchema       = errors.New("document is outside the Proof schema")
	// ErrDocOutsideSchema is the tree a document holds - not one an operation just produced -
	// refused by the Proof schema's reader or renderer. A replacement from markdown repairs it, so
	// every route answers it alike (OutsideSchemaError), and its message names what that
	// replacement discards.
	ErrDocOutsideSchema = errors.New(ErrDocSchema.Error() + ". " + outsideSchemaRepair)
	// ErrDocumentUnloadable is a document whose stored history does not decode, so nothing can read
	// or open it. A rebuild from its latest saved version (RebuildDocument) restores it and discards
	// every edit made after that version, so a person decides it.
	ErrDocumentUnloadable = errors.New("the document's stored history cannot load. A rebuild from the latest saved version discards every edit made after that version. A person decides whether to rebuild the document")
	// ErrDocumentLive is a rebuild refused because the document is resident in this server or in
	// another Dispatch process.
	ErrDocumentLive = errors.New("document is live")
	// ErrDocumentLoads is a rebuild refused because the document's stored history loads. A
	// rebuild is only for a history that cannot load, so its message offers no repair and tells
	// the caller to stop and ask a person.
	ErrDocumentLoads = errors.New("this document's stored history loads, so Dispatch refused the rebuild. Dispatch rebuilds only a document whose stored history cannot load. Stop. Ask a person what to do with this document")
	// ErrDocNewerContent is the tree a document holds refused because it holds an element this
	// build does not know (pmdoc.ErrUnknownElement): two builds serve one database during a
	// release, and a newer build wrote it. It is not ErrDocSchema: no repair applies, and a
	// replacement from markdown or a rebuild would delete the element (NewerContentError), so the
	// message tells the caller to use neither.
	ErrDocNewerContent = errors.New("this Dispatch process's build cannot read an element of this document. During a release, another build may serve the document. Try again in one minute. Do not replace or rebuild the document")
)

// OutsideSchemaError is ErrDocOutsideSchema with the refusal that names what is wrong. treeOf and
// documentMarkdown classify a document's tree by it where they read or render it, so an operation
// that starts from that tree - a read, an edit, a version - fails with it whatever route called
// the operation and whatever the route wrapped it in, and its message is the same on every route.
type OutsideSchemaError struct{ Cause error }

func (e *OutsideSchemaError) Error() string {
	return ErrDocSchema.Error() + ": " + e.Cause.Error() + ". " + outsideSchemaRepair
}

// Is makes it ErrDocOutsideSchema and ErrDocSchema both: a check that a tree is outside the
// schema holds whoever classified it.
func (e *OutsideSchemaError) Is(target error) bool {
	return target == ErrDocOutsideSchema || target == ErrDocSchema
}

func (e *OutsideSchemaError) Unwrap() error { return e.Cause }

// NewerContentError is ErrDocNewerContent with the refusal that names the element. treeOf and
// documentMarkdown classify a document's tree by it where they read or render it, as they do an
// OutsideSchemaError, so every route answers it alike. An operation that would repair a tree
// outside the schema refuses it as it refuses any other error.
type NewerContentError struct {
	Cause error
	// Elements names the elements this build does not know (pmdoc.UnknownElements), as data: a
	// caller records what the document holds without recording Cause, whose message carries
	// whatever the chain that answered the request wrapped it in, the caller's own identity
	// among it. newerContent fills it wherever this error is made.
	Elements []string
}

// newerContent is cause, a refusal of an element this build does not know, as the error every
// route answers DOC_NEWER_CONTENT, naming those elements as data.
func newerContent(cause error) *NewerContentError {
	return &NewerContentError{Cause: cause, Elements: pmdoc.UnknownElements(cause)}
}

func (e *NewerContentError) Error() string {
	return ErrDocNewerContent.Error() + " (" + e.Cause.Error() + ")"
}

// Is makes it ErrDocNewerContent alone: not ErrDocSchema or ErrDocOutsideSchema, which a repair
// answers.
func (e *NewerContentError) Is(target error) bool { return target == ErrDocNewerContent }

func (e *NewerContentError) Unwrap() error { return e.Cause }

// documentSchemaError classifies err from reading, rendering or walking the tree a document holds -
// a walk inside a write's transaction included, since a peer can have deepened that tree past the
// schema's depth bound after the write read it: a refusal of an element this build does not know
// is a NewerContentError, any other schema refusal is an OutsideSchemaError, and any other error is
// returned as it is.
func documentSchemaError(err error) error {
	if err == nil || errors.Is(err, ErrDocOutsideSchema) || errors.Is(err, ErrDocNewerContent) {
		return err
	}
	if errors.Is(err, pmdoc.ErrUnknownElement) {
		return newerContent(err)
	}
	if errors.Is(err, ErrDocSchema) || errors.Is(err, pmdoc.ErrSchema) {
		return &OutsideSchemaError{Cause: err}
	}
	return err
}

// producedSchemaError is err from reading or rendering a tree an operation has just written: a
// schema refusal there is the operation's fault, not the stored document's, so it is a plain
// ErrDocSchema that no route answers as a repair.
func producedSchemaError(err error) error {
	var outside *OutsideSchemaError
	if errors.As(err, &outside) {
		return fmt.Errorf("%w: the write left it outside: %v", ErrDocSchema, outside.Cause)
	}
	return err
}

// ErrDocumentTooLarge is the refusal of a write that would leave a document larger than the server
// stores: past what one upload of it may hold (refuseGrowth), with a live state ygo could not decode
// (refuseUndecodable), or holding more items than one document update can store (ygo's cap of
// 1,048,576, maxUpdateItems). It is served as 413 CAP_EXCEEDED, as markdown making more elements
// than one write may (pmdoc.ErrTooManyElements) is.
var ErrDocumentTooLarge = errors.New("document too large to store")

// IsTooLarge reports a refusal of a write too large to store: markdown making more elements than
// one write may (pmdoc.ErrTooManyElements), or a document larger than the server stores
// (ErrDocumentTooLarge). Every route serves it as 413 CAP_EXCEEDED in its own words, which say
// what to shorten.
func IsTooLarge(err error) bool {
	return errors.Is(err, ErrDocumentTooLarge) || errors.Is(err, pmdoc.ErrTooManyElements)
}

// wrapUnlessTooLarge is err behind context, which names the write that failed, unless err refuses a
// write too large to store (IsTooLarge), which reaches its route in the bound's own words.
func wrapUnlessTooLarge(err error, context string) error {
	if IsTooLarge(err) {
		return err
	}
	return fmt.Errorf("%s: %w", context, err)
}

// parseInput parses markdown a caller writes that replaces no live document: a new document's
// first text, or the empty text a delete splices. Text an insert or an accept writes into a
// document is parseFragmentInput's.
func parseInput(markdown string) (*pmdoc.Node, error) {
	return parseReplacing(nil, markdown)
}

// parseFragmentInput parses text written into live, the document as the write found it - an
// insert's, a replace's `with`, or an accepted suggestion's - where a leading `---` is a rule
// rather than front matter, except that a closed front-matter block is front matter where the
// text lands at the document's start (pmdoc.ParseFragmentHolding). The text may hold an element
// this build reads but cannot create yet where live holds one already, as an upload of the whole
// document may, and is refused one live holds none of. A block id the text repeats is refused, as
// parseInput refuses it. Its tables' short rows are padded on budget, which the write's other
// markdown shares.
func parseFragmentInput(markdown string, opensDocument bool, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentHolding(markdown, opensDocument, budget, live))
}

// opensDocument reports whether text written at position lands where the document begins: before
// its first block, or at the start of the text of a first block that is a top-level textblock.
func opensDocument(tree *pmdoc.Node, position int) bool {
	if position == 0 {
		return true
	}
	// Only position 1 can be the start of a first top-level textblock's text, and reading the
	// textblock walks the document, which every replace would pay for otherwise.
	if position != 1 {
		return false
	}
	at, ok := pmdoc.ContainingTextblock(tree, position)
	return ok && len(at.Ancestors) == 1
}

// parseReplacing parses markdown a caller writes over live, the document it replaces whole (nil
// for none), refusing a block id the markdown repeats that live does not already repeat
// (pmdoc.ParseForWrite).
func parseReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	tree, _, err := parseWrittenReplacing(live, markdown)
	return tree, err
}

// parseWrittenReplacing is parseReplacing with the read-back of the markdown the parse already
// made (pmdoc.ParseWritten), which a write that stores that markdown and reads it again shares
// rather than parsing it a second time (Ledger.ReadBackOf). The tree it returns is the parse's
// as an upload is taken (asUploaded), so the read-back stands for what this write stores only
// where the two render alike, which its caller compares markdown for.
func parseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, pmdoc.WrittenReadBack, error) {
	parsed, read, err := pmdoc.ParseWritten(markdown, live)
	tree, err := writtenInput(markdown, parsed, err)
	if err != nil {
		return nil, pmdoc.WrittenReadBack{}, err
	}
	return tree, read, nil
}

// writtenInput is parsed, the tree pmdoc.ParseWritten or pmdoc.ParseWrittenAsReplacement made of
// markdown, as a write takes it, or the write's refusal of parseErr, that parse's own: the ask
// rule's where the parse refused a rendering that does not read back and the markdown holds an
// ask that breaks its content rule (askRefusalInstead), and otherwise uploadedInput's.
// parseWrittenReplacing serves every write, and ReplacementRendering the most permissive
// replacement's answer.
func writtenInput(markdown string, parsed *pmdoc.Node, parseErr error) (*pmdoc.Node, error) {
	// The ask rule reads the parse's own refusal, before uploadedInput names it the caller's
	// (ErrInvalidMarkdown), since that naming does not carry the refusal it wraps.
	if ask := askRefusalInstead(markdown, parseErr); ask != parseErr {
		return nil, ask
	}
	return uploadedInput(parsed, parseErr)
}

// askRefusalInstead is err, or the refusal of an ask written with its options and no question
// where err is the refusal of the rendering this document would be stored as: one that reads back
// as another document (pmdoc.ErrMisreadRendering) or that no reader reads at all
// (pmdoc.ErrRenderingRefused). The renderer writes such an ask's empty paragraphs as nothing
// (both parsers read one back), so markdown writing two of them renders to one the read-back
// cannot match, and the write is refused for the rendering rather than for the ask. The author's
// fault is the ask, so it is named: this reads the markdown again without the read-back check and
// returns the ask rule's own refusal when it has one.
func askRefusalInstead(markdown string, err error) error {
	if !errors.Is(err, pmdoc.ErrMisreadRendering) && !errors.Is(err, pmdoc.ErrRenderingRefused) {
		return err
	}
	tree, parseErr := pmdoc.Parse(markdown)
	if parseErr != nil {
		return err
	}
	if ask := pmdoc.AskWrittenContentError(tree); ask != nil {
		return &ErrInvalidAskBlock{Reason: ask}
	}
	return err
}

// uploadedInput is a tree parsed from caller markdown as an upload is taken (asUploaded). A
// refusal the schema makes of the markdown is ErrInvalidMarkdown, the caller's to fix.
func uploadedInput(tree *pmdoc.Node, err error) (*pmdoc.Node, error) {
	if err != nil {
		if errors.Is(err, pmdoc.ErrSchema) {
			return nil, fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
		}
		return nil, err
	}
	return asUploaded(tree), nil
}

// asUploaded is a copy of tree as an upload is taken: without anchor marks, and without any
// server-owned typed-block attribute, since the server owns those (pmdoc.StripServerOwnedAttrs).
func asUploaded(tree *pmdoc.Node) *pmdoc.Node {
	out := pmdoc.StripAnchorMarks(tree)
	pmdoc.StripServerOwnedAttrs(out)
	return out
}

// encodeDocumentTree writes tree into a fresh document and returns the first durable update for
// callers that create or rebuild a document outside a live room.
func encodeDocumentTree(tree *pmdoc.Node) ([]byte, error) {
	return encodeDocumentTreeHolding(tree, nil, nil)
}

// encodeDocumentTreeHolding is encodeDocumentTree for a tree whose content the document holds
// already as held (pmdoc.UpdateHolding), with margin, the margin records the document keeps, in
// its marks map under their keys, in the order of the keys. A rebuild from the latest saved
// version puts back what that version holds, an element this build may not create yet among it,
// and an upload's rebuild (rebuildUpload) puts back the tree and the margin its fork holds. held
// and margin nil are encodeDocumentTree.
func encodeDocumentTreeHolding(tree, held *pmdoc.Node, margin map[string]any) ([]byte, error) {
	return encodeFragmentTreeHolding(tree, held, fragmentName, margin)
}

// encodeFragmentTree is encodeDocumentTreeHolding into the fragment named fragment of the fresh
// document with no margin records: a room's own (fragmentName), or a document's first text in its
// fragment of its issue room (SeedText), which the room's state takes beside its other fragments.
func encodeFragmentTree(tree, held *pmdoc.Node, fragment string) ([]byte, error) {
	return encodeFragmentTreeHolding(tree, held, fragment, nil)
}

// encodeFragmentTreeHolding is encodeDocumentTreeHolding into the fragment named fragment of the
// fresh document.
func encodeFragmentTreeHolding(tree, held *pmdoc.Node, fragment string, margin map[string]any) ([]byte, error) {
	doc := crdt.New()
	written := doc.GetXmlFragment(fragment)
	marks := doc.GetMap(marksMapName)
	if err := doc.TransactE(func(transaction *crdt.Transaction) error {
		for _, key := range slices.Sorted(maps.Keys(margin)) {
			marks.Set(transaction, key, margin[key])
		}
		return pmdoc.UpdateHolding(transaction, written, tree, held)
	}); err != nil {
		return nil, err
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil), nil
}

// errDocUnloaded is returned for a room whose live document is not resident (evicted, or never
// warmed). Callers that can reload do so; nothing dereferences a nil document.
var errDocUnloaded = errors.New("document is not loaded")

// treeOf reads the tree doc holds. A tree outside the Proof schema is an OutsideSchemaError: an
// operation that reads a tree it has just written takes that back with producedSchemaError.
func treeOf(doc *crdt.Doc) (*pmdoc.Node, error) {
	return treeOfFragment(doc, fragmentName)
}

// treeOfFragment is treeOf of doc's fragment named fragment: a room's own (fragmentName), or a
// document's fragment of its issue room (fragmentOf).
func treeOfFragment(doc *crdt.Doc, fragment string) (*pmdoc.Node, error) {
	if doc == nil {
		return nil, errDocUnloaded
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment(fragment))
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return tree, nil
}

// treeOfUnshared is treeOf for a document nothing else reads or writes while the call runs - a
// write transaction's fork, read on the request goroutine that holds it (readForkTree, startTree),
// and a room's replica, read by a holder of its mu, the only holders of which read or write it
// (Service.treePoint) - which it reads through pmdoc.ReadUnshared, without ygo's ToDelta, and hands
// back validated once (pmdoc.ValidDocument), so the renders and reads that follow do not validate
// it again.
func treeOfUnshared(doc *crdt.Doc) (pmdoc.ValidDocument, error) {
	return treeOfFragmentUnshared(doc, fragmentName)
}

// treeOfFragmentUnshared is treeOfUnshared of doc's fragment named fragment (treeOfFragment).
func treeOfFragmentUnshared(doc *crdt.Doc, fragment string) (pmdoc.ValidDocument, error) {
	if doc == nil {
		return pmdoc.ValidDocument{}, errDocUnloaded
	}
	valid, err := pmdoc.ReadUnshared(doc.GetXmlFragment(fragment))
	if err != nil {
		return pmdoc.ValidDocument{}, documentSchemaError(err)
	}
	return valid, nil
}

func treeOfTransaction(txn *crdt.Transaction, fragment *crdt.YXmlFragment) (*pmdoc.Node, error) {
	if fragment == nil {
		return nil, errDocUnloaded
	}
	tree, err := pmdoc.ReadInTransaction(txn, fragment)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return tree, nil
}

// rewriteLive rewrites doc's tree in one transaction tagged with origin. edit is handed the tree as
// it stands, read inside that transaction, which holds the document's lock, and reports whether it
// changed the tree; only a changed tree is written. A repair computed on a tree read before the
// transaction and written back would revert whatever another writer wrote after that read
// (LEGION-479). It returns the tree as the transaction left it; whether the transaction changed the
// document is the update ygo emits for it, or its absence.
func rewriteLive(doc *crdt.Doc, origin any, edit func(live *pmdoc.Node) bool) (*pmdoc.Node, error) {
	return rewriteFragment(doc, fragmentName, origin, edit)
}

// rewriteFragment is rewriteLive of doc's fragment named fragment (treeOfFragment).
func rewriteFragment(doc *crdt.Doc, name string, origin any, edit func(live *pmdoc.Node) bool) (*pmdoc.Node, error) {
	fragment := doc.GetXmlFragment(name)
	var live *pmdoc.Node
	err := doc.TransactE(func(transaction *crdt.Transaction) error {
		var readErr error
		if live, readErr = treeOfTransaction(transaction, fragment); readErr != nil {
			return readErr
		}
		if !edit(live) {
			return nil
		}
		return pmdoc.Update(transaction, fragment, live)
	}, origin)
	if err != nil {
		return nil, err
	}
	return live, nil
}

// fragmentOf is the fragment of room's Yjs document that artifactID's document is held in: the
// room's own fragment (fragmentName) where artifactID is the room itself, and the fragment named by
// artifactID where it is a document an issue room holds.
func fragmentOf(room roomID, artifactID string) string {
	if room.isDocument(artifactID) {
		return fragmentName
	}
	return artifactID
}

// roomLayout is the documents an issue room holds a fragment of, by artifact id, in the order the
// room renders them after the tree artifact's own fragment: verification-md, plan-md, the spec,
// then every other document in the order it was created (issueOpen reads it), which is the order
// a conversion writes them in, so the tuples the room's index pass writes rise in that order. A
// room that is its own document, and an issue room no document has joined, renders its own
// fragment alone, and its layout is empty.
type roomLayout []string

// fragments is every fragment of the room's Yjs document the room's rendering reads, in order.
func (l roomLayout) fragments() []string {
	return append(append(make([]string, 0, len(l)+1), fragmentName), l...)
}

// documents is the document each fragment of the room holds, beside fragments: room itself for
// its own fragment, then each document the layout names.
func (l roomLayout) documents(room string) []string {
	return append(append(make([]string, 0, len(l)+1), room), l...)
}

// blockDocuments is the document that holds each block of tree, a tree of room read over the
// layout's fragments (treeOfFragments), whose top-level blocks counts parts out fragment by
// fragment: every block of a fragment's top-level block, by id, with the artifact id of the
// document whose fragment holds it, where that document is not the room itself. A room that is its
// own document answers nil, and so does a tree whose counts do not part its blocks, which is no
// tree of this room.
func (l roomLayout) blockDocuments(room string, tree *pmdoc.Node, counts []int) map[string]string {
	if len(l) == 0 || tree == nil || len(counts) != len(l)+1 {
		return nil
	}
	total := 0
	for _, count := range counts {
		total += count
	}
	if total != len(tree.Children) {
		return nil
	}
	documents := map[string]string{}
	next := 0
	for fragment, count := range counts {
		blocks := tree.Children[next : next+count]
		next += count
		if fragment == 0 {
			continue
		}
		for _, block := range blocks {
			pmdoc.Walk(block, func(node *pmdoc.Node) bool {
				if id, _ := node.Attrs[pmdoc.BlockIDAttr].(string); id != "" {
					if _, held := documents[id]; !held {
						documents[id] = l[fragment-1]
					}
				}
				return true
			})
		}
	}
	return documents
}

// parts is tree, a tree of the room read over the layout's fragments, parted into each fragment's
// own document, beside documents(room): the top-level blocks counts gives each
// fragment, under tree's own type and attributes. It answers nil for a tree whose counts do not
// part its blocks, which is no tree of this room, and for a room that is its own document.
func (l roomLayout) parts(tree *pmdoc.Node, counts []int) []*pmdoc.Node {
	if len(l) == 0 || tree == nil || len(counts) != len(l)+1 {
		return nil
	}
	parts := make([]*pmdoc.Node, len(counts))
	next := 0
	for index, count := range counts {
		if next+count > len(tree.Children) {
			return nil
		}
		parts[index] = &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs, Children: tree.Children[next : next+count : next+count]}
		next += count
	}
	if next != len(tree.Children) {
		return nil
	}
	return parts
}

// renderFragment is the rendering of one fragment's part of an issue room (roomLayout.parts):
// the markdown a version of that fragment's document holds and each block's range in it. A
// fragment that holds no block renders as no text, as a document created empty is stored.
func renderFragment(part *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	if len(part.Children) == 0 {
		return "", nil, nil
	}
	return renderTreeWithOffsets(part)
}

// fragmentsText is the text an issue room's pass indexes (indexRoom) and the range of each of its
// blocks in it: each fragment's own rendering (renderFragment), markdowns, laid end to end in the
// room's order, with that fragment's block ranges, offsets, moved by the length of the renderings
// before it. So a block's text value, its document_block_texts row, its text_sha256 and its excerpt
// are its slice of its own fragment's rendering, the bytes its document's version stores, and not
// its slice of the room's joined rendering, which differs at a fragment's edge: there a list after
// the fragment before's list of the same kind takes the other marker, and a rule opening the
// fragment is written `---` where the fragment's own rendering may write `***`. No block spans two
// fragments, so the blocks still nest as in the joined rendering. A
// fragment that renders as no text holds no block: a document created empty, whose version holds
// no text, or the tree artifact's own fragment before anything is written into the issue, holds the
// empty paragraph an editor bound to it needs, as a document that renders as no text holds no block
// in a room of its own. Every pass that indexes an issue room takes its text through here
// (indexDocumentInRoom, indexOwedRoom, settlement.commitRoomVersions), each from the renderings of
// the fragments it already made, so no pass indexes a block another drops.
func fragmentsText(markdowns []string, offsets [][]pmdoc.BlockOffset) (string, []pmdoc.BlockOffset) {
	length, blocks := 0, 0
	for index, markdown := range markdowns {
		if markdown != "" {
			length, blocks = length+len(markdown), blocks+len(offsets[index])
		}
	}
	var text strings.Builder
	text.Grow(length)
	laid := make([]pmdoc.BlockOffset, 0, blocks)
	for index, markdown := range markdowns {
		if markdown == "" {
			continue
		}
		start := text.Len()
		text.WriteString(markdown)
		for _, offset := range offsets[index] {
			offset.From, offset.To = offset.From+start, offset.To+start
			laid = append(laid, offset)
		}
	}
	return text.String(), laid
}

// joinFragments is the one document the trees of a room's fragments render as, in order: a
// document holding every fragment's top-level blocks after the fragment before's, and how many
// each fragment holds. Every tree is a document of the fragment it was read from.
func joinFragments(trees []*pmdoc.Node) (*pmdoc.Node, []int) {
	counts := make([]int, len(trees))
	total := 0
	for index, tree := range trees {
		counts[index] = len(tree.Children)
		total += counts[index]
	}
	children := make([]*pmdoc.Node, 0, total)
	for _, tree := range trees {
		children = append(children, tree.Children...)
	}
	return &pmdoc.Node{Type: trees[0].Type, Attrs: trees[0].Attrs, Children: children}, counts
}

// readFragments reads each fragment of doc that fragments names through read and joins them
// (joinFragments). One fragment is read as it stands, with no counts. Of an issue room's
// fragments, one that holds nothing - the tree artifact's own fragment before anything is written
// into the issue, a converted document with no text - holds no block and is not read, since the
// schema reads a document with no block as none.
func readFragments(doc *crdt.Doc, fragments []string, read func(*crdt.YXmlFragment) (*pmdoc.Node, error)) (*pmdoc.Node, []int, error) {
	if doc == nil {
		return nil, nil, errDocUnloaded
	}
	if len(fragments) == 1 {
		fragment := doc.GetXmlFragment(fragments[0])
		// A converted document whose fragment of its issue room holds nothing has no tree, as a
		// document with no stored state has none.
		if fragments[0] != fragmentName && fragment.Len() == 0 {
			return nil, nil, nil
		}
		tree, err := read(fragment)
		return tree, nil, err
	}
	trees := make([]*pmdoc.Node, len(fragments))
	for index, name := range fragments {
		fragment := doc.GetXmlFragment(name)
		if fragment.Len() == 0 {
			trees[index] = &pmdoc.Node{Type: "doc"}
			continue
		}
		tree, err := read(fragment)
		if err != nil {
			return nil, nil, err
		}
		trees[index] = tree
	}
	tree, counts := joinFragments(trees)
	return tree, counts, nil
}

// treeOfFragments is treeOf over the fragments fragments names, joined into one document as a
// room's rendering reads them (joinFragments), with how many top-level blocks each holds: one
// fragment for a read of one document, a room's layout for a read of the room. A fragment outside
// the Proof schema is the document's OutsideSchemaError, as treeOf makes it.
func treeOfFragments(doc *crdt.Doc, fragments []string) (*pmdoc.Node, []int, error) {
	return readFragments(doc, fragments, func(fragment *crdt.YXmlFragment) (*pmdoc.Node, error) {
		tree, err := pmdoc.Read(fragment)
		if err != nil {
			return nil, documentSchemaError(err)
		}
		return tree, nil
	})
}

// treeOfFragmentsUnshared is treeOfFragments for a document only its caller reads or writes while
// the call runs (treeOfUnshared), each fragment read through pmdoc.ReadUnshared.
func treeOfFragmentsUnshared(doc *crdt.Doc, fragments []string) (*pmdoc.Node, []int, error) {
	return readFragments(doc, fragments, func(fragment *crdt.YXmlFragment) (*pmdoc.Node, error) {
		valid, err := pmdoc.ReadUnshared(fragment)
		if err != nil {
			return nil, documentSchemaError(err)
		}
		return valid.Node(), nil
	})
}

// rewriteRoom is rewriteLive over every fragment of a room's layout: edit is handed the room's
// tree as it stands, read inside one transaction that holds the document's lock, joined as the
// room renders it (joinFragments), with how many top-level blocks each fragment holds of it, and
// each fragment takes back its own top-level blocks of the tree the edit left. An edit that changed
// how many top-level blocks the room holds cannot be parted back into its fragments, and is
// refused, writing nothing. A room that is its own document is rewriteLive's, whose edit is handed
// no counts. It returns the tree as the transaction left it, with each fragment's count.
func rewriteRoom(doc *crdt.Doc, layout roomLayout, origin any, edit func(live *pmdoc.Node, counts []int) bool) (*pmdoc.Node, []int, error) {
	if len(layout) == 0 {
		tree, err := rewriteLive(doc, origin, func(live *pmdoc.Node) bool { return edit(live, nil) })
		return tree, nil, err
	}
	names := layout.fragments()
	fragments := make([]*crdt.YXmlFragment, len(names))
	for index, name := range names {
		fragments[index] = doc.GetXmlFragment(name)
	}
	var live *pmdoc.Node
	var counts []int
	err := doc.TransactE(func(transaction *crdt.Transaction) error {
		trees := make([]*pmdoc.Node, len(fragments))
		for index, fragment := range fragments {
			if fragment.Len() == 0 {
				trees[index] = &pmdoc.Node{Type: "doc"}
				continue
			}
			tree, readErr := treeOfTransaction(transaction, fragment)
			if readErr != nil {
				return readErr
			}
			trees[index] = tree
		}
		live, counts = joinFragments(trees)
		if !edit(live, counts) {
			return nil
		}
		total := 0
		for _, count := range counts {
			total += count
		}
		if total != len(live.Children) {
			return fmt.Errorf("%w: a repair of an issue room changed how many top-level blocks it holds, from %d to %d, which no fragment of the room takes back", ErrDocSchema, total, len(live.Children))
		}
		next := 0
		for index, fragment := range fragments {
			part := &pmdoc.Node{Type: live.Type, Attrs: live.Attrs, Children: live.Children[next : next+counts[index] : next+counts[index]]}
			next += counts[index]
			// A fragment that held nothing holds nothing still, and is left as it is.
			if counts[index] == 0 {
				continue
			}
			if err := pmdoc.Update(transaction, fragment, part); err != nil {
				return err
			}
		}
		return nil
	}, origin)
	if err != nil {
		return nil, nil, err
	}
	return live, counts, nil
}

// renderRoomForUpdate is renderDocumentForUpdate over every fragment of a room's layout, joined as
// the room renders them (joinFragments), each read without pmdoc.Read's deep copy
// (readFragmentForRendering): the update observer's render of an issue room, whose replica it
// reads under the replica's lock.
func renderRoomForUpdate(doc *crdt.Doc, layout roomLayout) (string, *pmdoc.Node, *pmdoc.Layout, error) {
	tree, _, err := readFragments(doc, layout.fragments(), readFragmentForRendering)
	if err != nil {
		return "", nil, nil, err
	}
	markdown, _, rendered, err := documentRenderingWithLayout(tree)
	return markdown, tree, rendered, err
}

func renderTree(tree *pmdoc.Node) (string, error) {
	markdown, _, err := renderTreeWithOffsets(tree)
	return markdown, err
}

// renderTreeWithOffsets is renderTree with each identified block's byte range in the markdown,
// which the same render records, so a write that stores the rendering indexes its blocks and cuts
// its mentions' excerpts (indexDocument) from it rather than rendering the tree again for them.
func renderTreeWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	if err != nil {
		return "", nil, renderTreeError(err)
	}
	return markdown, offsets, nil
}

// renderTreeWithLayout is renderTreeWithOffsets recording the rendering's pmdoc.Layout as well,
// from the same render: for a write that hands the operation it writes through the rendering it
// made of the tree it wrote, which a warm operation offers the room's update observer, whose
// replica splices later updates into the layout beside the markdown (writtenRendering,
// renderedReplica.keep).
func renderTreeWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(markdown)
	if err != nil {
		return "", nil, nil, renderTreeError(err)
	}
	return markdown, offsets, layout, nil
}

// renderTreeError is what a render of a tree a write parsed answers for err: a tree the renderer
// refuses is that write's own refusal (ErrDocSchema), where a tree read from a document is the
// document's (documentSchemaError).
func renderTreeError(err error) error {
	if errors.Is(err, pmdoc.ErrSchema) {
		return fmt.Errorf("%w: %v", ErrDocSchema, err)
	}
	return err
}

// documentMarkdown renders a tree treeOf read from a document, so a tree only the renderer refuses
// is that document's OutsideSchemaError, as treeOf makes one the reader refuses.
func documentMarkdown(tree *pmdoc.Node) (string, error) {
	markdown, _, err := documentMarkdownWithOffsets(tree)
	return markdown, err
}

// documentMarkdownWithOffsets is documentMarkdown with each identified block's byte range, from the
// same render.
func documentMarkdownWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

// documentRenderingWithLayout is documentMarkdownWithOffsets that records the rendering's
// pmdoc.Layout as well, from the same render, for a rendering the room's replica may keep and
// splice a changed block into later (renderedReplica.updateChangesMarkdown).
func documentRenderingWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(markdown)
	return markdown, offsets, layout, documentSchemaError(err)
}

// replicaRenderingOf is tree's rendering as a room's replica keeps one (replicaRendering): the
// markdown and the layout recorded with it, rendered once (documentRenderingWithLayout). A tree
// that does not render has none, and the rendering's error, a document outside the schema among
// them.
func replicaRenderingOf(tree *pmdoc.Node) (*replicaRendering, error) {
	markdown, _, layout, err := documentRenderingWithLayout(tree)
	if err != nil {
		return nil, err
	}
	return &replicaRendering{markdown: markdown, layout: layout}, nil
}

// documentRenderingValidWithLayout is documentRenderingWithLayout of a tree readForkTree already
// validated, which the render then does not validate again (pmdoc.ValidDocument.RenderWithLayout).
func documentRenderingValidWithLayout(tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := tree.RenderWithLayout()
	countDocumentRender(markdown)
	return markdown, offsets, layout, documentSchemaError(err)
}

// documentMarkdownValid is documentMarkdown of a tree readForkTree already validated, which the
// render then does not validate again (pmdoc.ValidDocument.RenderWithBlockOffsets).
func documentMarkdownValid(tree pmdoc.ValidDocument) (string, error) {
	markdown, _, err := documentMarkdownValidWithOffsets(tree)
	return markdown, err
}

// documentMarkdownValidWithOffsets is documentMarkdownWithOffsets of a validated tree.
func documentMarkdownValidWithOffsets(tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := tree.RenderWithBlockOffsets()
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

// renderDocument is what doc renders now, or the error that stopped it being read or rendered.
func renderDocument(doc *crdt.Doc) (string, error) {
	tree, err := treeOf(doc)
	if err != nil {
		return "", err
	}
	return documentMarkdown(tree)
}

// readFragmentForRendering is the tree fragment holds, read without pmdoc.Read's deep copy
// (pmdoc.ReadForRendering), for the two renders that read a room's live fragment:
// renderDocumentForUpdate and renderFragmentMarkdown. A nil fragment is a document that is not
// loaded, and a tree the reader refuses is that document's schema error (documentSchemaError).
func readFragmentForRendering(fragment *crdt.YXmlFragment) (*pmdoc.Node, error) {
	if fragment == nil {
		return nil, errDocUnloaded
	}
	tree, err := pmdoc.ReadForRendering(fragment)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return tree, nil
}

// renderDocumentForUpdate is renderDocument of the document whose fragment is fragment, read
// without pmdoc.Read's deep copy (readFragmentForRendering), recording the rendering's layout from
// the same render: for the update observer's render, which runs the render and discards the tree
// before releasing the replica's lock (renderedReplica.updateChangesMarkdown), so nothing retains
// the tree past this call to alias a later reader - a caller that reads tree past the call (the
// ask blocks updateChangesMarkdown hands classify, walked before the lock is released) aliases
// none of it by doing so, since tree itself, not a copy of it, is what the caller walks.
func renderDocumentForUpdate(fragment *crdt.YXmlFragment) (string, *pmdoc.Node, *pmdoc.Layout, error) {
	tree, err := readFragmentForRendering(fragment)
	if err != nil {
		return "", nil, nil, err
	}
	markdown, _, layout, err := documentRenderingWithLayout(tree)
	return markdown, tree, layout, err
}

// renderFragmentMarkdown is renderDocumentForUpdate's read and render without its layout and
// without its tree: what fragment renders now, for the measures that compare one rendering with
// another and keep neither's blocks - a live write's shadow (roomShadow.renderLocked) and the
// fold of a document's stored updates (renderStoredFold) - which pmdoc.RenderWithLayout would
// hand a pmdoc.Layout each has nothing to do with.
func renderFragmentMarkdown(fragment *crdt.YXmlFragment) (string, error) {
	tree, err := readFragmentForRendering(fragment)
	if err != nil {
		return "", err
	}
	return documentMarkdown(tree)
}

// snapshotDocument copies doc's state as of one moment. Encoding it takes the document's lock, which
// every peer update and service write holds while it applies, so the copy is never a tree half
// way through a write - which a direct walk of a resident room's live tree can read, since the
// walk takes no lock (sjawhar/ygo v1.55.1-sami.2, crdt/yxml.go:351-367) - and nothing writes the
// copy.
func snapshotDocument(doc *crdt.Doc) (*crdt.Doc, error) {
	snapshot := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(snapshot, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		return nil, fmt.Errorf("copy live document: %w", err)
	}
	return snapshot, nil
}

// newDocumentCopy is newCappedDocumentCopy at maxUpdateItems, for a decode that runs for no
// instance with a cap of its own below it.
func newDocumentCopy(options ...crdt.DocOption) *crdt.Doc {
	return newCappedDocumentCopy(maxUpdateItems, options...)
}

// newCappedDocumentCopy builds a fresh document for replay at the instance's pending-queue cap:
// a copy of its room decodes what that instance decodes and refuses what it would refuse. The
// cap follows the instance (newRoomServer, loadTree, replica); other callers use newDocumentCopy.
// See maxUpdateItems for the production and protocol caps.
//
// Every copy replays without ygo's format cleanup (crdt.WithFormatCleanup), which follows each
// remote apply that changes formatted text with a commit of its own: every update a copy applies
// is one the room committed, and every cleanup the room made is already among them (the room's own
// repairs and sweeps are local commits, which never clean up; a write's publish and a browser's
// update reach the room as remote applies, and the cleanup either makes is stored), so a copy that
// cleaned up would hold a state the room never held - and a compaction that folded such a copy
// would store it. A write's fork commits its own writes locally, which never clean up.
func newCappedDocumentCopy(maxPending int, options ...crdt.DocOption) *crdt.Doc {
	return crdt.New(documentCopyOptions(maxPending, options...)...)
}

// documentCopyOptions is what newCappedDocumentCopy builds a copy with, for a caller that needs
// the options rather than a document built from them: a write's fork, which is built from them
// both by decoding a state into a new document (buildFork) and by cloning the room's replica
// (Service.forkPoint), and the two must be the same document (forkOptions).
func documentCopyOptions(maxPending int, options ...crdt.DocOption) []crdt.DocOption {
	return append(options, crdt.WithMaxPendingItems(maxPending), crdt.WithFormatCleanup(false))
}

// emptyUpdateV1 is the V1 encoding of no structs and no delete ranges. ygo logs it beside Parked
// for a commit that kept only parked bytes, and calls no OnUpdate for that commit
// (crdt.LoggedUpdate).
var emptyUpdateV1 = crdt.EncodeStateAsUpdateV1(crdt.New(), nil)

// forkTreeCounts counts the trees read off a write transaction's fork, and the reads that taking
// the write's rendering in place of one avoided, so a test can assert that a write reads its fork
// no more often than it means to, and a measurement build can report how often the read is
// avoided. The service keeps one (Service.forkTrees). Nothing in the service reads them.
type forkTreeCounts struct {
	// read counts the trees read off a write transaction's fork (readForkTree): an operation's
	// reads before and after its write (applyLive), a margin write's read when the write holds no
	// rendering of its fork (applyMargin), and the reads joined to the transaction (docTree,
	// heldTree, captureWrite).
	read atomic.Uint64
	// renderingReused counts the margin writes (applyMargin) and the joined reads that took the
	// write's rendering in place of reading the fork (reuseRendering), each a fork read avoided.
	renderingReused atomic.Uint64
}

// listResident lists value under live, a room's resident document, in listing until live is
// collected: the key holds live weakly, so the listing never keeps an evicted room's document
// alive, and the entry goes once that document is collected, unless the listing went first.
func listResident(listing *sync.Map, live *crdt.Doc, value any) {
	key := weak.Make(live)
	listing.Store(key, value)
	// The cleanup holds the listing weakly because runtime.AddCleanup keeps a cleanup's closure
	// alive for as long as the object it is attached to, and every listing here is a field of the
	// service (Service.instances, Service.replicas), which reaches every resident room document
	// through ygo's room table: a closure holding the listing strongly would be a cycle through
	// live, which would then never be collected, and nor would anything it holds. The nil check
	// skips the delete only where the listing went first, and a listing that is gone has no entry
	// left to drop (dispatch://INFRA-1085).
	owner := weak.Make(listing)
	runtime.AddCleanup(live, func(key weak.Pointer[crdt.Doc]) {
		if listing := owner.Value(); listing != nil {
			listing.Delete(key)
		}
	}, key)
}
