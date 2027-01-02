package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type editorRequest struct {
	Op         string         `json:"op"`
	Changes    []editorChange `json:"changes"`
	Given      []editorGiven  `json:"given"`
	BlockCount int            `json:"blockCount"`
	Footnotes  []string       `json:"footnotes"`
	FreshIDs   []string       `json:"freshIds"`
	HeldIDs    map[string]int `json:"heldIds"`
	Words      []string       `json:"words"`
	Limits     editorLimits   `json:"limits"`
}

type editorChange struct {
	model.EditOp
	Index string       `json:"index,omitempty"`
	At    []editorSpan `json:"at,omitempty"`
	Mark  string       `json:"mark,omitempty"`
}

func agentChanges(ops []model.EditOp) []editorChange {
	changes := make([]editorChange, len(ops))
	for index, op := range ops {
		op = withLineFeeds(op)
		if op.Op == "accept" || op.Op == "reject" {
			op.Op = ""
		}
		changes[index] = editorChange{EditOp: op, Index: string(op.Index)}
	}
	return changes
}

type editorGiven struct {
	Is   string     `json:"is"`
	Unit editorUnit `json:"unit"`
}

type editorUnit struct {
	At       int             `json:"at"`
	Node     json.RawMessage `json:"node"`
	Markdown string          `json:"markdown"`
}

type editorLimits struct {
	Elements int `json:"elements"`
	Cells    int `json:"cells"`
}

type editorAnswer struct {
	Is      string           `json:"is,omitempty"`
	Needs   []editorNeed     `json:"needs,omitzero"`
	Steps   []editorStepped  `json:"steps,omitzero"`
	Refused *editorRefused   `json:"refused,omitempty"`
	Settled []editorWritten  `json:"settled,omitzero"`
	Blocks  []*string        `json:"blocks,omitzero"`
	Error   *editorException `json:"error,omitempty"`
}

type editorException struct {
	Message string `json:"message"`
	Stack   string `json:"stack,omitempty"`
}

type editorNeed struct {
	Is    string   `json:"is"`
	At    []int    `json:"at,omitzero"`
	Words []string `json:"words,omitzero"`
	IDs   []string `json:"ids,omitzero"`
	Count int      `json:"count,omitempty"`
}

type editorStepped struct {
	Guard   editorGuard       `json:"guard"`
	Deleted *editorDeleted    `json:"deleted,omitempty"`
	Read    []json.RawMessage `json:"read,omitzero"`
	Put     []editorPut       `json:"put"`
}

type editorGuard struct {
	QuoteBlock *string `json:"quoteBlock,omitempty"`
	Removes    []int   `json:"removes,omitzero"`
	Rewrites   *string `json:"rewrites,omitempty"`
}

type editorDeleted struct {
	Block *string  `json:"block,omitempty"`
	Held  []string `json:"held"`
}

type editorPut struct {
	Where editorWhere       `json:"where"`
	Nodes []json.RawMessage `json:"nodes"`
}

type editorWhere struct {
	Is   string `json:"is"`
	Of   []int  `json:"of,omitzero"`
	From int    `json:"from"`
	To   int    `json:"to"`
}

type editorWritten struct {
	Put      editorPut              `json:"put"`
	Markdown string                 `json:"markdown"`
	Starts   []int                  `json:"starts"`
	Offsets  []doctext.EditorOffset `json:"offsets"`
	Grew     editorCounts           `json:"grew"`
	Same     bool                   `json:"same"`
}

type editorCounts struct {
	Elements int `json:"elements"`
	Nodes    int `json:"nodes"`
	Cells    int `json:"cells"`
}

type editorRefused struct {
	Change  int               `json:"change"`
	Guard   *editorGuard      `json:"guard,omitempty"`
	Read    []json.RawMessage `json:"read,omitzero"`
	Refusal json.RawMessage   `json:"refusal"`
}

type editorEdit struct {
	codec   doctext.Codec
	before  *pmdoc.RenderedDocument
	steps   []editorStep
	refused *refusedChange
	settled *pmdoc.Node
	changes []doctext.Change
}

type editorStep struct {
	valid   pmdoc.ValidDocument
	guard   editorGuard
	deleted deleteTarget
}

