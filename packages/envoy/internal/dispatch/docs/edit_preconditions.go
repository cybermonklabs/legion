package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type ErrInvalidPrecondition struct {
	Reason string
}

func (e *ErrInvalidPrecondition) Error() string {
	return "invalid document edit precondition: " + e.Reason
}

// ErrPreconditionMissing refuses an edit under model.RemovalNeedsToken that carries no token and has an
// operation that removes text it does not quote. Item is the quote of a list item that a delete picks by
// its marker, else Block is the block that loses the text. Tokenless is whether a read of the document
// lists no token for what loses the text, so that only the document's token lets the operation through.
type ErrPreconditionMissing struct {
	opIndex
	Op        string
	Block     string
	Item      string
	Tokenless bool
}

func (e *ErrPreconditionMissing) Error() string {
	removes := fmt.Sprintf(unquotedRemovals[e.Op].removes, e.Block)
	if e.Item != "" {
		removes = fmt.Sprintf("a delete that picks the list item %q by its marker removes the whole item, with all that it holds", e.Item)
	}
	return e.prefix() + removes + ", so it needs the token of a read. Nothing was written."
}

type unquotedRemoval struct {
	removes string
	from    func(tree *batchTree, op model.EditOp) (block string, removes bool)
}

var unquotedRemovals = map[string]unquotedRemoval{
	"delete": {
		removes: "a delete of block %q removes all that the block holds",
		from: func(tree *batchTree, op model.EditOp) (string, bool) {
			target, err := resolveDelete(tree, op)
			return target.block, err == nil && target.block != ""
		},
	},
	"delete_row":    {removes: "a delete_row of block %q removes a whole row of the table", from: fromNamedBlock},
	"delete_column": {removes: "a delete_column of block %q removes a whole column of the table", from: fromNamedBlock},
	"retype": {
		removes: "a retype of block %q removes each attribute that it does not carry",
		from: func(tree *batchTree, op model.EditOp) (string, bool) {
			typed := false
			pmdoc.Walk(tree.node, func(node *pmdoc.Node) bool {
				typed = typed || node.ID() == op.Block && pmdoc.IsTypedBlock(node.Type)
				return !typed
			})
			return op.Block, typed
		},
	},
	"replace": {
		removes: "a replace that rewrites block %q around its quote removes the attributes that the block has now",
		from: func(tree *batchTree, op model.EditOp) (string, bool) {
			r, at, _, byMarker, err := findEditQuote(tree, op)
			if err != nil {
				return "", false
			}
			typed, err := rewrittenTypedBlock(tree, at, r, op, byMarker)
			if err != nil || typed == nil {
				return "", false
			}
			return typed.ID(), true
		},
	},
}

func fromNamedBlock(_ *batchTree, op model.EditOp) (string, bool) { return op.Block, true }

func refuseUnquotedRemoval(document *pmdoc.Node) operationValidator {
	return func(tree *batchTree, op model.EditOp) error {
		removal, can := unquotedRemovals[op.Op]
		if !can {
			return nil
		}
		block, removes := removal.from(tree, op)
		if !removes {
			return nil
		}
		_, listed, err := documentBlocks(document)
		if err != nil {
			return err
		}
		missing := &ErrPreconditionMissing{Op: op.Op, Block: block, Tokenless: !slices.ContainsFunc(listed, func(listed model.ArtifactBlock) bool {
			return listed.ID == block
		})}
		if op.Op == "delete" && op.Block == "" {
			missing.Block, missing.Item = "", op.Find
		}
		return missing
	}
}

var ErrPreconditionUnavailable = errors.New("an upload repairing a document outside the Proof schema must name no token, since such a document has none")

var ErrPreconditionRequired = errors.New("an upload replacing a document must name the token of the version it replaces")

type ErrPreconditionFailed struct {
	CurrentDocument string
	Mismatches      []model.EditPreconditionMismatch
	Advice          string
	Unguarded       []model.EditBlockPrecondition
}

