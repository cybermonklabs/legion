package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const fragmentName = "prosemirror"
const marksMapName = "marks"

const outsideSchemaRepair = "A replacement from markdown discards every part of the document's current content that the markdown leaves out. A person decides whether to replace the document"

var (
	ErrInvalidMarkdown    = errors.New("markdown is not a Proof document")
	ErrDocSchema          = errors.New("document is outside the Proof schema")
	ErrDocOutsideSchema   = errors.New(ErrDocSchema.Error() + ". " + outsideSchemaRepair)
	ErrDocumentUnloadable = errors.New("the document's stored history cannot load. A rebuild with no new text keeps every edit that Dispatch could add to its text, if its stored updates still give a document that Dispatch can read and store. If not, it restores the latest saved version and discards every edit made after it. A person decides whether to rebuild the document")
	ErrDocumentLive       = errors.New("document is live")
	ErrDocumentLoads      = errors.New("this document's stored history loads, so Dispatch refused the rebuild. Dispatch rebuilds only a document whose stored history cannot load. Stop. Ask a person what to do with this document")
	ErrDocNewerContent    = errors.New("this Dispatch process's build cannot read an element of this document. During a release, another build may serve the document. Try again in one minute. Do not replace or rebuild the document")
)

type OutsideSchemaError struct{ Cause error }

func (e *OutsideSchemaError) Error() string {
	return ErrDocSchema.Error() + ": " + e.Cause.Error() + ". " + outsideSchemaRepair
}

func (e *OutsideSchemaError) Is(target error) bool {
	return target == ErrDocOutsideSchema || target == ErrDocSchema
}

func (e *OutsideSchemaError) Unwrap() error { return e.Cause }

// NamingBlock is Error with the id of the block at fault before the cause. It is Error itself where
// the fault belongs to no block, or to one that the document stores with no id.
func (e *OutsideSchemaError) NamingBlock() string {
	fault, held := errors.AsType[*pmdoc.BlockFault](e.Cause)
	if !held || fault.Block == "" {
		return e.Error()
	}
	return ErrDocSchema.Error() + ": block " + fault.Block + ": " + e.Cause.Error() + ". " + outsideSchemaRepair
}

type storedFault struct{ answer, cause error }

func (e *storedFault) Error() string { return e.answer.Error() }

func (e *storedFault) Unwrap() error { return e.answer }

// StoredVersionFault marks err, which the read of a stored version met, for StoredFault. The words
// and the chain stay those of err.
func StoredVersionFault(err error) error { return &storedFault{answer: err, cause: err} }

// StoredFault is why a stored document that err comes from is outside the schema, and nil where err
// is anything else, such as a fault of what the request sent.
func StoredFault(err error) *OutsideSchemaError {
	if outside, held := errors.AsType[*OutsideSchemaError](err); held {
		return outside
	}
	var cause error
	if fault, held := errors.AsType[*refs.UnreadableVersionError](err); held {
		cause = fault
	} else if fault, held := errors.AsType[*storedFault](err); held {
		cause = fault.cause
	}
	outside, _ := errors.AsType[*OutsideSchemaError](documentSchemaError(cause))
	return outside
}

type NewerContentError struct {
	Cause    error
	Elements []string
	Version  int
	rebuild  bool
}

func rebuildOfNewerContent(err error) error {
	var newer *NewerContentError
	if !errors.As(err, &newer) {
		return err
	}
	refusal := *newer
	refusal.rebuild = true
	return &refusal
}

func newerContent(cause error) *NewerContentError {
	return &NewerContentError{Cause: cause, Elements: pmdoc.UnknownElements(cause)}
}

func (e *NewerContentError) Error() string {
	if e.rebuild {
		return "this Dispatch process's build cannot read an element of this document, so Dispatch refused the rebuild. The document can be rebuilt once a build that knows the element serves again (" + e.Cause.Error() + ")"
	}
	return ErrDocNewerContent.Error() + " (" + e.Cause.Error() + ")"
}

func (e *NewerContentError) Is(target error) bool { return target == ErrDocNewerContent }