type refusedChange struct {
	change int
	err    error
}

const editorCalls = 4

func noEditorAnswer(err error) error {
	return fmt.Errorf("%w: the answer to an edit: %v", doctext.ErrUnavailable, err)
}

func editorOf(codec doctext.Codec) (doctext.Editor, bool) {
	if codec == nil {
		return nil, false
	}
	return codec.Editor()
}

func (t *batchTree) unanswered() error {
	if _, rules := editorOf(t.codec); !rules || t.editor != nil {
		return nil
	}
	if _, invalid := t.validated("the batch of edits"); invalid != nil {
		return nil
	}
	return noEditorAnswer(errors.New("nothing asked for it"))
}

func askEditor(ctx context.Context, start *batchTree, changes []editorChange) error {
	editor, rules := editorOf(start.codec)
	valid, invalid := start.validated("the batch of edits")
	if !rules || invalid != nil {
		return nil
	}
	run, err := editorRunOn(ctx, start, valid, changes)
	if err != nil {
		return err
	}
	answer, err := run.ask(ctx, editor, "edit document")
	if err != nil {
		return err
	}
	if start.editor, err = run.edit(answer); err != nil {
		return noEditorAnswer(err)
	}
	return nil
}

func findBlocks(ctx context.Context, start *batchTree, ops []model.EditOp) ([]*string, error) {
	editor, _ := editorOf(start.codec)
	valid, err := start.validated("the blocks that hold a quote")
	if err != nil {
		return nil, err
	}
	run, err := editorRunOn(ctx, start, valid, agentChanges(ops))
	if err != nil {
		return nil, err
	}
	answer, err := run.ask(ctx, editor, "find blocks")
	if err != nil {
		return nil, err
	}
	if answer.Is != "found" || len(answer.Blocks) != len(ops) {
		return nil, noEditorAnswer(fmt.Errorf("an answer of the kind %q names %d blocks for %d quotes", answer.Is, len(answer.Blocks), len(ops)))
	}
	return answer.Blocks, nil
}

func editorRunOn(ctx context.Context, start *batchTree, valid pmdoc.ValidDocument, changes []editorChange) (*editorRun, error) {
	run := &editorRun{codec: start.codec, before: start.rendered, start: valid, changes: changes}
	if served := pmdoc.ServedSchema(); run.before == nil || run.before.Layout == nil || run.before.Schema != served {
		written, err := renderedThrough(storedTextOf(ctx, start.codec), valid.Node())
		if err != nil {
			return nil, documentSchemaError(err)
		}
		run.before = &pmdoc.RenderedDocument{Tree: written.tree, Markdown: written.markdown, Offsets: written.offsets, Layout: written.layout, Schema: served}
	}
	return run, nil
}

func (r editorRun) ask(ctx context.Context, editor doctext.Editor, op string) (*editorAnswer, error) {
	request, err := r.request(op)
	if err != nil {
		return nil, err
	}
	for range editorCalls {
		encoded, err := json.Marshal(request)
		if err != nil {
			return nil, err
		}
		given, err := editor.Edit(ctx, encoded)
		if err != nil {
			return nil, err
		}
		var answer editorAnswer
		if err := decodeExactly(given, &answer); err != nil {
			return nil, noEditorAnswer(err)
		}
		if !answer.missing() {
			return &answer, nil
		}
		if err := request.give(answer.Needs, r.start.Node()); err != nil {
			return nil, noEditorAnswer(err)
		}
	}
	return nil, noEditorAnswer(fmt.Errorf("it lacks a part of the document after %d calls", editorCalls))
}

func (a *editorAnswer) missing() bool {
	return a.Is == "missing" && len(a.Needs) > 0 && a.Steps == nil && a.Refused == nil && a.Settled == nil && a.Error == nil
}

func (a *editorAnswer) check(changes int) error {
	whole := len(a.Steps) == changes
	switch {
	case a.Error != nil:
		return fmt.Errorf("the editor's code ended with %q", a.Error.Message)
	case a.Steps == nil || a.Needs != nil || a.Blocks != nil || len(a.Steps) > changes:
	case a.Is == "settled" && a.Settled != nil && a.Refused == nil && whole:
		return nil
	case a.Is == "refused" && a.Settled == nil && a.Refused != nil && a.Refused.Change >= 0 && a.Refused.Change < changes && (whole || a.Refused.Change == len(a.Steps)):
		return nil
	}
	return fmt.Errorf("the parts of an answer of the kind %q with %d steps to %d changes do not belong together", a.Is, len(a.Steps), changes)
}