func (e *ErrPreconditionFailed) Error() string {
	reasons := make([]string, 0, len(e.Mismatches))
	for _, mismatch := range e.Mismatches {
		if mismatch.Scope == "document" {
			reasons = append(reasons, "document changed")
			continue
		}
		if mismatch.Current == nil {
			reasons = append(reasons, fmt.Sprintf("block %q was removed", mismatch.BlockID))
			continue
		}
		reasons = append(reasons, fmt.Sprintf("block %q changed", mismatch.BlockID))
	}
	if len(e.Unguarded) > 0 {
		reasons = append(reasons, unguardedReason(e.Unguarded))
	}
	return "document edit precondition failed: " + strings.Join(reasons, ", ") + e.Advice
}

func unguardedReason(blocks []model.EditBlockPrecondition) string {
	ids := make([]string, len(blocks))
	for index, block := range blocks {
		ids[index] = strconv.Quote(block.ID)
	}
	if len(ids) == 1 {
		return fmt.Sprintf("the edit removes block %s, which the block guard does not cover; "+
			"compare the token this refusal gives it with the token your own read listed for it: "+
			"if they match, name it in the guard at the token you read and send the edit again; "+
			"if they differ, or your read listed no token for it, "+
			"another writer changed or added it since your read, "+
			"so read the document again before you remove it", ids[0])
	}
	return fmt.Sprintf("the edit removes blocks %s, which the block guard does not cover; "+
		"compare the token this refusal gives each with the token your own read listed for it: "+
		"if all match, name them in the guard at the tokens you read and send the edit again; "+
		"if one differs, or your read listed no token for one, "+
		"another writer changed or added that block since your read, "+
		"so read the document again before you remove it", strings.Join(ids, ", "))
}

func adviseRemovedPreconditionBlock(tree *batchTree, ops []model.EditOp, err error) error {
	var failed *ErrPreconditionFailed
	if !errors.As(err, &failed) || failed.Advice != "" {
		return err
	}
	removed := false
	for _, mismatch := range failed.Mismatches {
		removed = removed || (mismatch.Scope == "block" && mismatch.Current == nil)
	}
	if !removed {
		return err
	}
	failed.Advice = " A block the document no longer holds took a fresh id when another session" +
		" changed it: read the document's blocks again, and name each block by its text."
	for _, op := range ops {
		current, named := blockHoldingText(tree, op.Find)
		if !named {
			continue
		}
		failed.Advice += fmt.Sprintf(" The block whose text is %q now has the id %q.", op.Find, current)
		break
	}
	return failed
}

func nodeToken(node *pmdoc.Node) (string, error) { return writtenToken(node.WriteToken) }

type reviewedDocumentKey struct{}

type reviewedDocument struct {
	token   string
	written atomic.Pointer[WrittenDocument]
}

// WrittenDocument is what a write under WithReviewedDocument stored of its document: the markdown
// that a read of the document serves, and the version the write made, 0 where it made none.
type WrittenDocument struct {
	Markdown string
	Version  int
}

// WithReviewedDocument is ctx for a write of a command run's row that read the document as token:
// ApplyOps and MarkQuote refuse it as a failed precondition where the document reads otherwise on
// their own write fork. Each write of a document under it hands over what it stored (Written).
func WithReviewedDocument(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, reviewedDocumentKey{}, &reviewedDocument{token: token})
}

// Written is what the last write of a document under ctx stored of it (WithReviewedDocument), or
// nil where none wrote.
func Written(ctx context.Context) *WrittenDocument {
	if reviewed, _ := ctx.Value(reviewedDocumentKey{}).(*reviewedDocument); reviewed != nil {
		return reviewed.written.Load()
	}
	return nil
}

