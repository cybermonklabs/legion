package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/logtest"
)

var (
	paritySeed  = flag.Uint64("parity.seed", 7430, "the seed of TestTheIncrementalPathAnswersWhatTheWholePathAnswers's generated cases")
	parityCases = flag.Int("parity.cases", 300, "how many cases TestTheIncrementalPathAnswersWhatTheWholePathAnswers generates")
)

const operationSchemaAsk = ":::ask{#q1 urgency=\"low\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Friday\n- Monday\n:::\n"

// minutesCreatableSchema is the embedded schema with plan_task's minutes attribute size creatable
// or not: one that cannot create it writes the bridged spelling `30m`, one that can writes `30`.
func minutesCreatableSchema(t *testing.T, creatable bool) BlockSchema {
	t.Helper()
	schema := schemaContextFixture(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "plan_task" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			attribute := &schema.Types[index].Attributes[attr]
			if attribute.Name != "size" {
				continue
			}
			if creatable {
				attribute.CreatableSince = attribute.Since
			} else {
				attribute.CreatableSince = schema.Version + 1
			}
			return schema
		}
	}
	t.Fatal("the embedded schema declares no plan_task size attribute")
	return schema
}

// sizedTaskDocument is a task holding size 30, whose body is body, beside an open ask and a
// paragraph, parsed and spelled under schema.
func sizedTaskDocument(t *testing.T, schema SchemaContext, body string) *Node {
	t.Helper()
	tree, err := schema.ParseRendering(":::plan_task{#task}\n" + body + "\n:::\n\n" + operationSchemaAsk + "\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	tree.Children[0].Attrs.Block["size"] = float64(30)
	return tree
}

//nolint:paralleltest // It installs process-wide schemas.
func TestAnOperationRendersUnderTheSchemaItTook(t *testing.T) {
	for _, row := range []struct {
		name      string
		creatable bool
	}{
		{"an install that makes the attribute creatable", true},
		{"an install that makes the attribute uncreatable", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			previous := active.Load()
			t.Cleanup(previous.install)
			if err := Install(minutesCreatableSchema(t, !row.creatable)); err != nil {
				t.Fatal(err)
			}
			operation := CurrentSchemaContext()
			tree := sizedTaskDocument(t, operation, "Work.")
			edited := sizedTaskDocument(t, operation, "Work done.")
			text, offsets, layout, err := operation.RenderWithLayout(tree)
			if err != nil {
				t.Fatal(err)
			}
			wantEdited, err := operation.Render(edited)
			if err != nil {
				t.Fatal(err)
			}
			carried, took := operation.WithoutCarryAskAttributes(tree)
			if !took {
				t.Fatal("the approval carry took nothing off the open ask")
			}
			wantCarry, err := operation.Render(carried)
			if err != nil {
				t.Fatal(err)
			}

			if err := Install(minutesCreatableSchema(t, row.creatable)); err != nil {
				t.Fatal(err)
			}
			installed, err := CurrentSchemaContext().Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			if installed == text {
				t.Fatalf("the install leaves the document spelled %q; the row needs an install that respells size", text)
			}

			document, err := operation.Render(tree)
			if err != nil || document != text {
				t.Fatalf("the document rendered after the install under the operation's schema is %q, %v; want the whole render under it %q", document, err, text)
			}
			spliced, _, _, ok := layout.Splice(text, offsets, []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: len(edited.Children) - 1}}, func(index int) (*Node, error) {
				return edited.Children[index], nil
			})
			if !ok || spliced != wantEdited {
				t.Fatalf("the task's splice after the install is %q, ok=%t; want the whole render under the operation's schema %q", spliced, ok, wantEdited)
			}
			carry, err := operation.Render(carried)
			if err != nil || carry != wantCarry {
				t.Fatalf("the approval carry rendered after the install is %q, %v; want the whole carry under the operation's schema %q", carry, err, wantCarry)
			}
			if err := layout.MeasureBlocks(text, func(index int) (*Node, error) { return tree.Children[index], nil }); err != nil {
				t.Fatalf("measure the layout's blocks after the install: %v", err)
			}
			stream, err := layout.CarryStream(text, offsets, CarryOptions{Mask: CarryAttributes})
			if err != nil || stream.String() != wantCarry {
				t.Fatalf("the approval carry streamed after the install is %q, %v; want the whole carry under the operation's schema %q", stream.String(), err, wantCarry)
			}

			for _, rendered := range []string{document, spliced, carry} {
				back, err := operation.ParseRendering(rendered)
				if err != nil {
					t.Fatalf("parse %q back under the operation's schema: %v", rendered, err)
				}
				if size := back.Children[0].Attrs.Block["size"]; size != float64(30) {
					t.Fatalf("%q parses back holding size %#v, want 30", rendered, size)
				}
				again, err := operation.Render(back)
				if err != nil || again != rendered {
					t.Fatalf("%q parses back as %q, %v; want itself", rendered, again, err)
				}
			}
		})
	}
}

// TestTheIncrementalPathAnswersWhatTheWholePathAnswers runs generated documents and sequences of
// agent edit operations, with schema installs that respell a minutes attribute among them, through
// the whole path and the incremental path, each carrying its own document and layout from one
// operation to the next, once on a whole render's layout with measured records and once on that
// layout holding carried totals. After each operation the two give the same found range, refusal,
// read-back verdict, rendered markdown, token, layout block ends, block ids, flags, measured sizes
// and task totals. The regression rows run beside the generated cases. -parity.seed and
// -parity.cases set the seed and the number of generated cases.
//
//nolint:paralleltest // It installs process-wide schemas.
func TestTheIncrementalPathAnswersWhatTheWholePathAnswers(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	logtest.SetDefault(t, slog.DiscardHandler)
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	var contexts parityContexts
	for index, creatable := range []bool{false, true} {
		compiled, err := CompileSchemaContext(minutesCreatableSchema(t, creatable))
		if err != nil {
			t.Fatal(err)
		}
		contexts[index] = compiled
	}

	t.Run("generated", func(t *testing.T) {
		seed, cases := *paritySeed, *parityCases
		t.Logf("seed %d, S %d", seed, cases)
		failed := 0
		for index := range cases {
			c, err := generateParityCase(contexts, seed, index)
			if err != nil {
				t.Fatalf("generate case %d of seed %d: %v", index, seed, err)
			}
			failure := c.run(contexts)
			if failure == "" {
				continue
			}
			if failed++; failed > 1 {
				t.Errorf("%s: %.400s", c.name, failure)
				continue
			}
			shrunk := shrinkParityCase(c, contexts)
			t.Errorf("%s: %s\n%s\nshrunk to:\n%s%s", c.name, failure, c.describe(contexts), shrunk.describe(contexts), shrunk.run(contexts))
		}
		t.Logf("%d generated cases, %d of them failing", cases, failed)
	})

	for _, row := range parityRegressionRows(t) {
		t.Run("regression/"+row.name, func(t *testing.T) {
			if failure := row.run(contexts); failure != "" {
				t.Errorf("%s\n%s", failure, row.describe(contexts))
			}
		})
	}
}

