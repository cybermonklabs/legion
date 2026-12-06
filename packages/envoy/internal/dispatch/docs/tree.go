package docs

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const fragmentName = "prosemirror"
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

// parseFragmentAsBase is markdown, text an edit writes into a document, read by the base reader
// (pmdoc.ParseFragmentAsBase) and taken as an upload is (asUploaded): the edit fallback's second
// tier's reading of the edit's text (pmdoc.FallBackMisread). The reader's refusal is answered as it
// is, never as ErrInvalidMarkdown (uploadedInput), so the fallback reads it as a refusal that ends
// the tier.
func parseFragmentAsBase(markdown string, opensDocument bool) (*pmdoc.Node, error) {
	base, err := pmdoc.ParseFragmentAsBase(markdown, opensDocument)
	if err != nil {
		return nil, err
	}
	return asUploaded(base), nil
}

// parseFragmentIntoAsBase is parseFragmentAsBase for markdown an insert writes inside a typed
// block of type parent, read as that block's content (pmdoc.ParseFragmentIntoAsBase), as the
// insert's own reading of it is (pmdoc.ParseFragmentInto).
func parseFragmentIntoAsBase(markdown, parent string) (*pmdoc.Node, error) {
	base, err := pmdoc.ParseFragmentIntoAsBase(markdown, parent)
	if err != nil {
		return nil, err
	}
	return asUploaded(base), nil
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
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	marks := doc.GetMap(marksMapName)
	if err := doc.TransactE(func(transaction *crdt.Transaction) error {
		for _, key := range slices.Sorted(maps.Keys(margin)) {
			marks.Set(transaction, key, margin[key])
		}
		return pmdoc.UpdateHolding(transaction, fragment, tree, held)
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
	if doc == nil {
		return nil, errDocUnloaded
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment(fragmentName))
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
	if doc == nil {
		return pmdoc.ValidDocument{}, errDocUnloaded
	}
	valid, err := pmdoc.ReadUnshared(doc.GetXmlFragment(fragmentName))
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
	fragment := doc.GetXmlFragment(fragmentName)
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

// fallBackEmailLinks is tree as a write stores it where the renderer cannot write tree so that it
// reads back (pmdoc.FallBackEmailLinks), and whether that is another tree: the tree of the first
// of the write path's tiers that gives one, which keeps tree's blocks, their ids and attributes,
// and takes the base's reading of the text where the rule's reading does not read back.
// rendered is tree's rendering where the caller has one, or "" for the fallback to render tree
// itself. The email rule reads an address only from text, and every address holds an `@`, so a
// tree whose text holds none (pmdoc.TextHoldsAt) is answered itself, with no render and no
// read-back. So is a tree whose rendering or read-back is refused, which is stored as it is: the
// version's own render meets the first. Any other error is pmdoc's bug, and is the error.
func fallBackEmailLinks(tree *pmdoc.Node, rendered string) (*pmdoc.Node, bool, error) {
	if !pmdoc.TextHoldsAt(tree) {
		return tree, false, nil
	}
	var fallen *pmdoc.Node
	var changed bool
	var err error
	if rendered != "" {
		fallen, changed, err = pmdoc.FallBackEmailLinksRendered(tree, rendered)
	} else {
		fallen, changed, err = pmdoc.FallBackEmailLinks(tree)
	}
	switch {
	case errors.Is(err, pmdoc.ErrSchema):
		return tree, false, nil
	case err != nil:
		return tree, false, err
	}
	return fallen, changed, nil
}

// versionedEmailLinks is rendered, a tree a version is about to store with its rendering, as the
// repair of its email links would leave it where no write gives the document that repair before
// the version: where the renderer cannot write the tree so that it reads back, the fallback's tree
// (fallBackEmailLinks), rendered again, with rendered's head; rendered itself otherwise. So the
// version's markdown, token and index name one tree. Its two callers are a settlement whose
// versioned tree is not the one it judged and repaired - read again after its writes, or one its
// live repair wrote nothing into (commitVersion) - and a version taken from the stored document
// with no write of its transaction (captureLiveTextAndAuthors).
func versionedEmailLinks(rendered renderedTree) (renderedTree, error) {
	fallen, changed, err := fallBackEmailLinks(rendered.tree, rendered.markdown)
	if err != nil || !changed {
		return rendered, err
	}
	markdown, offsets, err := renderTreeWithOffsets(fallen)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: fallen, markdown: markdown, offsets: offsets, head: rendered.head}, nil
}

// liveEmailLinksRepair is the settlement's live repair of a room's email links (commitRepairs),
// made on doc's tree as it stands in one transaction tagged with origin (rewriteLive): each link
// of remembered, the links the room's last live repair wrote (doc_live_repair_links), that a
// keystroke crossed is taken off (withoutCrossedLinks), and the tree left takes the fallback's
// tree where its own does not read back (fallBackEmailLinks), which reads that textblock again, so
// a crossed link's address is linked whole as the repair links it in the text as it now stands.
// wrote is set to the email links the repair wrote (writtenLinks), the links the next settlement
// takes as remembered. It writes nothing where neither changes the tree. Its caller decides from a
// read of its own whether the tree needs it (planRepairs), so a document that does not opens no
// transaction. A live write repairs its own fork from the tree it read already
// (liveOperation.repairEmailLinks).
func liveEmailLinksRepair(remembered []liveRepairLink, wrote *[]liveRepairLink) func(doc *crdt.Doc, origin any) error {
	return func(doc *crdt.Doc, origin any) error {
		var fallErr error
		_, err := rewriteLive(doc, origin, func(live *pmdoc.Node) bool {
			fallen, _, err := fallBackEmailLinks(withoutCrossedLinks(live, remembered), "")
			if err != nil || fallen == live {
				fallErr = err
				return false
			}
			*wrote = writtenLinks(live, fallen)
			*live = *fallen
			return true
		})
		if err != nil {
			return err
		}
		return fallErr
	}
}

// withoutCrossedLinks is tree with the link taken off each run of a textblock that remembered
// names, a run under a link to the remembered target in the textblock with the remembered block
// id, which a keystroke crossed: its text is no longer the target's whole address (a character
// typed inside it), or the address goes on past it (one typed right after it) - a character that
// continues an email's domain, a letter, a digit, `-` or `_`, or a `.` before one, follows it.
// A remembered link the tree no longer holds, or holds whole, takes nothing off, and no link
// remembered names none of is touched: a writer's link and one the editor made stay. It is tree
// itself where none comes off; only the textblocks it changes, and the blocks above them, are
// copies.
func withoutCrossedLinks(tree *pmdoc.Node, remembered []liveRepairLink) *pmdoc.Node {
	if len(remembered) == 0 {
		return tree
	}
	targets := map[string][]string{}
	for _, link := range remembered {
		targets[link.BlockID] = append(targets[link.BlockID], link.Target)
	}
	return withTextblocks(tree, func(textblock *pmdoc.Node) *pmdoc.Node {
		hrefs, ok := targets[blockID(textblock)]
		if !ok {
			return textblock
		}
		text := inlineText(textblock.Children)
		off := map[*pmdoc.Node]bool{}
		eachLinkRun(textblock.Children, func(from, to int, href string, run []*pmdoc.Node) {
			if slices.Contains(hrefs, href) && crossedLink(text, from, to, href) {
				for _, node := range run {
					off[node] = true
				}
			}
		})
		if len(off) == 0 {
			return textblock
		}
		children := make([]*pmdoc.Node, 0, len(textblock.Children))
		for _, node := range textblock.Children {
			if off[node] {
				node = &pmdoc.Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: withoutLinkMark(node.Marks), Children: node.Children}
			}
			if last := len(children) - 1; node.Type == "text" && last >= 0 && children[last].Type == "text" && sameMarkSet(children[last].Marks, node.Marks) {
				children[last] = &pmdoc.Node{Type: "text", Attrs: children[last].Attrs, Text: children[last].Text + node.Text, Marks: children[last].Marks}
				continue
			}
			children = append(children, node)
		}
		return &pmdoc.Node{Type: textblock.Type, Attrs: textblock.Attrs, Text: textblock.Text, Marks: textblock.Marks, Children: children}
	})
}

// crossedLink reports whether a link to href over text[from:to], a textblock's inline text,
// covers less or more than href's address, or stops where its address goes on (withoutCrossedLinks).
// A link to no mailto: URL is never crossed.
func crossedLink(text string, from, to int, href string) bool {
	const scheme = "mailto:"
	if len(href) < len(scheme) || !strings.EqualFold(href[:len(scheme)], scheme) {
		return false
	}
	if text[from:to] != href[len(scheme):] {
		return true
	}
	rest := text[to:]
	return len(rest) > 0 && (continuesDomain(rest[0]) || rest[0] == '.' && len(rest) > 1 && continuesDomain(rest[1]))
}

// continuesDomain reports whether c continues an email address's domain: an ASCII letter or
// digit, `-` or `_`.
func continuesDomain(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// writtenLinks is each email link after, the live repair's tree of before, holds that before does
// not hold over the same text in the same textblock: by the block id of its textblock, its text
// and its href. A textblock with no block id is passed over, since no later tree can be told to
// hold it.
func writtenLinks(before, after *pmdoc.Node) []liveRepairLink {
	var links []liveRepairLink
	var walk func(before, after *pmdoc.Node)
	walk = func(before, after *pmdoc.Node) {
		if before == after || before.Type != after.Type {
			return
		}
		if !isTextblockNode(after) {
			if len(before.Children) == len(after.Children) {
				for index, child := range after.Children {
					walk(before.Children[index], child)
				}
			}
			return
		}
		id := blockID(after)
		if id == "" {
			return
		}
		type run struct {
			from, to int
			href     string
		}
		held := map[run]bool{}
		eachLinkRun(before.Children, func(from, to int, href string, _ []*pmdoc.Node) { held[run{from, to, href}] = true })
		text := inlineText(after.Children)
		eachLinkRun(after.Children, func(from, to int, href string, _ []*pmdoc.Node) {
			if strings.HasPrefix(strings.ToLower(href), "mailto:") && !held[run{from, to, href}] {
				links = append(links, liveRepairLink{BlockID: id, Text: text[from:to], Target: href})
			}
		})
	}
	walk(before, after)
	return links
}

// changedTextblockIDs is the block id of each textblock of after, the tree a write over before
// leaves, that before holds otherwise or not at all under that id (pmdoc.Node.EqualWithBlockIDs),
// and of each textblock of before that after does not hold: the blocks whose live repair links
// the write drops (dropLiveRepairLinks). Only storable ids (storableAskBlockID) can name saved
// repair links; live ids holding U+0000 cannot occur in PostgreSQL's text or jsonb.
func changedTextblockIDs(before, after *pmdoc.Node) []string {
	held := map[string]*pmdoc.Node{}
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		if id := blockID(node); isTextblockNode(node) && storableAskBlockID(id) {
			held[id] = node
		}
		return true
	})
	var changed []string
	seen := map[string]bool{}
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		if id := blockID(node); isTextblockNode(node) && storableAskBlockID(id) {
			seen[id] = true
			if previous, ok := held[id]; !ok || !previous.EqualWithBlockIDs(node) {
				changed = append(changed, id)
			}
		}
		return true
	})
	for id := range held {
		if !seen[id] {
			changed = append(changed, id)
		}
	}
	return changed
}