// keepWritten is what the write under ctx stored, rendered as a read of the document serves it,
// for Written: a document that holds an ask block is read without its server's attributes.
func keepWritten(ctx context.Context, rendered *pmdoc.RenderedDocument) error {
	reviewed, _ := ctx.Value(reviewedDocumentKey{}).(*reviewedDocument)
	if reviewed == nil || rendered == nil {
		return nil
	}
	markdown := rendered.Markdown
	if pmdoc.HoldsAskBlock(rendered.Tree) {
		if served, took := servedAskTree(rendered.Tree, false); took {
			var err error
			if markdown, _, err = renderTokenTree(served); err != nil {
				return err
			}
		}
	}
	reviewed.written.Store(&WrittenDocument{Markdown: markdown})
	return nil
}

// keepWrittenVersion is the version the write under ctx made of the document it stored, for Written.
func keepWrittenVersion(ctx context.Context, version int) {
	reviewed, _ := ctx.Value(reviewedDocumentKey{}).(*reviewedDocument)
	if reviewed == nil {
		return
	}
	if written := reviewed.written.Load(); written != nil {
		versioned := *written
		versioned.Version = version
		reviewed.written.Store(&versioned)
	}
}

func checkReviewedDocument(ctx context.Context, tree *pmdoc.Node, current string) error {
	reviewed, _ := ctx.Value(reviewedDocumentKey{}).(*reviewedDocument)
	if reviewed == nil || reviewed.token == "" {
		return nil
	}
	expected := reviewed.token
	if current == "" {
		var err error
		if current, err = nodeToken(tree); err != nil {
			return err
		}
	}
	if current != expected {
		return &ErrPreconditionFailed{CurrentDocument: current, Mismatches: []model.EditPreconditionMismatch{{Scope: "document", Expected: expected, Current: &current}}}
	}
	return nil
}

func validToken(tree pmdoc.ValidDocument) (string, error) { return writtenToken(tree.WriteToken) }

func writtenToken(write func(io.Writer) error) (string, error) {
	hash := sha256.New()
	if err := write(hash); err != nil {
		return "", err
	}
	return tokenOf([sha256.Size]byte(hash.Sum(nil))), nil
}

func tokenHash(encoded []byte) string { return tokenOf(sha256.Sum256(encoded)) }

func tokenOf(sum [sha256.Size]byte) string {
	const prefix = "sha256:"
	var buf [len(prefix) + 2*sha256.Size]byte
	copy(buf[:], prefix)
	hex.Encode(buf[len(prefix):], sum[:])
	return string(buf[:])
}

func blockTokens(tree pmdoc.ValidDocument, ids ...string) (map[string]string, error) {
	tokens, named := make(map[string]string, len(ids)), make(map[string]struct{}, len(ids))
	for _, id := range ids {
		named[id] = struct{}{}
	}
	isNamed := func(id string) bool {
		_, named := named[id]
		return named && id != ""
	}
	write := tree.BlockTokenWriter()
	var add func(block *pmdoc.Node) error
	add = func(block *pmdoc.Node) error {
		if !isNamed(block.ID()) {
			for _, child := range block.Children {
				if err := add(child); err != nil {
					return err
				}
			}
			return nil
		}
		if !holdsBlock(block, isNamed) {
			token, err := writtenToken(func(out io.Writer) error { return write(block, out) })
			tokens[block.ID()] = token
			return err
		}
		var spans []pmdoc.TokenSpan
		encoded, err := tree.BlockTokenJSON(block, &spans)
		if err != nil {
			return err
		}
		for _, span := range spans {
			if isNamed(span.ID) {
				tokens[span.ID] = tokenHash(encoded[span.Start:span.End])
			}
		}
		return nil
	}
	if err := add(tree.Node()); err != nil {
		return nil, err
	}
	return tokens, nil
}

func holdsBlock(block *pmdoc.Node, named func(id string) bool) bool {
	holds := false
	for _, child := range block.Children {
		pmdoc.Walk(child, func(node *pmdoc.Node) bool {
			holds = holds || named(node.ID())
			return !holds
		})
	}
	return holds
}