type parityContexts [2]SchemaContext

func (p parityContexts) of(creatable bool) SchemaContext {
	if creatable {
		return p[1]
	}
	return p[0]
}

type parityOp struct {
	kind      string
	quote     string
	heading   bool
	with      string
	block     string
	after     bool
	index     int
	retype    string
	attrs     map[string]any
	creatable bool
	mid       bool
}

func (op parityOp) String() string {
	if op.kind == "install" {
		return fmt.Sprintf("install creatable=%t mid=%t", op.creatable, op.mid)
	}
	parts := []string{op.kind}
	if op.block != "" {
		parts = append(parts, fmt.Sprintf("block=%q", op.block))
	}
	if op.quote != "" {
		parts = append(parts, fmt.Sprintf("quote=%q heading=%t after=%t", op.quote, op.heading, op.after))
	}
	if op.with != "" {
		parts = append(parts, fmt.Sprintf("with=%q", op.with))
	}
	switch op.kind {
	case "delete_row", "delete_column":
		parts = append(parts, fmt.Sprintf("index=%d", op.index))
	case "retype":
		parts = append(parts, fmt.Sprintf("type=%q attributes=%v", op.retype, op.attrs))
	}
	return strings.Join(parts, " ")
}

type parityCase struct {
	name      string
	creatable bool
	attrs     Attrs
	blocks    []*Node
	ops       []parityOp
}

func (c parityCase) tree() *Node {
	doc := &Node{Type: "doc", Attrs: cloneAttrs(c.attrs), Children: make([]*Node, len(c.blocks))}
	for index, block := range c.blocks {
		doc.Children[index] = cloneNode(block)
	}
	return doc
}

func (c parityCase) describe(contexts parityContexts) string {
	var b strings.Builder
	fmt.Fprintf(&b, "case %s, starting with size creatable=%t\n", c.name, c.creatable)
	markdown, err := contexts.of(c.creatable).Render(c.tree())
	if err != nil {
		fmt.Fprintf(&b, "document does not render: %v\n", err)
	}
	fmt.Fprintf(&b, "document:\n%s", markdown)
	for index, block := range c.blocks {
		fmt.Fprintf(&b, "block %d: %s %q\n", index, block.Type, block.ID())
	}
	for index, op := range c.ops {
		fmt.Fprintf(&b, "operation %d: %s\n", index, op)
	}
	return b.String()
}

func (c parityCase) run(contexts parityContexts) string {
	for _, totals := range []bool{false, true} {
		if failure := c.runArm(contexts, totals); failure != "" {
			return failure
		}
	}
	return ""
}

func (c parityCase) runArm(contexts parityContexts, totals bool) string {
	arm := "measured records"
	if totals {
		arm = "carried totals"
	}
	contexts.of(true).publish()
	wholeDoc, wholeFragment, err := parityYjs(c.tree())
	if err != nil {
		return fmt.Sprintf("%s: write the document into Yjs: %v", arm, err)
	}
	incrementalDoc, incrementalFragment, err := parityYjs(c.tree())
	if err != nil {
		return fmt.Sprintf("%s: write the document into Yjs: %v", arm, err)
	}
	whole := &wholeParitySide{ydoc: wholeDoc, frag: wholeFragment}
	incremental := &incrementalParitySide{ydoc: incrementalDoc, frag: incrementalFragment, totals: totals}
	creatable := c.creatable
	var pending *bool
	wholeNames, incrementalNames := map[string]string{}, map[string]string{}
	for index, op := range c.ops {
		if op.kind == "install" {
			if op.mid {
				target := op.creatable
				pending = &target
			} else {
				creatable = op.creatable
			}
			continue
		}
		schema := contexts.of(creatable)
		mid := func() {}
		if pending != nil {
			mid = contexts.of(*pending).publish
		}
		minted := fmt.Sprintf("op%d", index)
		schema.publish()
		SetBlockIDGenerator(countingMint(minted))
		want := whole.operate(schema, op, mid)
		schema.publish()
		SetBlockIDGenerator(countingMint(minted))
		got := incremental.operate(schema, op, mid)
		want, got = want.renamed(wholeNames, minted), got.renamed(incrementalNames, minted)
		if pending != nil {
			creatable, pending = *pending, nil
		}
		where := fmt.Sprintf("%s, operation %d (%s)", arm, index, op)
		if want.panicked != "" || got.panicked != "" {
			return fmt.Sprintf("%s: the whole path panics with %q and the incremental path with %q", where, want.panicked, got.panicked)
		}
		if diff := parityDiff(want, got); diff != "" {
			return where + ": " + diff
		}
	}
	return ""
}

func parityYjs(tree *Node) (*crdt.Doc, *crdt.YXmlFragment, error) {
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) })
	return doc, fragment, err
}

type parityAnswer struct {
	found, refusal, verdict, markdown, token string
	layout                                   parityLayout
	panicked                                 string
}

type parityLayout struct {
	ends       []uint32
	flags      []blockFlags
	offsets    []BlockOffset
	totals     DocumentTotals
	totalsHeld bool
	tasks      TaskProgress
	tasksHeld  bool
	taskIDs    string
}

func parityLayoutOf(schema SchemaContext, offsets []BlockOffset, layout *Layout) parityLayout {
	answer := parityLayout{ends: layout.ends, flags: layout.flags, offsets: offsets}
	answer.totals, answer.totalsHeld = layout.DocumentTotals()
	answer.tasks, answer.tasksHeld = layout.TasksRecorded()
	ids, err := layout.StoredTaskIDs().IDsForContext(schema)
	if err != nil {
		answer.taskIDs = "refused: " + err.Error()
	} else {
		answer.taskIDs = fmt.Sprint(slices.Collect(ids))
	}
	return answer
}