// withTextblocks is node with each textblock under it what edit makes of it: node itself where
// edit answers each one itself, and otherwise a copy of each block above a textblock edit changed.
func withTextblocks(node *pmdoc.Node, edit func(textblock *pmdoc.Node) *pmdoc.Node) *pmdoc.Node {
	if isTextblockNode(node) {
		return edit(node)
	}
	var children []*pmdoc.Node
	for index, child := range node.Children {
		next := withTextblocks(child, edit)
		if next != child && children == nil {
			children = slices.Clone(node.Children)
		}
		if children != nil {
			children[index] = next
		}
	}
	if children == nil {
		return node
	}
	return &pmdoc.Node{Type: node.Type, Attrs: node.Attrs, Text: node.Text, Marks: node.Marks, Children: children}
}

// isTextblockNode reports whether node is a textblock, a block holding inline nodes: a paragraph,
// a heading or a code block.
func isTextblockNode(node *pmdoc.Node) bool {
	switch node.Type {
	case "paragraph", "heading", "code_block":
		return true
	}
	return false
}

// inlineText is the text of nodes, a textblock's inline nodes, each node that is no text one
// U+FFFC (inlineLength).
func inlineText(nodes []*pmdoc.Node) string {
	var text strings.Builder
	for _, node := range nodes {
		if node.Type == "text" {
			text.WriteString(node.Text)
		} else {
			text.WriteString("\uFFFC")
		}
	}
	return text.String()
}