func spanTokens(encoded []byte, spans []pmdoc.TokenSpan) (document string, blocks map[string]string) {
	blocks = make(map[string]string, len(spans))
	for _, span := range spans {
		blocks[span.ID] = tokenHash(encoded[span.Start:span.End])
	}
	return tokenHash(encoded), blocks
}

type treeTokens struct {
	document    string
	documentErr error
	blocks      map[string]string
	blocksErr   error
}

func documentTokens(tree pmdoc.ValidDocument) treeTokens {
	var spans []pmdoc.TokenSpan
	encoded, err := tree.TokenJSON(&spans)
	if err == nil {
		document, blocks := spanTokens(encoded, spans)
		return treeTokens{document: document, blocks: blocks}
	}
	tokens := treeTokens{documentErr: err, blocks: make(map[string]string)}
	pmdoc.Walk(tree.Node(), func(node *pmdoc.Node) bool {
		id := node.ID()
		if id == "" {
			return true
		}
		token, err := nodeToken(node)
		if err != nil {
			tokens.blocks, tokens.blocksErr = nil, err
			return false
		}
		tokens.blocks[id] = token
		return true
	})
	return tokens
}

func validateEditPrecondition(precondition model.EditPrecondition) error {
	hasDocument := precondition.Document != ""
	hasBlocks := len(precondition.Blocks) > 0
	if hasDocument == hasBlocks {
		return &ErrInvalidPrecondition{Reason: "provide exactly one of document or blocks"}
	}
	if hasDocument {
		return nil
	}
	seen := make(map[string]struct{}, len(precondition.Blocks))
	for _, block := range precondition.Blocks {
		if block.ID == "" || block.Token == "" {
			return &ErrInvalidPrecondition{Reason: "each block needs id and token"}
		}
		if _, duplicate := seen[block.ID]; duplicate {
			return &ErrInvalidPrecondition{Reason: fmt.Sprintf("block %q appears more than once", block.ID)}
		}
		seen[block.ID] = struct{}{}
	}
	return nil
}

func ValidateUploadPrecondition(precondition model.EditPrecondition) error {
	if len(precondition.Blocks) > 0 {
		return &ErrInvalidPrecondition{Reason: "an upload's precondition names the document token and nothing else"}
	}
	if precondition.Document == "" {
		return &ErrInvalidPrecondition{Reason: "an upload's precondition names the token of the version it replaces as document"}
	}
	return nil
}

func checkEditPrecondition(tree *pmdoc.Node, precondition model.EditPrecondition) error {
	valid, err := checkedDocument(tree, precondition)
	if err != nil || precondition.Document != "" {
		return err
	}
	ids := make([]string, len(precondition.Blocks))
	for index, block := range precondition.Blocks {
		ids[index] = block.ID
	}
	current, err := blockTokens(valid, ids...)
	if err != nil {
		return err
	}
	return checkBlocks(precondition.Blocks, current, func() (string, error) { return validToken(valid) })
}

func checkedToken(tree *pmdoc.Node, precondition model.EditPrecondition) (string, error) {
	valid, err := checkedDocument(tree, precondition)
	if err != nil || precondition.Document != "" {
		return precondition.Document, err
	}
	tokens := documentTokens(valid)
	if tokens.documentErr != nil {
		return "", tokens.documentErr
	}
	return tokens.document, checkBlocks(precondition.Blocks, tokens.blocks, func() (string, error) { return tokens.document, nil })
}