func (a parityAnswer) renamed(names map[string]string, minted string) parityAnswer {
	count := 0
	for _, offset := range a.layout.offsets {
		if _, named := names[offset.ID]; !named && strings.HasPrefix(offset.ID, minted+"-") {
			count++
			names[offset.ID] = fmt.Sprintf("%s#%d", minted, count)
		}
	}
	if len(names) == 0 {
		return a
	}
	ids := slices.SortedFunc(maps.Keys(names), func(x, y string) int { return len(y) - len(x) })
	pairs := make([]string, 0, 2*len(ids))
	for _, id := range ids {
		pairs = append(pairs, id, names[id])
	}
	replace := strings.NewReplacer(pairs...).Replace
	offsets := slices.Clone(a.layout.offsets)
	for index := range offsets {
		if name, ok := names[offsets[index].ID]; ok {
			offsets[index].ID = name
		}
	}
	a.layout.offsets = offsets
	a.found, a.refusal, a.verdict, a.markdown, a.layout.taskIDs = replace(a.found), replace(a.refusal), replace(a.verdict), replace(a.markdown), replace(a.layout.taskIDs)
	return a
}

func parityDiff(want, got parityAnswer) string {
	for _, field := range []struct {
		name      string
		want, got any
	}{
		{"found range", want.found, got.found},
		{"refusal", want.refusal, got.refusal},
		{"read-back verdict", want.verdict, got.verdict},
		{"rendered markdown", want.markdown, got.markdown},
		{"token", want.token, got.token},
		{"layout block ends", want.layout.ends, got.layout.ends},
		{"block ids (offsets)", want.layout.offsets, got.layout.offsets},
		{"flags", want.layout.flags, got.layout.flags},
		{"measured sizes", fmt.Sprintf("%+v held=%t", want.layout.totals, want.layout.totalsHeld), fmt.Sprintf("%+v held=%t", got.layout.totals, got.layout.totalsHeld)},
		{"task totals", fmt.Sprintf("%+v held=%t ids %s", want.layout.tasks, want.layout.tasksHeld, want.layout.taskIDs), fmt.Sprintf("%+v held=%t ids %s", got.layout.tasks, got.layout.tasksHeld, got.layout.taskIDs)},
	} {
		if reflect.DeepEqual(field.want, field.got) {
			continue
		}
		if wantText, ok := field.want.(string); ok {
			return fmt.Sprintf("%s: the whole path answers %q, the incremental path %q", field.name, wantText, field.got)
		}
		return fmt.Sprintf("%s: the whole path answers %+v, the incremental path %+v", field.name, field.want, field.got)
	}
	return ""
}

func parityError(stage string, err error) string {
	if err == nil {
		return ""
	}
	var classes []string
	for _, class := range []struct {
		name string
		err  error
	}{{"schema", ErrSchema}, {"stand-in", ErrStandIn}, {"target not found", ErrTargetNotFound}, {"move inside itself", ErrMoveInsideItself}} {
		if errors.Is(err, class.err) {
			classes = append(classes, class.name)
		}
	}
	return fmt.Sprintf("%s%T %v %s", stage, err, classes, err.Error())
}

func parityRange(r Range, err error) string {
	if err != nil {
		return "none"
	}
	return fmt.Sprintf("%d-%d", r.From, r.To)
}

func parityToken(schema SchemaContext, tree *Node) (string, error) {
	valid, err := schema.ValidateDocument(tree, "TokenJSON")
	if err != nil {
		return "", err
	}
	encoded, err := valid.TokenJSON(nil)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

type paritySide interface {
	begin(schema SchemaContext) error
	locate(quote string, heading bool) (Range, error)
	need(r Range) error
	needBlock(id string) error
	valid(operation string) (parityValid, error)
	parse(markdown string, opens bool, parent string) (*Node, error)
	finish(out *SparseDocument, answer *parityAnswer)
}

type parityValid interface {
	Splice(r Range, with *Node) (*SparseDocument, error)
	InsertAt(boundary Boundary, with *Node) (*SparseDocument, error)
	BlockBoundary(target Range, after bool) (Boundary, error)
	ListBoundary(target Range, after bool) (Boundary, error)
	DeleteTextblock(r Range) (*SparseDocument, bool, error)
	BlockDescendantIDs(blockID string) ([]string, error)
	DeleteBlockKeeping(blockID string, held map[string]struct{}) (*SparseDocument, error)
	InsertInto(blockID string, parse func(parent string) (*Node, error)) (*SparseDocument, *Node, error)
	RetypeBlock(blockID, typeName string, attributes map[string]any) (*SparseDocument, error)
	DeleteTableRow(blockID string, index int) (*SparseDocument, error)
	DeleteTableColumn(blockID string, index int) (*SparseDocument, error)
	move(blockID string, target Range, after bool) (*SparseDocument, error)
}

func parityOperate(side paritySide, schema SchemaContext, op parityOp, mid func()) (answer parityAnswer) {
	defer func() {
		if recovered := recover(); recovered != nil {
			answer.panicked = fmt.Sprintf("%v\n%s", recovered, debug.Stack())
		}
	}()
	if err := side.begin(schema); err != nil {
		mid()
		answer.refusal = parityError("read: ", err)
		return answer
	}
	out, err := parityApply(side, schema, op, &answer)
	mid()
	if op.block != "" && answer.found != "none" && errors.Is(err, ErrTargetNotFound) {
		err = fmt.Errorf("%w: block %q", ErrTargetNotFound, op.block)
	}
	if err != nil {
		answer.refusal = parityError("", err)
		return answer
	}
	side.finish(out, &answer)
	return answer
}

func parityApply(side paritySide, schema SchemaContext, op parityOp, answer *parityAnswer) (*SparseDocument, error) {
	locate := func(heading bool) (Range, error) {
		r, err := side.locate(op.quote, heading)
		answer.found = parityRange(r, err)
		if err != nil {
			return Range{}, err
		}
		return r, side.need(r)
	}
	switch op.kind {
	case "replace":
		r, err := locate(false)
		if err != nil {
			return nil, err
		}
		inline, err := schema.ParseInline(op.with, NewWriteBudget())
		if err != nil {
			return nil, err
		}
		valid, err := side.valid("Splice")
		if err != nil {
			return nil, err
		}
		return valid.Splice(r, document(&Node{Type: "paragraph", Children: inline}))
	case "insert":
		target, err := locate(op.heading)
		if err != nil {
			return nil, err
		}
		valid, err := side.valid("InsertAt")
		if err != nil {
			return nil, err
		}
		boundary, err := valid.BlockBoundary(target, op.after)
		if err != nil {
			return nil, err
		}
		parent := ""
		if boundary.Holder != nil && IsTypedBlock(boundary.Holder.Type) {
			parent = boundary.Holder.Type
		}
		with, err := side.parse(op.with, parent == "" && boundary.Position == 0, parent)
		if err != nil {
			return nil, err
		}
		if ListContent(with) {
			if boundary, err = valid.ListBoundary(target, op.after); err != nil {
				return nil, err
			}
		}
		return valid.InsertAt(boundary, with)
	case "insert_into":
		if err := side.needBlock(op.block); err != nil {
			return nil, err
		}
		valid, err := side.valid("InsertInto")
		if err != nil {
			return nil, err
		}
		out, _, err := valid.InsertInto(op.block, func(parent string) (*Node, error) { return side.parse(op.with, false, parent) })
		return out, err
	case "delete_block":
		if err := side.needBlock(op.block); err != nil {
			return nil, err
		}
		valid, err := side.valid("DeleteBlock")
		if err != nil {
			return nil, err
		}
		ids, err := valid.BlockDescendantIDs(op.block)
		if err != nil {
			return nil, err
		}
		held := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			held[id] = struct{}{}
		}
		return valid.DeleteBlockKeeping(op.block, held)
	case "delete_text":
		r, err := locate(false)
		if err != nil {
			return nil, err
		}
		valid, err := side.valid("DeleteTextblock")
		if err != nil {
			return nil, err
		}
		if out, removed, err := valid.DeleteTextblock(r); err != nil || removed {
			return out, err
		}
		return valid.Splice(r, document(&Node{Type: "paragraph"}))
	case "move":
		target, err := locate(op.heading)
		if err != nil {
			return nil, err
		}
		if err := side.needBlock(op.block); err != nil {
			return nil, err
		}
		valid, err := side.valid("MoveBlock")
		if err != nil {
			return nil, err
		}
		return valid.move(op.block, target, op.after)
	case "retype":
		if err := side.needBlock(op.block); err != nil {
			return nil, err
		}
		valid, err := side.valid("RetypeBlock")
		if err != nil {
			return nil, err
		}
		return valid.RetypeBlock(op.block, op.retype, maps.Clone(op.attrs))
	case "delete_row", "delete_column":
		if err := side.needBlock(op.block); err != nil {
			return nil, err
		}
		valid, err := side.valid("DeleteTable")
		if err != nil {
			return nil, err
		}
		if op.kind == "delete_row" {
			return valid.DeleteTableRow(op.block, op.index)
		}
		return valid.DeleteTableColumn(op.block, op.index)
	}
	return nil, fmt.Errorf("no operation %q", op.kind)
}