func (e *NewerContentError) Unwrap() error { return e.Cause }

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

// StoredTextError is err, which a read of a version's stored text met, as the refusal that a read of
// the document answers: ErrDocNewerContent for an element this build does not know, and
// ErrDocOutsideSchema for a text outside the schema. Any other error it gives back as it is.
func StoredTextError(err error) error { return documentSchemaError(err) }

func producedSchemaError(err error) error {
	var outside *OutsideSchemaError
	if errors.As(err, &outside) {
		return fmt.Errorf("%w: the write left it outside: %v", ErrDocSchema, outside.Cause)
	}
	return err
}

var refusalClasses = []pmdoc.Refusal{
	pmdoc.TypeRefusal[*ErrInvalidAskBlock]("the write would leave an ask block unreadable"),
	pmdoc.TypeRefusal[*ErrAskBlockUnrepresentable]("the ask block cannot carry the text unchanged"),
	pmdoc.TypeRefusal[*ErrInvalidCICheck]("the write leaves a check block whose ci_check breaks a rule"),
	pmdoc.TypeRefusal[*pageUpdateRefusal]("a page's document update inserts what the Proof schema never admits"),
	pmdoc.SentinelRefusal(ErrDocSchema),
	pmdoc.SentinelRefusal(ErrInvalidMarkdown),
	pmdoc.SentinelRefusal(ErrDocNewerContent),
}

func LoggedError(err error) slog.Value {
	if class := RefusalClass(err); class != "" {
		return slog.StringValue(class)
	}
	return slog.AnyValue(err)
}

func RefusalClass(err error) string {
	return pmdoc.RefusalClass(err, refusalClasses...)
}

var roomFailureClasses = [...]struct {
	class string
	err   error
}{
	{"panic", errLoadPanic},
	{"panic", pmdoc.ErrPanic},
	{"room_behind_head", ErrRoomBehindHead},
	{"room_reloading", errRoomReloading},
	{"store_late", errStoreLate},
	{"store_dropped", errStoreDropped},
	{"unobserved_commit", errUnobservedCommit},
	{"service_unavailable", ErrServiceUnavailable},
	{"document_unloadable", ErrDocumentUnloadable},
	{"document_too_large", ErrDocumentTooLarge},
	{"too_many_elements", pmdoc.ErrTooManyElements},
	{"issue_closed", ErrIssueClosed},
	{"invalid_update", crdt.ErrInvalidUpdate},
	{"canceled", context.Canceled},
	{"deadline_exceeded", context.DeadlineExceeded},
	{"pool_closed", store.ErrPoolClosed},
	{"nested_acquire", poolguard.ErrNestedAcquire},
	{"no_rows", pgx.ErrNoRows},
	{"tx_closed", pgx.ErrTxClosed},
	{"tx_commit_rollback", pgx.ErrTxCommitRollback},
}

func roomFailureClass(err error) string {
	if errors.Is(err, errRoomFailed) {
		return "room_failed"
	}
	if class := RefusalClass(err); class != "" {
		return class
	}
	for _, known := range roomFailureClasses {
		if errors.Is(err, known.err) {
			return known.class
		}
	}
	if store.ReadSQLState(err).PgError() != nil {
		return "postgres"
	}
	if _, connecting := errors.AsType[*pgconn.ConnectError](err); connecting {
		return "postgres_connect"
	}
	return "unclassified"
}

func roomFailureSQLState(err error) slog.Attr {
	answered := store.ReadSQLState(err).PgError()
	if answered == nil || roomFailureClass(err) != "postgres" || !sqlStateShaped(answered.Code) {
		return slog.Attr{}
	}
	return slog.String("sqlstate", answered.Code)
}