type editorRun struct {
	codec   doctext.Codec
	before  *pmdoc.RenderedDocument
	start   pmdoc.ValidDocument
	changes []editorChange
	nested  bool
}

func (r editorRun) request(op string) (*editorRequest, error) {
	tree := r.start.Node()
	laidOut := r.before.Layout.Blocks()
	if len(laidOut) != len(tree.Children) {
		return nil, fmt.Errorf("the stored text has %d blocks, and its document %d", len(laidOut), len(tree.Children))
	}
	encoded, err := pmdoc.EncodeBlocks(tree.Children)
	if err != nil {
		return nil, err
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(encoded, &blocks); err != nil {
		return nil, err
	}
	request := &editorRequest{
		Op: op, Changes: r.changes, BlockCount: len(blocks), Footnotes: append([]string{}, pmdoc.FootnoteDefinitionLabels(tree)...),
		HeldIDs: map[string]int{}, Words: []string{}, Limits: editorLimits{Elements: pmdoc.MaxDocumentElements, Cells: pmdoc.MaxTablePaddingCells},
	}
	for index, block := range laidOut {
		request.Given = append(request.Given, editorGiven{Is: "block", Unit: editorUnit{
			At: index, Node: blocks[index], Markdown: r.before.Markdown[block.From:block.To],
		}})
	}
	ids := 0
	for _, change := range r.changes {
		written := change.Markdown + change.With
		ids += 4 + 4*strings.Count(written, "\n") + 2*strings.Count(written, "|")
	}
	request.mint(ids)
	return request, nil
}

func (r *editorRequest) mint(count int) {
	for len(r.FreshIDs) < count {
		r.FreshIDs = append(r.FreshIDs, pmdoc.MintBlockID())
	}
}

func (r *editorRequest) give(needs []editorNeed, tree *pmdoc.Node) error {
	for _, need := range needs {
		switch {
		case need.Is == "fresh ids" && need.Count > len(r.FreshIDs) && need.Count <= pmdoc.MaxDocumentElements:
			r.mint(need.Count)
		case need.Is == "count of ids" && len(need.IDs) > 0:
			for _, id := range need.IDs {
				r.HeldIDs[id] = 0
			}
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if _, asked := r.HeldIDs[node.ID()]; asked {
					r.HeldIDs[node.ID()]++
				}
				return true
			})
		case need.Is == "blocks with words" && len(need.Words) > 0:
			r.Words = append(r.Words, need.Words...)
		default:
			return fmt.Errorf("it asks for %q, which it has or cannot have", need.Is)
		}
	}
	return nil
}

func (r editorRun) edit(answer *editorAnswer) (*editorEdit, error) {
	if err := answer.check(len(r.changes)); err != nil {
		return nil, err
	}
	edit := &editorEdit{codec: r.codec, before: r.before}
	valid := r.start
	for index, step := range answer.Steps {
		refused, err := r.refusedRead(index, step.Read, valid.Node())
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", index, err)
		}
		if refused != nil {
			edit.refused = &refusedChange{change: index, err: refused}
			return edit, nil
		}
		next, err := step.applied(r.changes[index], valid)
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", index, err)
		}
		if r.changes[index].Op == "move" {
			if refused := refuseOptionMovedOutOfOpenAsk(valid.Node(), next.valid.Node(), r.changes[index].Block); refused != nil {
				edit.refused = &refusedChange{change: index, err: refused}
				return edit, nil
			}
		}
		edit.steps = append(edit.steps, next)
		valid = next.valid
	}
	var err error
	if answer.Refused != nil {
		edit.refused, err = r.refusedChange(answer.Refused, valid.Node())
	} else {
		edit.settled, edit.changes, err = r.settle(answer.Settled, valid)
	}
	return edit, err
}