type wholeParitySide struct {
	ydoc   *crdt.Doc
	frag   *crdt.YXmlFragment
	txn    *crdt.Transaction
	schema SchemaContext
	before *Node
}

func (w *wholeParitySide) operate(schema SchemaContext, op parityOp, mid func()) (answer parityAnswer) {
	_ = w.ydoc.TransactE(func(txn *crdt.Transaction) error {
		w.txn = txn
		answer = parityOperate(w, schema, op, mid)
		return nil
	})
	return answer
}

func (w *wholeParitySide) begin(schema SchemaContext) error {
	w.schema = schema
	tree, err := schema.ReadInTransaction(w.txn, w.frag)
	w.before = tree
	return err
}

func (w *wholeParitySide) locate(quote string, heading bool) (Range, error) {
	valid, err := w.schema.ValidateDocument(w.before, "FindQuote")
	if err != nil {
		return Range{}, err
	}
	if heading {
		return valid.FindHeading(quote, nil)
	}
	r, _, err := valid.EditQuoteFinder().FindSpelling(quote, nil, nil)
	return r, err
}

func (w *wholeParitySide) need(Range) error { return nil }

func (w *wholeParitySide) needBlock(string) error { return nil }

func (w *wholeParitySide) valid(operation string) (parityValid, error) {
	valid, err := w.schema.ValidateDocument(w.before, operation)
	return wholeParityValid{valid: valid}, err
}

func (w *wholeParitySide) parse(markdown string, opens bool, parent string) (*Node, error) {
	if parent != "" {
		return w.schema.ParseFragmentInto(markdown, parent, NewWriteBudget(), w.before)
	}
	return w.schema.ParseFragmentHolding(markdown, opens, NewWriteBudget(), w.before)
}

func (w *wholeParitySide) finish(out *SparseDocument, answer *parityAnswer) {
	after, err := out.Whole()
	if err != nil {
		answer.refusal = parityError("whole tree: ", err)
		return
	}
	verdict := w.schema.RefuseMisreadWrite(w.before, after)
	if answer.verdict = parityError("", verdict); verdict != nil {
		return
	}
	valid, err := w.schema.ValidateDocument(after, "UpdateDocument")
	if err == nil {
		err = UpdateDocument(w.txn, w.frag, valid, w.before)
	}
	if err != nil {
		answer.refusal = parityError("write: ", err)
		return
	}
	markdown, offsets, layout, err := w.schema.RenderWithLayout(after)
	if err == nil {
		err = layout.MeasureBlocks(markdown, blocksOf(after))
	}
	if err != nil {
		answer.refusal = parityError("render: ", err)
		return
	}
	stored, err := w.schema.ReadInTransaction(w.txn, w.frag)
	var token string
	if err == nil {
		token, err = parityToken(w.schema, stored)
	}
	if err != nil {
		answer.refusal = parityError("token: ", err)
		return
	}
	answer.markdown, answer.token, answer.layout = markdown, token, parityLayoutOf(w.schema, offsets, layout)
}

type wholeParityValid struct {
	valid ValidDocument
}

func (v wholeParityValid) Splice(r Range, with *Node) (*SparseDocument, error) {
	out, err := v.valid.Splice(r, with)
	return WholeDocument(out), err
}

func (v wholeParityValid) InsertAt(boundary Boundary, with *Node) (*SparseDocument, error) {
	out, err := v.valid.InsertAt(boundary, with)
	return WholeDocument(out), err
}

func (v wholeParityValid) BlockBoundary(target Range, after bool) (Boundary, error) {
	return v.valid.BlockBoundary(target, after)
}

func (v wholeParityValid) ListBoundary(target Range, after bool) (Boundary, error) {
	return v.valid.ListBoundary(target, after)
}

func (v wholeParityValid) DeleteTextblock(r Range) (*SparseDocument, bool, error) {
	out, removed, err := v.valid.DeleteTextblock(r)
	return WholeDocument(out), removed, err
}

func (v wholeParityValid) BlockDescendantIDs(blockID string) ([]string, error) {
	return v.valid.BlockDescendantIDs(blockID)
}

func (v wholeParityValid) DeleteBlockKeeping(blockID string, held map[string]struct{}) (*SparseDocument, error) {
	out, err := v.valid.DeleteBlockKeeping(blockID, held)
	return WholeDocument(out), err
}

func (v wholeParityValid) InsertInto(blockID string, parse func(parent string) (*Node, error)) (*SparseDocument, *Node, error) {
	out, fragment, err := v.valid.InsertInto(blockID, parse)
	return WholeDocument(out), fragment, err
}