func sqlStateShaped(code string) bool {
	if len(code) != 5 {
		return false
	}
	for _, c := range []byte(code) {
		if (c < '0' || c > '9') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

var ErrDocumentTooLarge = errors.New("document too large to store")

func IsTooLarge(err error) bool {
	return errors.Is(err, ErrDocumentTooLarge) || errors.Is(err, pmdoc.ErrTooManyElements)
}

func wrapUnlessTooLarge(err error, context string) error {
	if IsTooLarge(err) {
		return err
	}
	return fmt.Errorf("%s: %w", context, err)
}

func parseInput(markdown string) (*pmdoc.Node, error) {
	return parseReplacing(nil, markdown)
}

func parseFragmentInputReferring(markdown string, opensDocument bool, footnotes []string, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentReferring(markdown, opensDocument, footnotes, budget, live))
}

func parseFragmentIntoInputReferring(markdown, parent string, footnotes []string, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentIntoReferring(markdown, parent, footnotes, budget, live))
}

func opensDocument(valid pmdoc.ValidDocument, position int) bool {
	if position == 0 {
		return true
	}
	if position != 1 {
		return false
	}
	at, ok := valid.ContainingTextblock(position)
	return ok && len(at.Ancestors) == 1
}

func parseReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	tree, _, _, err := parseWrittenReplacing(live, markdown)
	return tree, err
}

type uploadParser func(markdown string, live *pmdoc.Node) (*pmdoc.Node, *pmdoc.StandIns, pmdoc.WrittenReadBack, error)

type uploadReading struct {
	live   *pmdoc.Node
	stored renderedTree
	stands *pmdoc.StandIns
	read   pmdoc.WrittenReadBack
}

func readUpload(parse uploadParser, live *pmdoc.Node, markdown string) (uploadReading, error) {
	upload := uploadReading{live: live}
	stored := &upload.stored
	var err error
	if stored.tree, upload.stands, upload.read, err = parseUploadWith(parse, live, markdown); err != nil {
		return uploadReading{}, &textRefusalError{err}
	}
	if stored.markdown, stored.offsets, stored.layout, err = renderTreeWithLayout(stored.tree); err != nil {
		return uploadReading{}, &textRefusalError{err}
	}
	upload.read = stored.readAs(upload.read)
	return upload, nil
}

func (r *renderedTree) readAs(written pmdoc.WrittenReadBack) pmdoc.WrittenReadBack {
	read, reading := written.AsStored(&pmdoc.RenderedDocument{Tree: r.tree, Markdown: r.markdown, Offsets: r.offsets, Layout: r.layout})
	r.layout = r.layout.WithReading(reading)
	return read
}

func parseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, *pmdoc.StandIns, pmdoc.WrittenReadBack, error) {
	return parseUploadWith(pmdoc.ParseWritten, live, markdown)
}

func parseUploadWith(parse uploadParser, live *pmdoc.Node, markdown string) (*pmdoc.Node, *pmdoc.StandIns, pmdoc.WrittenReadBack, error) {
	parsed, stands, read, err := parse(markdown, live)
	tree, err := writtenInput(markdown, parsed, err)
	if err != nil {
		return nil, nil, pmdoc.WrittenReadBack{}, err
	}
	return tree, stands, read, nil
}

func writtenInput(markdown string, parsed *pmdoc.Node, parseErr error) (*pmdoc.Node, error) {
	if err := writtenRefusal(markdown, parseErr); err != nil {
		return nil, err
	}
	return asUploaded(parsed), nil
}

func checkedInput(markdown string, parsed *pmdoc.Node, read pmdoc.WrittenReadBack, parseErr error) (checked renderedTree, size rendering, err error) {
	if err := writtenRefusal(markdown, parseErr); err != nil {
		return renderedTree{}, rendering{}, err
	}
	if !pmdoc.UploadTakesOut(parsed) {
		checked.tree, checked.markdown = parsed, read.Markdown
		size = renderingOf(read.Markdown)
		size.measured = func() pmdoc.DocumentSize { return pmdoc.MeasureRendering(parsed, read.Markdown, &read) }
		return checked, size, nil
	}
	checked.tree = asUploaded(parsed)
	checked.markdown, err = renderTree(checked.tree)
	return checked, renderingOf(checked.markdown), err
}

