//go:build testhooks

package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// EditAnswerForTest is what an edit makes of a document: each top-level block with every attribute, the
// whole text, the place in it of each block that has an id, and an EditFactsForTest as JSON. Of a
// refused edit it holds Refusal alone: each RefusalPartForTest of the error's chain, as JSON. Miscount
// says how one read of the whole text by the codec differs from what the edit took for it.
type EditAnswerForTest struct {
	Blocks   []json.RawMessage   `json:"blocks,omitempty"`
	Markdown string              `json:"markdown,omitempty"`
	Offsets  []pmdoc.BlockOffset `json:"offsets,omitempty"`
	Counts   pmdoc.DocumentSize  `json:"counts,omitzero"`
	Facts    string              `json:"facts,omitempty"`
	Refusal  string              `json:"refusal,omitempty"`
	Miscount string              `json:"miscount,omitempty"`
}

// EditFactsForTest is what an edit says beside the document that it makes. Shows is its answer's
// words, before they are cut to the length of an answer: the id of each block whose Markdown they
// quote, and each line that names a block. Excused is the blocks that read back otherwise before the
// edit and that the edit changed.
type EditFactsForTest struct {
	Changed      bool                          `json:"changed"`
	Unchanged    []int                         `json:"unchanged,omitempty"`
	Wrote        [][]string                    `json:"wrote,omitempty"`
	RemovedMarks []string                      `json:"removedMarks,omitempty"`
	Moved        []string                      `json:"moved,omitempty"`
	Unguarded    []model.EditBlockPrecondition `json:"unguarded,omitempty"`
	Excused      []pmdoc.StoredMisread         `json:"excused,omitempty"`
	AddedAsks    []AddedAskBlock               `json:"addedAsks,omitempty"`
	RewordedAsks []AddedAskBlock               `json:"rewordedAsks,omitempty"`
	Shows        []string                      `json:"shows,omitempty"`
}

// RefusalPartForTest is one error of a refusal's chain with its exported fields. A field that holds an
// error is the chain of that error.
type RefusalPartForTest struct {
	Type    string         `json:"type"`
	Message string         `json:"message"`
	Fields  map[string]any `json:"fields,omitempty"`
}

// AnswerEditForTest answers ops on doc as one edit by the rules of codec, as the server does up to its
// first question to the database, and leaves doc as it was. It tries a document that is too large one
// time alone, where the server tries it again without the links of its images.
func AnswerEditForTest(ctx context.Context, codec doctext.Codec, doc *pmdoc.Node, ops []model.EditOp, guard model.EditPrecondition) (EditAnswerForTest, error) {
	if len(ops) == 0 {
		return EditAnswerForTest{}, errors.New("an edit without an operation has no answer to compare")
	}
	current, before, err := documentForTest(ctx, codec, doc)
	if err != nil {
		return EditAnswerForTest{}, err
	}
	write := batchWrite{ops: ops, precondition: &guard, removal: guard.Removal, working: notInTransaction, codec: codec}
	answered, refused := write.answerForTest(ctx, current, before, doc)
	return answered.answer(doc, refused)
}

// AnswerSuggestionForTest accepts or rejects the suggestion in doc whose mark is id, by the rules of
// codec, as the server does up to its first question to the database, and leaves doc as it was. An
// accepted one writes with.
func AnswerSuggestionForTest(ctx context.Context, codec doctext.Codec, doc *pmdoc.Node, id, with string, accept bool) (EditAnswerForTest, error) {
	current, before, err := documentForTest(ctx, codec, doc)
	if err != nil {
		return EditAnswerForTest{}, err
	}
	mark := pmdoc.MarkRef{Type: string(MarkSuggestion), ID: id}
	decision := suggestionDecision{id: id, with: pmdoc.LineFeeds(with), accept: accept, row: func() (pmdoc.PlaceRow, error) { return pmdoc.PlaceRow{Mark: mark}, nil }}
	answered, refused := decision.answerForTest(ctx, codec, current, before)
	return answered.answer(doc, refused)
}

func documentForTest(ctx context.Context, codec doctext.Codec, doc *pmdoc.Node) (pmdoc.ValidDocument, *pmdoc.RenderedDocument, error) {
	current, err := pmdoc.ValidateDocument(doc.Clone(), "the document of an edit")
	if err != nil {
		return pmdoc.ValidDocument{}, nil, err
	}
	before, err := renderedDocumentOf(pmdoc.ServedSchema(), current)
	if err != nil {
		return pmdoc.ValidDocument{}, nil, err
	}
	if storedTextOf(ctx, codec) == nil {
		before.Layout = before.Layout.WithReading(pmdoc.ReadWhole(current.Node(), before.Markdown))
	}
	return current, before, nil
}