func (r editorRun) refusedRead(change int, read []json.RawMessage, tree *pmdoc.Node) (refusal, broken error) {
	if read == nil {
		return nil, nil
	}
	blocks, err := editorNodes(read)
	if err != nil {
		return nil, err
	}
	refused := pmdoc.RefuseUncreatable(&pmdoc.Node{Type: "doc", Children: blocks}, tree)
	switch op := r.changes[change].Op; {
	case op == "insert" && len(blocks) > 0 && blocks[0].Type == "table_row":
		return invalidSchemaOp("markdown", refused), nil
	case op == "insert":
		return invalidMarkdownOp("markdown", uploadRefusal(refused)), nil
	case op == "replace":
		return invalidMarkdownOp("with", uploadRefusal(refused)), nil
	case op == "retype":
		return invalidSchemaOp("attributes", refused), nil
	case op == "accept":
		return uploadRefusal(refused), nil
	default:
		return nil, fmt.Errorf("a %q reads no text", op)
	}
}

func (r editorRun) refusedChange(refused *editorRefused, tree *pmdoc.Node) (*refusedChange, error) {
	refusal, err := r.refusedRead(refused.Change, refused.Read, tree)
	if err == nil && refusal == nil {
		place := refusalPlace{tree: tree}
		if !r.nested {
			retried := r
			retried.nested = true
			place.retry = retried.edit
		}
		refusal, err = refusalOf(refused.Refusal, place)
	}
	if err != nil {
		return nil, fmt.Errorf("the refusal of change %d: %w", refused.Change, err)
	}
	return &refusedChange{change: refused.Change, err: refusal}, nil
}

func (s editorStepped) applied(change editorChange, before pmdoc.ValidDocument) (editorStep, error) {
	if (s.Deleted != nil) != (change.Op == "delete") {
		return editorStep{}, fmt.Errorf("a %q names what it deletes: %t", change.Op, s.Deleted != nil)
	}
	step := editorStep{guard: s.Guard}
	if s.Deleted != nil {
		step.deleted.held = make(map[string]struct{}, len(s.Deleted.Held))
		for _, id := range s.Deleted.Held {
			step.deleted.held[id] = struct{}{}
		}
		if s.Deleted.Block != nil {
			step.deleted.block = *s.Deleted.Block
		}
	}
	tree, err := withPuts(before.Node(), s.Put)
	if err == nil {
		step.valid, err = before.Edited(tree, "a step of the editor's code")
	}
	return step, err
}

