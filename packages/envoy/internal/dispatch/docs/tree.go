package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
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
	ErrInvalidMarkdown    = errors.New("markdown is not a Proof document")
	ErrDocSchema          = errors.New("document is outside the Proof schema")
	ErrDocOutsideSchema   = errors.New(ErrDocSchema.Error() + ". " + outsideSchemaRepair)
	ErrDocumentUnloadable = errors.New("the document's stored history cannot load. A rebuild from the latest saved version discards every edit made after that version. A person decides whether to rebuild the document")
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

func parseFragmentInput(markdown string, opensDocument bool, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentHolding(markdown, opensDocument, budget, live))
}

func parseFragmentInputReferring(markdown string, opensDocument bool, footnotes []string, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentReferring(markdown, opensDocument, footnotes, budget, live))
}

func parseFragmentIntoInputReferring(markdown, parent string, footnotes []string, budget *pmdoc.WriteBudget, live *pmdoc.Node) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentIntoReferring(markdown, parent, footnotes, budget, live))
}

func parseFragmentAsBase(markdown string, opensDocument bool, footnotes []string) (*pmdoc.Node, error) {
	return uploadedInput(pmdoc.ParseFragmentAsBaseReferring(markdown, opensDocument, footnotes))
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

func withoutCrossedLinks(tree *pmdoc.Node, remembered []liveRepairLink) *pmdoc.Node {
	if len(remembered) == 0 {
		return tree
	}
	targets := map[string][]string{}
	for _, link := range remembered {
		targets[link.BlockID] = append(targets[link.BlockID], link.Target)
	}
	return withTextblocks(tree, func(textblock *pmdoc.Node) *pmdoc.Node {
		hrefs, ok := targets[textblock.ID()]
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

func continuesDomain(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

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
		id := after.ID()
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

func changedTextblockIDs(before, after *pmdoc.Node) []string {
	held := map[string]*pmdoc.Node{}
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		if id := node.ID(); isTextblockNode(node) && storableAskBlockID(id) {
			held[id] = node
		}
		return true
	})
	var changed []string
	seen := map[string]bool{}
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		if id := node.ID(); isTextblockNode(node) && storableAskBlockID(id) {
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

func isTextblockNode(node *pmdoc.Node) bool {
	switch node.Type {
	case "paragraph", "heading", "code_block":
		return true
	}
	return false
}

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

func inlineLength(node *pmdoc.Node) int {
	if node.Type == "text" {
		return len(node.Text)
	}
	return len("\uFFFC")
}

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

func linkHrefOf(node *pmdoc.Node) string {
	for _, mark := range node.Marks {
		if mark.Type == "link" {
			link, _ := mark.Attrs.Core.(pmdoc.LinkAttrs)
			return link.Href.Value()
		}
	}
	return ""
}

func withoutLinkMark(marks []pmdoc.Mark) []pmdoc.Mark {
	var out []pmdoc.Mark
	for _, mark := range marks {
		if mark.Type != "link" {
			out = append(out, mark)
		}
	}
	return out
}

func sameMarkSet(a, b []pmdoc.Mark) bool {
	return len(a) == 0 && len(b) == 0 || reflect.DeepEqual(a, b)
}

func changesTextHoldingAt(before, after *pmdoc.Node) bool {
	written := map[string][]*pmdoc.Node{}
	left := 0
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		if ownTextHoldsAt(node) {
			id := node.ID()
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
		id := node.ID()
		if index := slices.IndexFunc(written[id], node.Equal); index >= 0 {
			written[id] = slices.Delete(written[id], index, index+1)
			left--
		}
		return left > 0
	})
	return left > 0
}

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