func checkedDocument(tree *pmdoc.Node, precondition model.EditPrecondition) (pmdoc.ValidDocument, error) {
	if err := validateEditPrecondition(precondition); err != nil {
		return pmdoc.ValidDocument{}, err
	}
	valid, err := pmdoc.ValidateDocument(tree, "EncodeTokenJSON")
	if err != nil || precondition.Document == "" {
		return valid, err
	}
	current, err := validToken(valid)
	if err != nil || precondition.Document == current {
		return valid, err
	}
	return pmdoc.ValidDocument{}, &ErrPreconditionFailed{
		CurrentDocument: current,
		Mismatches: []model.EditPreconditionMismatch{{
			Scope: "document", Expected: precondition.Document, Current: &current,
		}},
	}
}

func checkBlocks(blocks []model.EditBlockPrecondition, current map[string]string, document func() (string, error)) error {
	mismatches := make([]model.EditPreconditionMismatch, 0)
	for _, expected := range blocks {
		token, found := current[expected.ID]
		if !found {
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token,
			})
			continue
		}
		if expected.Token != token {
			mismatches = append(mismatches, model.EditPreconditionMismatch{
				Scope: "block", BlockID: expected.ID, Expected: expected.Token, Current: &token,
			})
		}
	}
	if len(mismatches) == 0 {
		return nil
	}
	currentDocument, err := document()
	if err != nil {
		return err
	}
	return &ErrPreconditionFailed{CurrentDocument: currentDocument, Mismatches: mismatches}
}

type guardCoverage struct {
	covered, required, uncovered, rewritten map[string]struct{}
	operations                              int
	refused                                 error
}

func watchedGuardCoverage(precondition model.EditPrecondition) *guardCoverage {
	if precondition.Document != "" {
		return nil
	}
	return newGuardCoverage(precondition)
}

func (g *guardCoverage) watch(current *batchTree, op model.EditOp) {
	if g == nil || g.refused != nil {
		return
	}
	if err := g.collect(current, op); err != nil {
		g.refused = stampOperation(g.operations, err)
	}
	g.operations++
}

func newGuardCoverage(precondition model.EditPrecondition) *guardCoverage {
	covered := make(map[string]struct{}, len(precondition.Blocks))
	for _, block := range precondition.Blocks {
		covered[block.ID] = struct{}{}
	}
	return &guardCoverage{
		covered: covered, required: make(map[string]struct{}), uncovered: make(map[string]struct{}), rewritten: make(map[string]struct{}),
	}
}

func (g *guardCoverage) collect(current *batchTree, op model.EditOp) error {
	names, removed, rewrites, err := operationPreconditionBlocks(current, op)
	if err != nil {
		return err
	}
	for _, id := range names {
		g.required[id] = struct{}{}
	}
	if len(removed) > 0 {
		valid, err := current.validated("UncoveredBlocks")
		if err != nil {
			return err
		}
		for _, block := range valid.UncoveredBlocks(removed, g.covered) {
			g.uncovered[block] = struct{}{}
		}
	}
	for _, id := range rewrites {
		g.rewritten[id] = struct{}{}
	}
	return nil
}

func (g *guardCoverage) unguarded(start *batchTree) ([]model.EditBlockPrecondition, error) {
	if g == nil {
		return nil, nil
	}
	if g.refused != nil {
		return nil, g.refused
	}
	if missing := unnamedBlocks(g.required, g.covered); len(missing) > 0 {
		return nil, &ErrInvalidPrecondition{Reason: "blocks must include tokens for resolved blocks: " + strings.Join(missing, ", ")}
	}
	unremoved, unrewritten := unnamedBlocks(g.uncovered, g.covered), unnamedBlocks(g.rewritten, g.covered)
	if len(unremoved) == 0 && len(unrewritten) == 0 {
		return nil, nil
	}
	read, err := start.readByCaller()
	if err != nil {
		return nil, err
	}
	tokens, err := blockTokens(read, slices.Concat(unremoved, unrewritten)...)
	if err != nil {
		return nil, err
	}
	if refused := readBlockTokens(unremoved, tokens); len(refused) > 0 {
		currentDocument, err := validToken(read)
		if err != nil {
			return nil, err
		}
		return nil, &ErrPreconditionFailed{CurrentDocument: currentDocument, Mismatches: []model.EditPreconditionMismatch{}, Unguarded: refused}
	}
	return readBlockTokens(unrewritten, tokens), nil
}