func writtenRefusal(markdown string, err error) error {
	if ask := askRefusalInstead(markdown, err); ask != err {
		return ask
	}
	return uploadRefusal(err)
}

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

func uploadedInput(tree *pmdoc.Node, err error) (*pmdoc.Node, error) {
	if err != nil {
		return nil, uploadRefusal(err)
	}
	return asUploaded(tree), nil
}

func uploadRefusal(err error) error {
	if errors.Is(err, pmdoc.ErrSchema) {
		return fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
	}
	return err
}

func asUploaded(tree *pmdoc.Node) *pmdoc.Node {
	out := pmdoc.StripAnchorMarks(tree)
	pmdoc.StripServerOwnedAttrs(out)
	return out
}

func encodeDocumentTree(tree *pmdoc.Node) ([]byte, error) {
	return encodeDocumentTreeHolding(tree, nil, nil)
}

func encodeDocumentTreeHolding(tree, held *pmdoc.Node, margin *crdt.YMap) ([]byte, error) {
	return encodeDocumentTreeInto(crdt.New(), tree, held, margin)
}

// encodeDocumentTreeInto writes margin and tree, holding held, into doc, a new document, and
// encodes doc whole. encodeDocumentTreeHolding gives it crdt.New(), whose client id is random;
// SeededUpdateAsStoredForTest gives it the client id a stored update names.
func encodeDocumentTreeInto(doc *crdt.Doc, tree, held *pmdoc.Node, margin *crdt.YMap) ([]byte, error) {
	fragment := doc.GetXmlFragment(fragmentName)
	marks := doc.GetMap(marksMapName)
	if margin == nil {
		margin = marks
	}
	records := margin.Entries()
	if err := doc.TransactE(func(transaction *crdt.Transaction) error {
		for _, key := range slices.Sorted(maps.Keys(records)) {
			marks.Set(transaction, key, records[key])
		}
		return pmdoc.UpdateHolding(transaction, fragment, tree, held)
	}); err != nil {
		return nil, err
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil), nil
}

var errDocUnloaded = errors.New("document is not loaded")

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

func rewriteLive(doc *crdt.Doc, edit func(live *pmdoc.Node) bool) (*pmdoc.Node, error) {
	return rewriteLiveWith(doc, edit, pmdoc.Update, func(rewrite liveRewrite) error {
		return doc.TransactE(rewrite.uncounted, nil)
	})
}

func (s *Service) rewriteLiveWithinItemLimit(ctx context.Context, doc *crdt.Doc, origin any, edit func(live *pmdoc.Node) (bool, error), changes func() error) error {
	_, err := rewriteLiveUnlessRefused(doc, edit, pmdoc.Update, func(rewrite liveRewrite) error {
		return s.transactWithinItemLimit(ctx, doc, rewrite, origin, changes)
	})
	return err
}

type treeWrite func(*crdt.Transaction, *crdt.YXmlFragment, *pmdoc.Node) error

type liveRewrite func(transaction *crdt.Transaction, mayWrite func() error) error

func (rewrite liveRewrite) uncounted(transaction *crdt.Transaction) error {
	return rewrite(transaction, func() error { return nil })
}

func rewriteLiveWith(doc *crdt.Doc, edit func(live *pmdoc.Node) bool, write treeWrite, transact func(rewrite liveRewrite) error) (*pmdoc.Node, error) {
	return rewriteLiveUnlessRefused(doc, func(live *pmdoc.Node) (bool, error) { return edit(live), nil }, write, transact)
}

func rewriteLiveUnlessRefused(doc *crdt.Doc, edit func(live *pmdoc.Node) (bool, error), write treeWrite, transact func(rewrite liveRewrite) error) (*pmdoc.Node, error) {
	fragment := doc.GetXmlFragment(fragmentName)
	var live *pmdoc.Node
	err := transact(func(transaction *crdt.Transaction, mayWrite func() error) error {
		var readErr error
		if live, readErr = treeOfTransaction(transaction, fragment); readErr != nil {
			return readErr
		}
		if changed, err := edit(live); err != nil || !changed {
			return err
		}
		if err := mayWrite(); err != nil {
			return err
		}
		return write(transaction, fragment, live)
	})
	if err != nil {
		return nil, err
	}
	return live, nil
}