func editorNodes(encoded []json.RawMessage) ([]*pmdoc.Node, error) {
	var nodes []*pmdoc.Node
	for _, one := range encoded {
		node, err := doctext.EditorBlock(one)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func withPuts(tree *pmdoc.Node, puts []editorPut) (*pmdoc.Node, error) {
	var next []int
	for index, put := range slices.Backward(puts) {
		where := put.Where
		if (where.Is != "children" || len(where.Of) == 0) && (where.Is != "blocks" || where.Of != nil) {
			return nil, fmt.Errorf("the nodes %d go to %q at %v, where the server puts none", index, where.Is, where.Of)
		}
		if next != nil && slices.Compare(slices.Concat(where.Of, []int{where.To}), next) > 0 {
			return nil, fmt.Errorf("the nodes %d do not stand before those that follow them", index)
		}
		next = slices.Concat(where.Of, []int{where.From})
		nodes, err := editorNodes(put.Nodes)
		if err != nil {
			return nil, err
		}
		if tree, err = withNodes(tree, where.Of, where.From, where.To, nodes); err != nil {
			return nil, err
		}
	}
	return tree, nil
}

func withNodes(node *pmdoc.Node, path []int, from, to int, nodes []*pmdoc.Node) (*pmdoc.Node, error) {
	if len(path) == 0 {
		if from < 0 || to < from || to > len(node.Children) {
			return nil, fmt.Errorf("a %q has no nodes %d to %d", node.Type, from, to)
		}
		return withChildren(node, slices.Concat(node.Children[:from], nodes, node.Children[to:])), nil
	}
	if path[0] < 0 || path[0] >= len(node.Children) {
		return nil, fmt.Errorf("a %q has no node %d", node.Type, path[0])
	}
	child, err := withNodes(node.Children[path[0]], path[1:], from, to, nodes)
	if err != nil {
		return nil, err
	}
	children := slices.Clone(node.Children)
	children[path[0]] = child
	return withChildren(node, children), nil
}

func (r editorRun) settle(written []editorWritten, after pmdoc.ValidDocument) (*pmdoc.Node, []doctext.Change, error) {
	start := r.start.Node()
	var blocks []*pmdoc.Node
	var changes []doctext.Change
	at := 0
	keep := func(to int) {
		for ; at < to; at++ {
			if block := start.Children[at]; !block.EqualWithBlockIDs(r.before.Tree.Children[at]) {
				changes = append(changes, doctext.Change{From: at, To: at + 1, Blocks: []*pmdoc.Node{block}})
			}
			blocks = append(blocks, start.Children[at])
		}
	}
	for index, text := range written {
		change, err := text.change()
		if err != nil {
			return nil, nil, fmt.Errorf("the text %d: %w", index, err)
		}
		if change.From < at || change.To > len(start.Children) {
			return nil, nil, fmt.Errorf("the text %d is of the blocks %d to %d, after the one that ends at %d of %d", index, change.From, change.To, at, len(start.Children))
		}
		keep(change.From)
		changes, blocks, at = append(changes, change), append(blocks, change.Blocks...), change.To
	}
	keep(len(start.Children))
	tree := withChildren(start, blocks)
	_, err := after.Edited(tree, "the edit that the editor's code settled")
	return tree, changes, err
}

func (w editorWritten) change() (doctext.Change, error) {
	from, to, starts := w.Put.Where.From, w.Put.Where.To, w.Starts
	if w.Put.Where.Is != "blocks" || w.Put.Where.Of != nil || from < 0 || to < from {
		return doctext.Change{}, fmt.Errorf("it stands for %+v, which are no whole blocks", w.Put.Where)
	}
	blocks, err := editorNodes(w.Put.Nodes)
	if err != nil {
		return doctext.Change{}, err
	}
	if len(starts) != len(blocks) || !slices.IsSorted(starts) || len(starts) > 0 && (starts[0] != 0 || starts[len(starts)-1] > len(w.Markdown)) {
		return doctext.Change{}, fmt.Errorf("its %d blocks start at %v of %d bytes", len(blocks), starts, len(w.Markdown))
	}
	offsets, err := doctext.EditorOffsets(w.Markdown, blocks, w.Offsets)
	return doctext.Change{
		From: from, To: to, Blocks: blocks, Grew: doctext.Counts(w.Grew),
		Written: &doctext.Writing{Markdown: w.Markdown, Starts: starts, Offsets: offsets, Same: w.Same},
	}, err
}

func (e *editorEdit) rendered(ctx context.Context) (*pmdoc.RenderedDocument, error) {
	reading, err := pmdoc.ReadWholeBy(newCodecText(ctx, e.codec), e.before.Tree, e.before.Markdown)
	if err != nil {
		return nil, err
	}
	before := *e.before
	before.Layout = before.Layout.WithoutReading().WithReading(reading)
	after, err := doctext.Splice(ctx, e.codec, &before, e.changes)
	if err != nil && !errors.Is(err, doctext.ErrNoAnswer) && ctx.Err() == nil {
		return nil, noEditorAnswer(err)
	}
	return after, err
}

func (e *editorEdit) writes(rendered *pmdoc.RenderedDocument) bool {
	return e == nil || rendered != nil && e.before.Markdown == rendered.Markdown
}

func (t *batchTree) editorRefuses() bool { return t.editor != nil && t.change >= len(t.editor.steps) }

func (t *batchTree) editorStep() (deleteTarget, *pmdoc.Node, error) {
	if t.editorRefuses() {
		return deleteTarget{}, nil, t.editor.refused.err
	}
	step := t.editor.steps[t.change]
	return step.deleted, step.valid.Node(), nil
}

func (t *batchTree) editorGuard() editorGuard { return t.editor.steps[t.change].guard }

func (g editorGuard) quoted() ([]string, error) {
	if g.QuoteBlock == nil {
		return guardedQuote("")
	}
	return guardedQuote(*g.QuoteBlock)
}