func requirePreconditionCoverage(tree *batchTree, ops []model.EditOp, precondition model.EditPrecondition, working stillWorking) (unguarded []model.EditBlockPrecondition, err error) {
	if precondition.Document != "" {
		return nil, nil
	}
	coverage := newGuardCoverage(precondition)
	if _, err := runBatch(tree, ops, coverage.collect, nil, working); err != nil {
		return nil, err
	}
	return coverage.unguarded(tree)
}

func applyGuardedBatch(start *batchTree, ops []model.EditOp, precondition model.EditPrecondition, checkTables operationValidator, working stillWorking) (editBatch, []model.EditBlockPrecondition, error) {
	coverage := watchedGuardCoverage(precondition)
	batch, err := applyBatch(start, ops, func(current *batchTree, op model.EditOp) error {
		if checkTables != nil {
			if err := checkTables(current, op); err != nil {
				return err
			}
		}
		coverage.watch(current, op)
		return nil
	}, working)
	if err != nil {
		return editBatch{}, nil, err
	}
	unguarded, err := coverage.unguarded(start)
	return batch, unguarded, err
}

func applyJudgedBatch(start *batchTree, ops []model.EditOp, judge, validate operationValidator, working stillWorking) (editBatch, error) {
	var refused error
	operation := -1
	batch, err := applyBatch(start, ops, func(current *batchTree, op model.EditOp) error {
		operation++
		if refused == nil {
			if err := judge(current, op); err != nil {
				refused = stampOperation(operation, err)
			}
		}
		return validate(current, op)
	}, working)
	if err == nil {
		err = refused
	}
	if err != nil {
		return editBatch{}, err
	}
	return batch, nil
}

func unnamedBlocks(blocks, covered map[string]struct{}) []string {
	unnamed := make([]string, 0, len(blocks))
	for id := range blocks {
		if _, found := covered[id]; !found {
			unnamed = append(unnamed, id)
		}
	}
	sort.Strings(unnamed)
	return unnamed
}

func readBlockTokens(ids []string, tokens map[string]string) []model.EditBlockPrecondition {
	var read []model.EditBlockPrecondition
	for _, id := range ids {
		if token, found := tokens[id]; found {
			read = append(read, model.EditBlockPrecondition{ID: id, Token: token})
		}
	}
	return read
}

func operationPreconditionBlocks(tree *batchTree, op model.EditOp) (required []string, removed []int, rewritten []string, err error) {
	into, inside, err := intoBlock(op)
	switch {
	case err != nil:
		return nil, nil, nil, err
	case inside:
		if err := requireBlock(tree, op, "into", into); err != nil {
			return nil, nil, nil, err
		}
		return []string{into}, nil, nil, nil
	}
	switch op.Op {
	case "replace":
		r, at, _, byMarker, err := findEditQuote(tree, op)
		if err != nil {
			return nil, nil, nil, err
		}
		if required, err = rangePreconditionBlock(tree, r); err != nil {
			return nil, nil, nil, err
		}
		typed, err := rewrittenTypedBlock(tree, at, r, op, byMarker)
		if err != nil {
			return nil, nil, nil, err
		}
		if typed != nil && typed.ID() != "" {
			rewritten = []string{typed.ID()}
		}
		return required, nil, rewritten, nil
	case "delete":
		target, err := resolveDelete(tree, op)
		if err != nil {
			return nil, nil, nil, err
		}
		if op.Block != "" {
			required = []string{op.Block}
		} else if required, err = rangePreconditionBlock(tree, target.text); err != nil {
			return nil, nil, nil, err
		}
		removed, err = deletePreconditionBlocks(tree, target)
		return required, removed, nil, err
	case "retype", "delete_row", "delete_column":
		if err := requireBlock(tree, op, "block", op.Block); err != nil {
			return nil, nil, nil, err
		}
		return []string{op.Block}, nil, nil, nil
	case "insert", "move":
		required, removed, err = anchoredPreconditionBlocks(tree, op)
		return required, removed, nil, err
	default:
		return nil, nil, nil, nil
	}
}