func writeJudged(transaction *crdt.Transaction, fragment *crdt.YXmlFragment, tree *pmdoc.Node) error {
	return pmdoc.UpdateHolding(transaction, fragment, tree, tree)
}

func renderTree(tree *pmdoc.Node) (string, error) {
	markdown, _, err := renderTreeWithOffsets(tree)
	return markdown, err
}

func renderTreeWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	if err != nil {
		return "", nil, renderTreeError(err)
	}
	return markdown, offsets, nil
}

func renderTreeWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(markdown)
	if err != nil {
		return "", nil, nil, renderTreeError(err)
	}
	return markdown, offsets, layout, nil
}

func renderTreeError(err error) error {
	if errors.Is(err, pmdoc.ErrSchema) {
		return fmt.Errorf("%w: %v", ErrDocSchema, err)
	}
	return err
}

func documentMarkdown(tree *pmdoc.Node) (string, error) {
	markdown, _, err := documentMarkdownWithOffsets(tree)
	return markdown, err
}

func documentMarkdownWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

func documentRenderingWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(markdown)
	return markdown, offsets, layout, documentSchemaError(err)
}

func layoutRenderingOf(schema pmdoc.Schema, tree *pmdoc.Node) (*layoutRendering, error) {
	markdown, offsets, layout, err := documentRenderingWithLayout(tree)
	if err != nil {
		return nil, err
	}
	return layoutRenderingWith(schema, markdown, offsets, layout), nil
}

func renderedDocumentOf(schema pmdoc.Schema, tree pmdoc.ValidDocument) (*pmdoc.RenderedDocument, error) {
	markdown, offsets, layout, err := documentRenderingValidWithLayout(tree)
	if err != nil {
		return nil, err
	}
	return &pmdoc.RenderedDocument{Tree: tree.Node(), Markdown: markdown, Offsets: offsets, Layout: layout, Schema: schema}, nil
}

func documentRenderingValidWithLayout(tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := tree.RenderWithLayout()
	countDocumentRender(markdown)
	return markdown, offsets, layout, documentSchemaError(err)
}

func documentMarkdownValid(tree pmdoc.ValidDocument) (string, error) {
	markdown, _, err := documentMarkdownValidWithOffsets(tree)
	return markdown, err
}

func documentMarkdownValidWithOffsets(tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, err := tree.RenderWithBlockOffsets()
	countDocumentRender(markdown)
	return markdown, offsets, documentSchemaError(err)
}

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

func renderFragmentMarkdown(fragment *crdt.YXmlFragment) (string, error) {
	tree, err := readFragmentForRendering(fragment)
	if err != nil {
		return "", err
	}
	return documentMarkdown(tree)
}

func newDocumentCopy(options ...crdt.DocOption) *crdt.Doc {
	return newCappedDocumentCopy(maxUpdateItems, options...)
}

func newCappedDocumentCopy(maxPending int, options ...crdt.DocOption) *crdt.Doc {
	return crdt.New(documentCopyOptions(maxPending, options...)...)
}

func documentCopyOptions(maxPending int, options ...crdt.DocOption) []crdt.DocOption {
	return append(options, crdt.WithMaxPendingItems(maxPending), crdt.WithFormatCleanup(false))
}

var emptyUpdateV1 = crdt.EncodeStateAsUpdateV1(crdt.New(), nil)

type forkTreeCounts struct {
	read            atomic.Uint64
	renderingReused atomic.Uint64
}

func listResident(listing *sync.Map, live *crdt.Doc, value any) {
	key := weak.Make(live)
	listing.Store(key, value)
	owner := weak.Make(listing)
	runtime.AddCleanup(live, func(key weak.Pointer[crdt.Doc]) {
		if listing := owner.Value(); listing != nil {
			listing.Delete(key)
		}
	}, key)
}