func (v wholeParityValid) RetypeBlock(blockID, typeName string, attributes map[string]any) (*SparseDocument, error) {
	out, err := v.valid.RetypeBlock(blockID, typeName, attributes)
	return WholeDocument(out), err
}

func (v wholeParityValid) DeleteTableRow(blockID string, index int) (*SparseDocument, error) {
	out, err := v.valid.DeleteTableRow(blockID, index)
	return WholeDocument(out), err
}

func (v wholeParityValid) DeleteTableColumn(blockID string, index int) (*SparseDocument, error) {
	out, err := v.valid.DeleteTableColumn(blockID, index)
	return WholeDocument(out), err
}

func (v wholeParityValid) move(blockID string, target Range, after bool) (*SparseDocument, error) {
	out, err := v.valid.MoveBlock(blockID, target, after)
	return WholeDocument(out), err
}

type incrementalParitySide struct {
	ydoc     *crdt.Doc
	frag     *crdt.YXmlFragment
	totals   bool
	markdown string
	offsets  []BlockOffset
	layout   *Layout

	txn       *crdt.Transaction
	schema    SchemaContext
	elements  []*crdt.YXmlElement
	stand     []*Node
	doc       *SparseDocument
	edit      *Layout
	wholeFill bool
}

func (s *incrementalParitySide) operate(schema SchemaContext, op parityOp, mid func()) (answer parityAnswer) {
	_ = s.ydoc.TransactE(func(txn *crdt.Transaction) error {
		s.txn = txn
		answer = parityOperate(s, schema, op, mid)
		return nil
	})
	return answer
}

func (s *incrementalParitySide) begin(schema SchemaContext) error {
	s.schema = schema
	if s.layout == nil || s.layout.schemaContext().manifest != schema.manifest {
		tree, err := schema.ReadInTransaction(s.txn, s.frag)
		if err != nil {
			return err
		}
		if err := s.render(tree); err != nil {
			return err
		}
	}
	s.stand, s.elements, s.wholeFill = nil, nil, false
	var standErr error
	err := schema.NewSubstitutedFinder(s.txn, s.frag, nil, nil).EachBlockBound(func(index int, bound Range) bool {
		stand := StandIn(index, bound.To-bound.From)
		if stand == nil {
			standErr = fmt.Errorf("%w: block %d stands for %d positions", ErrStandIn, index, bound.To-bound.From)
			return false
		}
		s.stand = append(s.stand, stand)
		return true
	})
	if err != nil {
		return err
	}
	if standErr != nil {
		return standErr
	}
	s.frag.EachChild(func(_ int, child crdt.XMLNode) bool {
		element, _ := child.(*crdt.YXmlElement)
		s.elements = append(s.elements, element)
		return true
	})
	if len(s.elements) != len(s.stand) {
		return fmt.Errorf("%w: the document holds %d top-level children and %d block bounds", ErrStandIn, len(s.elements), len(s.stand))
	}
	s.doc = NewSparseDocument(s.stand)
	s.edit = s.layout.ForEdit()
	return nil
}

func (s *incrementalParitySide) render(tree *Node) error {
	markdown, offsets, layout, err := s.schema.RenderWithLayout(tree)
	if err != nil {
		return err
	}
	if s.totals {
		layout, err = layout.WithMeasuredTotals(markdown, blocksOf(tree))
	} else {
		err = layout.MeasureBlocks(markdown, blocksOf(tree))
	}
	if err != nil {
		return err
	}
	s.markdown, s.offsets, s.layout = markdown, offsets, layout
	return nil
}

func (s *incrementalParitySide) fill(index int) error {
	if index < 0 || index >= len(s.stand) {
		return fmt.Errorf("%w: block %d of %d", ErrStandIn, index, len(s.stand))
	}
	stand := s.stand[index]
	if !stand.Unfilled() {
		return nil
	}
	if s.elements[index] == nil {
		return fmt.Errorf("%w: top-level child %d is no element", ErrStandIn, index)
	}
	block, _, err := s.schema.ReadBlockInTransaction(s.txn, s.elements[index])
	if err != nil {
		return err
	}
	if err := stand.Fill(block); err != nil {
		return err
	}
	if s.edit.HoldsDocumentTotals() && !s.wholeFill {
		_ = s.edit.MeasureBlock(s.markdown, index, stand)
	}
	return nil
}

func (s *incrementalParitySide) fillAll() error {
	s.wholeFill = true
	for index := range s.stand {
		if err := s.fill(index); err != nil {
			return err
		}
	}
	return nil
}

func (s *incrementalParitySide) finder(doc *SparseDocument) *LiveFinder {
	runs, blocks := doc.Runs(len(s.stand))
	return s.schema.NewSubstitutedFinder(s.txn, s.frag, runs, blocks)
}

func (s *incrementalParitySide) locate(quote string, heading bool) (Range, error) {
	finder := s.finder(s.doc)
	if heading {
		return finder.Heading(quote, nil)
	}
	r, needle, err := finder.FindSpelling(quote, nil, nil)
	if err != nil || needle == "" {
		return r, err
	}
	if err := s.need(r); err != nil {
		return Range{}, err
	}
	at, ok := s.doc.ContainingTextblock(r.From)
	if !ok {
		return Range{}, fmt.Errorf("%w: streamed markdown match has no textblock", ErrSchema)
	}
	if _, ok := at.SpellingOf(r, needle); !ok {
		return Range{}, fmt.Errorf("%w: streamed markdown match has no spelling", ErrSchema)
	}
	return r, nil
}

func (s *incrementalParitySide) need(r Range) error {
	first, last, err := s.finder(s.doc).BlockIndexes(r)
	if err != nil {
		return err
	}
	for index := first; index <= last && index < s.doc.Blocks(); index++ {
		if _, read := s.doc.Block(index); read {
			continue
		}
		if live, stands := s.doc.LiveIndex(index); stands {
			if err := s.fill(live); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *incrementalParitySide) needBlock(id string) error {
	if id == "" {
		return nil
	}
	held := false
	s.doc.WalkRead(func(node *Node) bool {
		held = node.ID() == id
		return !held
	})
	if held {
		return nil
	}
	index, held, err := s.finder(s.doc).BlockIndex(id, false)
	if err != nil {
		return err
	}
	if !held {
		return ErrTargetNotFound
	}
	if index < 0 || index >= s.doc.Blocks() {
		return fmt.Errorf("%w: block %q stands at %d of %d", ErrStandIn, id, index, s.doc.Blocks())
	}
	if live, stands := s.doc.LiveIndex(index); stands {
		return s.fill(live)
	}
	return nil
}

func (s *incrementalParitySide) valid(operation string) (parityValid, error) {
	valid, err := s.edit.ValidateSparseDocument(s.doc, operation)
	return sparseParityValid{ValidSparseDocument: valid, side: s}, err
}

func (s *incrementalParitySide) parse(markdown string, opens bool, parent string) (*Node, error) {
	return s.edit.ParseSparseFragment(markdown, opens, parent, NewWriteBudget(), s.doc)
}

func (s *incrementalParitySide) fillWritten(doc *SparseDocument) error {
	runs, _ := doc.Runs(len(s.stand))
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockDeleted:
		case BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				if _, read := doc.Block(index); !read && index < doc.Blocks() {
					live, stands := doc.LiveIndex(index)
					if !stands {
						return fmt.Errorf("%w: block %d of the change stands for none", ErrStandIn, index)
					}
					if err := s.fill(live); err != nil {
						return err
					}
				}
				index++
			}
		}
	}
	return nil
}

