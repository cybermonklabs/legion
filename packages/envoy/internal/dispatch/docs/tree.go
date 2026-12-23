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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const fragmentName = "prosemirror"
const marksMapName = "marks"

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
	Cause    error
	Elements []string
	Version  int
}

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

// LoggedError logs a document refusal by its fixed class and other errors unchanged.
// The error returned to the writer keeps its full message.
func LoggedError(err error) slog.Value {
	if class := RefusalClass(err); class != "" {
		return slog.StringValue(class)
	}
	return slog.AnyValue(err)
}

// RefusalClass returns the fixed class of a document refusal, or an empty string for other errors.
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

func wrapUnlessTooLarge(err error, context string) error {
	if IsTooLarge(err) {
		return err
	}
	return fmt.Errorf("%s: %w", context, err)
}

func parseInput(markdown string) (*pmdoc.Node, error) {
	return parseReplacing(nil, markdown)
}

func parseFragmentInput(markdown string, opensDocument bool, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentHolding(markdown, opensDocument, budget, live))
}

func opensDocument(tree *pmdoc.Node, position int) bool {
	if position == 0 {
		return true
	}
	if position != 1 {
		return false
	}
	at, ok := pmdoc.ContainingTextblock(tree, position)
	return ok && len(at.Ancestors) == 1
}

func parseReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, error) {
	tree, _, err := parseWrittenReplacing(live, markdown)
	return tree, err
}

func parseWrittenReplacing(live *pmdoc.Node, markdown string) (*pmdoc.Node, pmdoc.WrittenReadBack, error) {
	parsed, read, err := pmdoc.ParseWritten(markdown, live)
	tree, err := writtenInput(markdown, parsed, err)
	if err != nil {
		return nil, pmdoc.WrittenReadBack{}, err
	}
	return tree, read, nil
}

func writtenInput(markdown string, parsed *pmdoc.Node, parseErr error) (*pmdoc.Node, error) {
	if ask := askRefusalInstead(markdown, parseErr); ask != parseErr {
		return nil, ask
	}
	return uploadedInput(parsed, parseErr)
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
		if errors.Is(err, pmdoc.ErrSchema) {
			return nil, fmt.Errorf("%w: %v", ErrInvalidMarkdown, err)
		}
		return nil, err
	}
	return asUploaded(tree), nil
}

func asUploaded(tree *pmdoc.Node) *pmdoc.Node {
	out := pmdoc.StripAnchorMarks(tree)
	pmdoc.StripServerOwnedAttrs(out)
	return out
}

func encodeDocumentTree(tree *pmdoc.Node) ([]byte, error) {
	return encodeDocumentTreeHolding(tree, nil, nil)
}

func EncodeDocumentTree(tree *pmdoc.Node, options ...crdt.DocOption) ([]byte, error) {
	return encodeDocumentTreeHolding(tree, nil, nil, options...)
}

func encodeDocumentTreeHolding(tree, held *pmdoc.Node, margin map[string]any, options ...crdt.DocOption) ([]byte, error) {
	doc := crdt.New(options...)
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

func TreeOf(doc *crdt.Doc) (*pmdoc.Node, error) {
	return treeOf(doc)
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

func rewriteLive(doc *crdt.Doc, origin any, edit func(live *pmdoc.Node) bool) (*pmdoc.Node, error) {
	return rewriteLiveWith(doc, origin, edit, pmdoc.Update)
}

func rewriteLiveWith(doc *crdt.Doc, origin any, edit func(live *pmdoc.Node) bool, write func(*crdt.Transaction, *crdt.YXmlFragment, *pmdoc.Node) error) (*pmdoc.Node, error) {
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
		return write(transaction, fragment, live)
	}, origin)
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

func layoutRenderingOf(tree *pmdoc.Node) (*layoutRendering, error) {
	markdown, offsets, layout, err := documentRenderingWithLayout(tree)
	if err != nil {
		return nil, err
	}
	return layoutRenderingWith(markdown, offsets, layout), nil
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

func renderDocument(doc *crdt.Doc) (string, error) {
	tree, err := treeOf(doc)
	if err != nil {
		return "", err
	}
	return documentMarkdown(tree)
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