type answeredForTest struct {
	batch     editBatch
	outcome   EditOutcome
	written   renderedTree
	counts    pmdoc.DocumentSize
	unguarded []model.EditBlockPrecondition
	excused   []pmdoc.StoredMisread
	miscount  string
}

func (d suggestionDecision) answerForTest(ctx context.Context, codec doctext.Codec, current pmdoc.ValidDocument, before *pmdoc.RenderedDocument) (answeredForTest, error) {
	start := validatedBatchTree(current).answeredBy(codec)
	start.rendered = before
	decided, err := d.apply(ctx, start)
	if err != nil {
		return answeredForTest{}, err
	}
	batch := editBatch{beforeTree: current.Node(), tree: decided.tree, operations: 1, editor: decided.editor}
	answered := answeredForTest{batch: batch}
	var valid pmdoc.ValidDocument
	if answered.outcome, valid, answered.written, err = writtenBatch(ctx, batch, 1, func() (*pmdoc.RenderedDocument, error) { return before, nil }, notInTransaction); err != nil {
		return answeredForTest{}, err
	}
	if answered.written, err = writtenRendering(&answered.written, valid); err != nil {
		return answeredForTest{}, err
	}
	measure := batchWrite{batch: batch, text: storedTextOf(ctx, codec)}
	answered.counts, err = measure.measure(answered.written, answered.written.markdown)
	return answered, err
}

func (a answeredForTest) answer(doc *pmdoc.Node, refused error) (EditAnswerForTest, error) {
	if errors.Is(refused, doctext.ErrNoAnswer) {
		return EditAnswerForTest{}, refused
	}
	if refused != nil {
		refusal, err := json.Marshal(refusalPartsForTest(refused))
		return EditAnswerForTest{Refusal: string(refusal)}, err
	}
	return a.describe(doc)
}

func (w *batchWrite) answerForTest(ctx context.Context, current pmdoc.ValidDocument, before *pmdoc.RenderedDocument, doc *pmdoc.Node) (answeredForTest, error) {
	var answered answeredForTest
	if w.precondition.ChecksContent() && HasTableAnchorMutation(w.ops) {
		start := newBatchTree(current.Node()).answeredBy(w.codec)
		start.rendered = before
		err := askEditor(ctx, start, agentChanges(w.ops))
		if err != nil {
			return answeredForTest{}, err
		}
		if w.prevalidated, err = prevalidateBatch(start, w.ops, *w.precondition, func(tree *batchTree, op model.EditOp) (tableAnchorSnapshot, bool, error) {
			snapshot, _, table, err := tableAnchorCheck(tree, op)
			return snapshot, table, err
		}, w.working); err != nil {
			return answeredForTest{}, err
		}
	}
	inSchema := func() error { return nil }
	err := func() error {
		start, err := editTree(current, func() (*pmdoc.Node, error) { return doc.Clone(), nil })
		if err != nil {
			return err
		}
		start.answeredBy(w.codec).rendered = before
		if w.precondition.ChecksContent() {
			_, answered.unguarded, err = w.runGuarded(ctx, start)
		} else {
			stampAskBlockIDs(start.node)
			if err := askEditor(ctx, start, agentChanges(w.ops)); err != nil {
				return err
			}
			w.batch, err = applyUnguardedBatch(start, w.ops, w.removal, func(tree *batchTree, op model.EditOp) error {
				_, _, _, err := tableAnchorCheck(tree, op)
				return err
			}, w.working)
		}
		if err != nil {
			return err
		}
		if answered.batch, err = settleBatchTree(w.batch); err != nil {
			return err
		}
		w.outcome, w.valid, w.written, err = writtenBatch(ctx, answered.batch, len(w.ops), func() (*pmdoc.RenderedDocument, error) { return before, nil }, w.working)
		return err
	}()
	if err != nil {
		return answeredForTest{}, invalidBlockPointerOp(joinedSchemaError(err, inSchema))
	}
	answered.outcome = w.outcome
	if answered.written, err = writtenRendering(&w.written, w.valid); err != nil {
		return answeredForTest{}, invalidBlockPointerOp(joinedSchemaError(err, inSchema))
	}
	if !w.valid.Node().EqualWithBlockIDs(doc) {
		previous := renderedTree{tree: current.Node(), markdown: before.Markdown}
		if answered.excused, err = judgeWrittenTree(ctx, growthOf(previous, answered.written, nil), before, answered.written, w); err != nil {
			return answeredForTest{}, invalidBlockPointerOp(err)
		}
	}
	if answered.counts, err = w.measure(answered.written, answered.written.markdown); err != nil || w.text == nil || !w.reading.Known() {
		return answered, err
	}
	whole, err := pmdoc.ReadWholeBy(w.text, answered.written.tree, answered.written.markdown)
	if err == nil && whole != w.reading {
		answered.miscount = fmt.Sprintf("the edit takes %+v for the whole text, which reads as %+v", w.reading, whole)
	}
	return answered, err
}