func (s *incrementalParitySide) spliceRead(after *SparseDocument) func(index int) (*Node, error) {
	return func(index int) (*Node, error) {
		if index < 0 || index >= after.Blocks() {
			return nil, ErrSchema
		}
		if block, read := after.Block(index); read {
			return block, nil
		}
		live, stands := after.LiveIndex(index)
		if !stands {
			return nil, ErrStandIn
		}
		if err := s.fill(live); err != nil {
			return nil, err
		}
		block, _ := after.Block(index)
		return block, nil
	}
}

func (s *incrementalParitySide) finish(out *SparseDocument, answer *parityAnswer) {
	if err := s.fillWritten(out); err != nil {
		answer.refusal = parityError("read written: ", err)
		return
	}
	runs, _ := out.Runs(len(s.stand))
	if !s.edit.WriteReadsBackFromBlocks(s.doc, out, runs) {
		if err := s.fillAll(); err != nil {
			answer.refusal = parityError("read: ", err)
			return
		}
	}
	verdict := s.edit.RefuseMisreadWrite(s.doc, out, runs)
	if answer.verdict = parityError("", verdict); verdict != nil {
		return
	}
	valid, err := s.edit.ValidateSparseDocument(out, "UpdateDocumentBlocks")
	if err == nil {
		err = UpdateDocumentBlocks(s.txn, s.frag, valid, runs)
	}
	if err != nil {
		answer.refusal = parityError("write: ", err)
		return
	}
	token, err := s.schema.StreamDocumentToken(s.txn, s.frag, nil, nil)
	if err != nil {
		answer.refusal = parityError("token: ", err)
		return
	}
	markdown, offsets, layout, ok, _, _ := s.edit.AgentSplice(s.markdown, s.offsets, runs, s.spliceRead(out))
	if ok {
		if _, cause := layout.StoredVerdictFromBlocks(s.edit, s.doc, out); cause == "" {
			layout = layout.WithAdmittedStoredTaskIDs()
		} else {
			layout = layout.WithWholeStoredTaskIDs(markdown)
		}
		s.markdown, s.offsets, s.layout = markdown, offsets, layout
	} else {
		if err := s.fillAll(); err != nil {
			answer.refusal = parityError("read: ", err)
			return
		}
		whole, err := out.Whole()
		if err == nil {
			err = s.render(whole)
		}
		if err != nil {
			answer.refusal = parityError("render: ", err)
			return
		}
	}
	answer.markdown, answer.token, answer.layout = s.markdown, token, parityLayoutOf(s.schema, s.offsets, s.layout)
}

type sparseParityValid struct {
	ValidSparseDocument
	side *incrementalParitySide
}

func (v sparseParityValid) move(blockID string, target Range, after bool) (*SparseDocument, error) {
	out, err := v.MoveBlock(blockID, target, after, nil)
	if !errors.Is(err, ErrStandIn) {
		return out, err
	}
	if err := v.side.fillAll(); err != nil {
		return nil, err
	}
	valid, err := v.side.edit.ValidateSparseDocument(v.side.doc, "MoveBlock")
	if err != nil {
		return nil, err
	}
	return valid.MoveBlock(blockID, target, after, nil)
}

func shrinkParityCase(c parityCase, contexts parityContexts) parityCase {
	budget := 200
	fails := func(candidate parityCase) bool {
		budget--
		return candidate.run(contexts) != ""
	}
	for progress := true; progress && budget > 0; {
		progress = false
		for index := 0; index < len(c.ops) && budget > 0; index++ {
			candidate := c
			candidate.ops = slices.Delete(slices.Clone(c.ops), index, index+1)
			if fails(candidate) {
				c, progress = candidate, true
				index--
			}
		}
		for index := 0; index < len(c.blocks) && len(c.blocks) > 1 && budget > 0; index++ {
			candidate := c
			candidate.blocks = slices.Delete(slices.Clone(c.blocks), index, index+1)
			if fails(candidate) {
				c, progress = candidate, true
				index--
			}
		}
	}
	return c
}

func generateParityCase(contexts parityContexts, seed uint64, index int) (parityCase, error) {
	rng := rand.New(rand.NewPCG(seed, uint64(index)))
	SetBlockIDGenerator(countingMint("g"))
	c := parityCase{name: fmt.Sprintf("generated case %d of seed %d", index, seed), creatable: rng.IntN(2) == 0}
	tree, err := parityDocument(rng, contexts.of(c.creatable))
	if err != nil {
		return c, err
	}
	c.attrs, c.blocks = tree.Attrs, tree.Children
	facts, err := parityFactsOf(tree, contexts.of(c.creatable))
	if err != nil {
		return c, err
	}
	for count := 1 + rng.IntN(6); len(c.ops) < count; {
		if op, ok := facts.operation(rng); ok {
			c.ops = append(c.ops, op)
		}
	}
	return c, nil
}