// inlineLength is how much of a textblock's inline text (inlineText) node stands for.
func inlineLength(node *pmdoc.Node) int {
	if node.Type == "text" {
		return len(node.Text)
	}
	return len("\uFFFC")
}

// eachLinkRun calls visit with each longest run of nodes, a textblock's inline nodes, under one
// link href: its offsets in their inline text (inlineText), its href and its nodes.
func eachLinkRun(nodes []*pmdoc.Node, visit func(from, to int, href string, run []*pmdoc.Node)) {
	offset := 0
	for index := 0; index < len(nodes); {
		href := linkHrefOf(nodes[index])
		end, next := offset+inlineLength(nodes[index]), index+1
		for href != "" && next < len(nodes) && linkHrefOf(nodes[next]) == href {
			end += inlineLength(nodes[next])
			next++
		}
		if href != "" {
			visit(offset, end, href, nodes[index:next])
		}
		offset, index = end, next
	}
}

// linkHrefOf is the href of node's link mark, "" where it holds none.
func linkHrefOf(node *pmdoc.Node) string {
	for _, mark := range node.Marks {
		if mark.Type == "link" {
			href, _ := mark.Attrs["href"].(string)
			return href
		}
	}
	return ""
}

// withoutLinkMark is marks with no link mark, a slice of its own, or nil where none is left, as
// pmdoc.Read leaves a text node with no marks.
func withoutLinkMark(marks []pmdoc.Mark) []pmdoc.Mark {
	var out []pmdoc.Mark
	for _, mark := range marks {
		if mark.Type != "link" {
			out = append(out, mark)
		}
	}
	return out
}