func (a answeredForTest) describe(doc *pmdoc.Node) (EditAnswerForTest, error) {
	answer := EditAnswerForTest{Markdown: a.written.markdown, Offsets: a.written.offsets, Counts: a.counts, Miscount: a.miscount}
	for _, block := range a.written.tree.Children {
		encoded, err := pmdoc.NodeJSONForTest(block)
		if err != nil {
			return EditAnswerForTest{}, err
		}
		answer.Blocks = append(answer.Blocks, encoded)
	}
	facts, err := json.Marshal(a.facts(doc))
	answer.Facts = string(facts)
	return answer, err
}

func (a answeredForTest) facts(doc *pmdoc.Node) EditFactsForTest {
	facts := EditFactsForTest{
		Changed: a.outcome.Changed, Unchanged: a.outcome.Unchanged, Moved: slices.Sorted(maps.Keys(a.batch.moveBlocks)),
		Unguarded: a.unguarded, AddedAsks: a.outcome.AddedAskBlocks,
	}
	for _, write := range a.batch.written {
		facts.Wrote = append(facts.Wrote, write.ids)
	}
	marks := slices.SortedFunc(maps.Keys(a.batch.removedMarks), func(a, b pmdoc.MarkRef) int {
		return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.ID, b.ID))
	})
	for _, mark := range marks {
		facts.RemovedMarks = append(facts.RemovedMarks, fmt.Sprintf("%+v: %+v", mark, a.batch.removedMarks[mark]))
	}
	for _, block := range a.excused {
		if changedForTest(doc, a.written.tree, block.Block) {
			facts.Excused = append(facts.Excused, block)
		}
	}
	for _, ask := range a.outcome.reworded {
		facts.RewordedAsks = append(facts.RewordedAsks, AddedAskBlock{ID: ask.id, Question: ask.question})
	}
	if !a.outcome.Changed {
		return facts
	}
	for _, entry := range a.batch.readBackEntries(a.written.tree, a.written.markdown, a.written.offsets) {
		facts.Shows = append(facts.Shows, cmp.Or(entry.of, entry.text))
	}
	return facts
}

func changedForTest(before, after *pmdoc.Node, id string) bool {
	held := func(tree *pmdoc.Node) (found *pmdoc.Node) {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if found == nil && node.ID() == id {
				found = node
			}
			return found == nil
		})
		return found
	}
	was, now := held(before), held(after)
	return was == nil || now == nil || !now.EqualWithBlockIDs(was)
}

func refusalPartsForTest(err error) []RefusalPartForTest {
	part := RefusalPartForTest{Type: fmt.Sprintf("%T", err), Message: err.Error()}
	if fields, holds := fieldsForTest(reflect.Indirect(reflect.ValueOf(err))).(map[string]any); holds {
		part.Fields = fields
	}
	parts := []RefusalPartForTest{part}
	switch wrapper := err.(type) {
	case interface{ Unwrap() error }:
		if cause := wrapper.Unwrap(); cause != nil {
			parts = append(parts, refusalPartsForTest(cause)...)
		}
	case interface{ Unwrap() []error }:
		for _, cause := range wrapper.Unwrap() {
			parts = append(parts, refusalPartsForTest(cause)...)
		}
	}
	return parts
}

func fieldsForTest(value reflect.Value) any {
	if !value.IsValid() {
		return nil
	}
	switch held := value.Interface().(type) {
	case pmdoc.Mark:
		encoded, err := pmdoc.NodeJSONForTest(&pmdoc.Node{Type: "text", Marks: []pmdoc.Mark{held}})
		if err != nil {
			return err.Error()
		}
		return json.RawMessage(encoded)
	case json.RawMessage:
		return held
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if value.IsNil() {
			return nil
		}
		if cause, fails := value.Interface().(error); fails {
			return refusalPartsForTest(cause)
		}
		return fieldsForTest(value.Elem())
	case reflect.Slice:
		items := make([]any, value.Len())
		for index := range items {
			items[index] = fieldsForTest(value.Index(index))
		}
		return items
	case reflect.Struct:
		fields := map[string]any{}
		for _, field := range reflect.VisibleFields(value.Type()) {
			if field.IsExported() && !field.Anonymous {
				fields[field.Name] = fieldsForTest(value.FieldByIndex(field.Index))
			}
		}
		if len(fields) == 0 {
			return nil
		}
		return fields
	}
	return value.Interface()
}