func parityDocument(rng *rand.Rand, schema SchemaContext) (*Node, error) {
	var pieces []string
	placed := map[string]*Node{}
	place := func(node *Node) {
		key := fmt.Sprintf("Placeholder %d.", len(placed))
		placed[key] = node
		pieces = append(pieces, key)
	}
	if rng.IntN(5) == 0 {
		pieces = append(pieces, "---\ntitle: Generated\n---")
	}
	blocks := 3 + rng.IntN(9)
	task := rng.IntN(blocks)
	verbatim := -1
	if rng.IntN(3) == 0 {
		verbatim = rng.IntN(blocks)
	}
	tasked := false
	for k := 0; len(pieces) < blocks || !tasked; k++ {
		switch {
		case !tasked && (k == task || len(pieces) >= blocks-1):
			tasked = true
			pieces = append(pieces, fmt.Sprintf(":::plan_task{#task}\nWork %d.\n:::", k))
			continue
		case k == verbatim:
			place(readingRefusalFixture("~~~"))
			continue
		}
		switch rng.IntN(18) {
		case 0:
			pieces = append(pieces, fmt.Sprintf("Ship it %d.&#32;", k))
		case 1:
			pieces = append(pieces, fmt.Sprintf("Plain %d with **strong %d** and _emphasis %d_ and [a link %d](https://example.com/%d) and `code %d`.", k, k, k, k, k, k))
		case 2:
			pieces = append(pieces, fmt.Sprintf("Fence `~~~` in code %d.", k))
		case 3:
			pieces = append(pieces, fmt.Sprintf("## Heading %d", k))
		case 4:
			pieces = append(pieces, fmt.Sprintf(":::ask{#ask%d urgency=\"low\" multiple=\"false\" state=\"open\"}\nWhich day %d?\n\n- Friday %d\n- Monday %d\n:::", k, k, k, k))
		case 5:
			pieces = append(pieces, fmt.Sprintf(":::callout{#callout%d kind=\"note\" title=\"Note %d\"}\nCallout body %d.\n:::", k, k, k))
		case 6:
			pieces = append(pieces, fmt.Sprintf("- one %d\n- two %d\n- three %d", k, k, k))
		case 7:
			pieces = append(pieces, fmt.Sprintf("* loose %d\n\n* spread %d\n\n* apart %d", k, k, k))
		case 8:
			pieces = append(pieces, fmt.Sprintf("1. first %d\n2. second %d", k, k))
		case 9:
			pieces = append(pieces, fmt.Sprintf("- [ ] open %d\n- [x] done %d", k, k))
		case 10:
			pieces = append(pieces, fmt.Sprintf("+ item %d\n\n  more %d\n\n+ other %d", k, k, k))
		case 11:
			pieces = append(pieces, fmt.Sprintf("| head %d | col |\n| --- | --- |\n| x%d | y%d |\n| z%d | w%d |", k, k, k, k, k))
		case 12:
			place(spannedTable(2, 1, 2, fmt.Sprintf("spans %d", k)))
		case 13:
			pieces = append(pieces, fmt.Sprintf("Text[^a] here %d.", k), fmt.Sprintf("[^a]: Note %d.", k))
		case 14:
			pieces = append(pieces, fmt.Sprintf("[^a]: Repeated %d.", k))
		case 15:
			place(paragraph(fmt.Sprintf("\ufeffMarked %d.", k)))
		case 16:
			pieces = append(pieces, fmt.Sprintf("- lone %d\n\n  second paragraph %d", k, k))
		default:
			end := ""
			if rng.IntN(2) == 0 {
				end = "&#32;"
			}
			pieces = append(pieces, fmt.Sprintf("Words %d as they stand.%s", k, end))
		}
	}
	tree, err := schema.ParseRendering(strings.Join(pieces, "\n\n") + "\n")
	if err != nil {
		return nil, err
	}
	for index, block := range tree.Children {
		if block.Type == "paragraph" && len(block.Children) == 1 {
			if node, ok := placed[block.Children[0].Text]; ok {
				tree.Children[index] = node
			}
		}
		if block.Type == "plan_task" {
			if block.Attrs.Block == nil {
				block.Attrs.Block = BlockValues{}
			}
			block.Attrs.Block["size"] = float64(30)
		}
	}
	ensureBlockIDs(tree, countingMint("b"))
	return tree, nil
}

type parityFacts struct {
	texts, lines, headings          []string
	tops, items, typed, tables, all []string
	lists                           [][]parityListItem
}

type parityListItem struct {
	id, text string
}

func parityFactsOf(tree *Node, schema SchemaContext) (parityFacts, error) {
	var facts parityFacts
	for _, block := range tree.Children {
		if id := block.ID(); id != "" {
			facts.tops = append(facts.tops, id)
			if block.Type == "table" {
				facts.tables = append(facts.tables, id)
			}
			if IsTypedBlock(block.Type) {
				facts.typed = append(facts.typed, id)
			}
		}
		if block.Type != "bullet_list" && block.Type != "ordered_list" {
			continue
		}
		var items []parityListItem
		for _, item := range block.Children {
			if item.ID() == "" || len(item.Children) == 0 {
				continue
			}
			var text strings.Builder
			for _, child := range item.Children[0].Children {
				text.WriteString(child.Text)
			}
			if text.Len() > 0 {
				items = append(items, parityListItem{id: item.ID(), text: text.String()})
			}
		}
		if len(items) > 0 {
			facts.lists = append(facts.lists, items)
		}
	}
	Walk(tree, func(node *Node) bool {
		if node.Type == "list_item" && node.ID() != "" {
			facts.items = append(facts.items, node.ID())
		}
		if !isTextblock(node.Type) {
			return true
		}
		var text strings.Builder
		for _, child := range node.Children {
			text.WriteString(child.Text)
		}
		if text.Len() > 0 {
			facts.texts = append(facts.texts, text.String())
			if node.Type == "heading" {
				facts.headings = append(facts.headings, text.String())
			}
		}
		return true
	})
	markdown, err := schema.Render(tree)
	if err != nil {
		return facts, err
	}
	for line := range strings.SplitSeq(markdown, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, ":::") && !strings.HasPrefix(line, "| -") {
			facts.lines = append(facts.lines, line)
		}
	}
	if len(facts.texts) == 0 || len(facts.tops) == 0 {
		return facts, fmt.Errorf("the document holds no text or no block id:\n%s", markdown)
	}
	facts.all = slices.Concat(facts.tops, facts.items)
	return facts, nil
}

func parityPick(rng *rand.Rand, values []string) string {
	return values[rng.IntN(len(values))]
}

func parityWords(rng *rand.Rand, text string) string {
	words := strings.Fields(text)
	if len(words) < 2 {
		return text
	}
	from := rng.IntN(len(words))
	return strings.Join(words[from:from+1+rng.IntN(len(words)-from)], " ")
}

func (f parityFacts) quote(rng *rand.Rand) string {
	text := parityPick(rng, f.texts)
	switch rng.IntN(4) {
	case 0:
		return text
	case 1:
		return parityWords(rng, text)
	case 2:
		return strings.TrimRight(text, " ") + "\n"
	default:
		return parityWords(rng, parityPick(rng, f.lines))
	}
}

func (f parityFacts) anchor(rng *rand.Rand) (string, bool) {
	if len(f.headings) > 0 && rng.IntN(4) == 0 {
		return parityPick(rng, f.headings), true
	}
	return f.quote(rng), false
}