// sameMarkSet reports whether a and b, two text nodes' marks in their one order, are the same:
// two that hold none are, nil or empty.
func sameMarkSet(a, b []pmdoc.Mark) bool {
	return len(a) == 0 && len(b) == 0 || reflect.DeepEqual(a, b)
}

// changesTextHoldingAt reports whether after, the tree a write over before leaves, holds a
// textblock whose own text holds an `@` (ownTextHoldsAt) and that before does not hold: no
// textblock of before under the same block id equals it (pmdoc.Node.Equal), each of before's
// standing for one of after's, so a copy the write made beside its original is the write's. A
// textblock with no id is compared with before's that have none. It walks after, and before only
// where after holds such a textblock, and renders and parses nothing. A textblock is compared
// whole, not by its text alone (pmdoc.BlockText): a replace can take the link off an address and
// leave the text as it was. And BlockText leaves out a block with no id, which a write makes: the
// half a split leaves, or the paragraph a retype wraps (pmdoc.RetypeBlock).
func changesTextHoldingAt(before, after *pmdoc.Node) bool {
	written := map[string][]*pmdoc.Node{}
	left := 0
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		if ownTextHoldsAt(node) {
			id := blockID(node)
			written[id] = append(written[id], node)
			left++
		}
		return true
	})
	if left == 0 {
		return false
	}
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		if !ownTextHoldsAt(node) {
			return true
		}
		id := blockID(node)
		if index := slices.IndexFunc(written[id], node.Equal); index >= 0 {
			written[id] = slices.Delete(written[id], index, index+1)
			left--
		}
		return left > 0
	})
	return left > 0
}

// ownTextHoldsAt reports whether a text node directly under node holds an `@`: only a textblock
// holds text nodes, and they are its own text.
func ownTextHoldsAt(node *pmdoc.Node) bool {
	for _, child := range node.Children {
		if child.Type == "text" && strings.IndexByte(child.Text, '@') >= 0 {
			return true
		}
	}
	return false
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