func deletePreconditionBlocks(tree *batchTree, target deleteTarget) ([]int, error) {
	if target.block != "" {
		return tree.valid.BlockRemoval(target.block, target.held)
	}
	removed, err := tree.valid.TextblockRemoval(target.text)
	if err != nil {
		return nil, invalidSchemaOp("find", err)
	}
	return removed, nil
}

func rewrittenTypedBlock(tree *batchTree, at pmdoc.TextblockAt, r pmdoc.Range, op model.EditOp, byMarker bool) (*pmdoc.Node, error) {
	if at.Node.Type != "paragraph" || len(at.Ancestors) == 0 || !pmdoc.IsTypedBlock(at.Ancestors[0].Type) {
		return nil, nil
	}
	with, err := readReplacementWith(tree, at, r, op, byMarker)
	if err != nil || !with.blocks {
		return nil, err
	}
	var rewritten *pmdoc.Node
	for _, ancestor := range at.Ancestors {
		if !pmdoc.IsTypedBlock(ancestor.Type) || !pmdoc.RewritesBlock(with.parsed.Children, ancestor) {
			break
		}
		rewritten = ancestor
	}
	return rewritten, nil
}

func anchoredPreconditionBlocks(tree *batchTree, op model.EditOp) (required []string, taken []int, err error) {
	required = make([]string, 0, 2)
	if op.Op == "move" && op.Block != "" {
		if err := requireBlock(tree, op, "block", op.Block); err != nil {
			return nil, nil, err
		}
		required = append(required, op.Block)
		if taken, err = tree.valid.BlockRemoval(op.Block, nil); err != nil {
			return nil, nil, err
		}
	}
	anchor, after, err := anchorOf(op)
	if err != nil {
		return nil, nil, err
	}
	field := anchorField(after)
	if blockID, ok := strings.CutPrefix(anchor, "block:"); ok {
		if blockID == "" {
			return nil, nil, invalidOp("block")
		}
		if err := requireBlock(tree, op, field, blockID); err != nil {
			return nil, nil, err
		}
		required = append(required, blockID)
	} else if anchor != "start" && anchor != "end" && !strings.HasPrefix(anchor, "heading:") {
		anchored, err := quotePreconditionBlock(tree, field, anchor, op.Occurrence)
		if err != nil {
			return nil, nil, err
		}
		required = append(required, anchored...)
	}
	if len(required) == 0 {
		return nil, nil, &ErrInvalidPrecondition{Reason: fmt.Sprintf(
			"%s anchored on %q names no block to guard. The document token guards that operation.", op.Op, anchor,
		)}
	}
	return required, taken, nil
}

func quotePreconditionBlock(tree *batchTree, field, quote string, occurrence *int) ([]string, error) {
	range_, _, _, err := quoteInOneTextblock(tree, field, quote, occurrence)
	if err != nil {
		return nil, err
	}
	return rangePreconditionBlock(tree, range_)
}

func rangePreconditionBlock(tree *batchTree, r pmdoc.Range) ([]string, error) {
	blockID := tree.valid.BlockIDForRange(r)
	if blockID == "" {
		return nil, &ErrInvalidPrecondition{Reason: "document token is required for a quote spanning blocks"}
	}
	return []string{blockID}, nil
}

func requireBlock(tree *batchTree, op model.EditOp, field, blockID string) error {
	valid, err := tree.validated("BlockRange")
	if err != nil {
		return err
	}
	if _, err = valid.BlockRange(blockID); err != nil {
		return blockNotFound(tree, op, field, blockID, err)
	}
	return nil
}