func (f parityFacts) listItemMove(rng *rand.Rand) (block, quote string, ok bool) {
	if len(f.lists) < 2 || rng.IntN(2) == 0 {
		return "", "", false
	}
	from := rng.IntN(len(f.lists))
	to := (from + 1 + rng.IntN(len(f.lists)-1)) % len(f.lists)
	moved := f.lists[from][rng.IntN(len(f.lists[from]))]
	quote = f.lists[to][rng.IntN(len(f.lists[to]))].text
	if rng.IntN(2) == 0 {
		quote = strings.TrimRight(quote, " ") + "\n"
	}
	return moved.id, quote, true
}

func (f parityFacts) operation(rng *rand.Rand) (parityOp, bool) {
	kinds := []string{"replace", "replace", "insert", "insert", "insert_into", "delete_block", "delete_text", "move", "move", "retype", "delete_row", "delete_column", "install"}
	op := parityOp{kind: kinds[rng.IntN(len(kinds))], after: rng.IntN(2) == 0}
	switch op.kind {
	case "replace":
		op.quote = f.quote(rng)
		op.with = parityPick(rng, []string{"Shipped", "**bold** words", "`code`", "[a link](https://example.com/x)", "_emphasis_", "two words"})
	case "insert":
		op.quote, op.heading = f.anchor(rng)
		op.with = parityPick(rng, []string{"## New heading", "New paragraph.", "- new item", "| a | b |\n| --- | --- |\n| 1 | 2 |", "[^a]: Added.", "> Quoted.", ":::callout{kind=\"note\" title=\"T\"}\nInserted callout.\n:::", "Ship it.&#32;"})
	case "insert_into":
		if len(f.typed) == 0 {
			return op, false
		}
		op.block = parityPick(rng, f.typed)
		op.with = parityPick(rng, []string{"Inserted into.", "- Option"})
	case "delete_block":
		op.block = parityPick(rng, f.all)
	case "delete_text":
		op.quote = f.quote(rng)
	case "move":
		if block, quote, ok := f.listItemMove(rng); ok {
			op.block, op.quote = block, quote
			break
		}
		op.block = parityPick(rng, f.all)
		op.quote, op.heading = f.anchor(rng)
	case "retype":
		op.block = parityPick(rng, f.tops)
		op.retype, op.attrs = "callout", map[string]any{"kind": "warning", "title": "Retyped"}
	case "delete_row", "delete_column":
		if len(f.tables) == 0 {
			return op, false
		}
		op.block, op.index = parityPick(rng, f.tables), rng.IntN(3)
	case "install":
		op.creatable, op.mid = rng.IntN(2) == 0, rng.IntN(2) == 0
	}
	return op, true
}

func parityRow(name string, tree *Node, ops ...func(tree *Node) parityOp) parityCase {
	ensureBlockIDs(tree, countingMint("row"))
	c := parityCase{name: name, attrs: tree.Attrs, blocks: tree.Children}
	for _, op := range ops {
		c.ops = append(c.ops, op(tree))
	}
	return c
}

func parityItemID(tree *Node, text string) string {
	id := ""
	Walk(tree, func(node *Node) bool {
		if id == "" && node.Type == "list_item" && len(node.Children) > 0 && len(node.Children[0].Children) > 0 && node.Children[0].Children[0].Text == text {
			id = node.ID()
		}
		return id == ""
	})
	return id
}

func parityRegressionRows(t *testing.T) []parityCase {
	t.Helper()
	SetBlockIDGenerator(countingMint("r"))
	replace := func(quote, with string) func(*Node) parityOp {
		return func(*Node) parityOp { return parityOp{kind: "replace", quote: quote, with: with} }
	}
	insert := func(quote string, after bool, with string) func(*Node) parityOp {
		return func(*Node) parityOp { return parityOp{kind: "insert", quote: quote, after: after, with: with} }
	}
	moveItem := func(item, quote string, after bool) func(*Node) parityOp {
		return func(tree *Node) parityOp {
			return parityOp{kind: "move", block: parityItemID(tree, item), quote: quote, after: after}
		}
	}
	moveTop := func(index int, quote string, after bool) func(*Node) parityOp {
		return func(tree *Node) parityOp {
			return parityOp{kind: "move", block: tree.Children[index].ID(), quote: quote, after: after}
		}
	}
	deleteTop := func(index int) func(*Node) parityOp {
		return func(tree *Node) parityOp { return parityOp{kind: "delete_block", block: tree.Children[index].ID()} }
	}
	return []parityCase{
		parityRow("a quote that ends at a paragraph's trailing white space", parsedTree(t, "Ship it.&#32;\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		parityRow("a quote that ends at a list item's trailing white space", parsedTree(t, "- Ship it.&#32;\n- Other.\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		parityRow("a quote that ends at a heading's trailing white space", parsedTree(t, "## Ship it.&#32;\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		parityRow("a heading inserted after a code span holding a ~~~ fence", parsedTree(t, "Fence `~~~` here.\n\nAfter.\n"), insert("Fence", true, "## New heading")),
		parityRow("a two-paragraph list item moved into a loose list", parsedTree(t, "* x\n\n* y\n\nBetween.\n\n- p one\n\n  p two\n"), moveItem("p one", "x", true)),
		parityRow("a two-paragraph list item moved out of a loose list into a tight list", parsedTree(t, "* p one\n\n  p two\n\n* r\n\nBetween.\n\n- s\n- t\n"), moveItem("p one", "s", true)),
		parityRow("a block whose text starts with U+FEFF moved to the first place", document(paragraph("First."), paragraph("\ufeffSecond."), paragraph("Third.")), moveTop(1, "First.", false)),
		parityRow("a block whose text starts with U+FEFF moved from the first place", document(paragraph("\ufeffFirst."), paragraph("Second."), paragraph("Third.")), moveTop(0, "Second.", true)),
		parityRow("a move of a block the document does not hold", document(paragraph("Plain.")), func(*Node) parityOp {
			return parityOp{kind: "move", block: "gone", quote: "Plain.", after: true}
		}),
		parityRow("a footnote definition inserted before a paragraph", parsedTree(t, "Plain 2 with **strong 2** and *emphasis 2* and [a link 2](https://example.com/2) and `code 2`.\n"), insert("and `code 2`.", false, "[^a]: Added.")),
		parityRow("a deleted table whose spans charged cells", document(paragraph("First paragraph."), spannedTable(2, 1, 1, "spans"), paragraph("Last paragraph.")), deleteTop(1)),
		parityRow("a definition repeating an existing footnote label in the same spelling added", parsedTree(t, "Text[^a] here.\n\n[^a]: One.\n\nLast.\n"), insert("One.", true, "[^a]: Two.")),
		parityRow("a definition repeating an existing footnote label in the same spelling deleted", parsedTree(t, "Text[^a] here.\n\n[^a]: One.\n\n[^a]: Two.\n\nLast.\n"), deleteTop(2)),
	}
}
