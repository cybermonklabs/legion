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
	parityCases = flag.Int("parity.cases", 1000, "how many cases TestTheIncrementalPathAnswersWhatTheWholePathAnswers generates")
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
// agent edit operations, with schema installs that respell a task's minutes attribute among them,
// through the whole path and the incremental path, each carrying its own document and layout from
// one operation to the next, once on a whole render's layout with measured records and once on that
// layout holding the totals a version stores of it (WithDocumentTotals), as production carries
// them. Quotes are looked up as the edit API looks them up, list-marker quotes and occurrences
// among them. After each operation the two give the same found range, refusal, read-back verdict,
// rendered markdown, token, layout block ends, block ids, flags, each block's measured record,
// measured sizes and task totals. Each install installs the schema the case does not hold, over a
// document holding a task with minutes. The generated cases post, beside their seed and S, how many
// operations of each arm took their markdown and layout from the splice and their verdict from the
// blocks, and how many installs respelled the document, and fail where any of those is 0. The
// regression rows run beside them, each holding the incremental path to the work it names.
// -parity.seed and -parity.cases set the seed and the number of generated cases.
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
		var tally parityTally
		failed := 0
		for index := range cases {
			c, err := generateParityCase(contexts, seed, index)
			if err != nil {
				t.Fatalf("generate case %d of seed %d: %v", index, seed, err)
			}
			failure, ran := c.run(contexts)
			tally.add(ran)
			if failure == "" {
				continue
			}
			if failed++; failed > 1 {
				t.Errorf("%s: %.400s", c.name, failure)
				continue
			}
			shrunk := shrinkParityCase(c, contexts)
			again, _ := shrunk.run(contexts)
			t.Errorf("%s: %s\n%s\nshrunk to:\n%s%s", c.name, failure, c.describe(contexts), shrunk.describe(contexts), again)
		}
		t.Logf("seed %d, S %d: %s", seed, cases, tally)
		t.Logf("%d generated cases, %d of them failing", cases, failed)
		for _, lack := range tally.lacking() {
			t.Errorf("seed %d, S %d: %s", seed, cases, lack)
		}
	})

	for _, row := range parityRegressionRows(t) {
		t.Run("regression/"+row.name, func(t *testing.T) {
			failure, ran := row.run(contexts)
			if failure != "" {
				t.Errorf("%s\n%s", failure, row.describe(contexts))
				return
			}
			if row.work == nil {
				return
			}
			for arm, work := range ran.work {
				if work != *row.work {
					t.Errorf("%s arm: the incremental path did %+v; the row holds it to %+v\n%s", parityArms[arm], work, *row.work, row.describe(contexts))
				}
			}
		})
	}
}

var parityArms = [2]string{"measured records", "carried totals"}

// parityWork is what one arm's incremental path did over the operations it wrote: how many it
// wrote, how many of those took their markdown and layout from the splice (Layout.AgentSplice) and
// their read-back verdict from the blocks (Layout.WriteReadsBackFromBlocks), and how many started
// from a layout whose blocks do not each read as their own bytes alone (measuredBlocks).
type parityWork struct {
	written, spliced, fromBlocks, unmeasured int
}

// parityTally is what the cases of one run did: each arm's work, and how many installs the cases
// made, how many of those found the document holding no task with minutes, and how many respelled
// it.
type parityTally struct {
	work                         [2]parityWork
	installs, unsized, respelled int
}

func (t *parityTally) add(other parityTally) {
	for arm, work := range other.work {
		t.work[arm].written += work.written
		t.work[arm].spliced += work.spliced
		t.work[arm].fromBlocks += work.fromBlocks
		t.work[arm].unmeasured += work.unmeasured
	}
	t.installs += other.installs
	t.unsized += other.unsized
	t.respelled += other.respelled
}

func (t parityTally) String() string {
	var b strings.Builder
	for arm, work := range t.work {
		fmt.Fprintf(&b, "%s arm: %d operations written, %d of them spliced, %d of them with the verdict from the blocks; ", parityArms[arm], work.written, work.spliced, work.fromBlocks)
	}
	fmt.Fprintf(&b, "%d installs, %d of them over a document holding no task with minutes, %d of them respelling the document", t.installs, t.unsized, t.respelled)
	return b.String()
}

// lacking names each count of t a run must reach and does not: an arm none of whose operations
// took its markdown and layout from the splice or its verdict from the blocks, an install over a
// document holding no task with minutes, and no install that respelled the document.
func (t parityTally) lacking() []string {
	var lacks []string
	for arm, work := range t.work {
		if work.spliced == 0 {
			lacks = append(lacks, fmt.Sprintf("no operation of the %s arm took its markdown and layout from the splice", parityArms[arm]))
		}
		if work.fromBlocks == 0 {
			lacks = append(lacks, fmt.Sprintf("no operation of the %s arm took its read-back verdict from the blocks", parityArms[arm]))
		}
	}
	if t.unsized > 0 {
		lacks = append(lacks, fmt.Sprintf("%d installs found the document holding no task with minutes", t.unsized))
	}
	if t.respelled == 0 {
		lacks = append(lacks, "no install respelled the document")
	}
	return lacks
}

type parityContexts [2]SchemaContext

func (p parityContexts) of(creatable bool) SchemaContext {
	if creatable {
		return p[1]
	}
	return p[0]
}

type parityOp struct {
	kind       string
	quote      string
	occurrence *int
	heading    bool
	with       string
	block      string
	after      bool
	index      int
	retype     string
	attrs      map[string]any
	creatable  bool
	mid        bool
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
	if op.occurrence != nil {
		parts = append(parts, fmt.Sprintf("occurrence=%d", *op.occurrence))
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
	// work is the work a regression row holds each arm's incremental path to, nil where it names
	// none.
	work *parityWork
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

func (c parityCase) run(contexts parityContexts) (string, parityTally) {
	var tally parityTally
	for _, totals := range []bool{false, true} {
		if failure := c.runArm(contexts, totals, &tally); failure != "" {
			return failure, tally
		}
	}
	return "", tally
}

func (c parityCase) runArm(contexts parityContexts, totals bool, tally *parityTally) string {
	arm := 0
	if totals {
		arm = 1
	}
	contexts.of(true).publish()
	wholeDoc, wholeFragment, err := parityYjs(c.tree())
	if err != nil {
		return fmt.Sprintf("%s: write the document into Yjs: %v", parityArms[arm], err)
	}
	incrementalDoc, incrementalFragment, err := parityYjs(c.tree())
	if err != nil {
		return fmt.Sprintf("%s: write the document into Yjs: %v", parityArms[arm], err)
	}
	whole := &wholeParitySide{ydoc: wholeDoc, frag: wholeFragment}
	incremental := &incrementalParitySide{ydoc: incrementalDoc, frag: incrementalFragment, totals: totals, work: &tally.work[arm]}
	creatable := c.creatable
	var pending *bool
	wholeNames, incrementalNames := map[string]string{}, map[string]string{}
	for index, op := range c.ops {
		if op.kind == "install" {
			if !totals {
				from := creatable
				if pending != nil {
					from = *pending
				}
				tally.installs++
				sized, respelled := whole.install(contexts.of(from), contexts.of(op.creatable))
				if !sized {
					tally.unsized++
				}
				if respelled {
					tally.respelled++
				}
			}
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
		where := fmt.Sprintf("%s, operation %d (%s)", parityArms[arm], index, op)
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
	// blocks is each block's measured record (measuredBlock), "" for a block the layout holds
	// none of, and everyBlock says it holds every block's.
	blocks     []string
	everyBlock bool
	tasks      TaskProgress
	tasksHeld  bool
	taskIDs    string
}

func parityLayoutOf(schema SchemaContext, offsets []BlockOffset, layout *Layout) parityLayout {
	answer := parityLayout{ends: layout.ends, flags: layout.flags, offsets: offsets}
	answer.totals, answer.totalsHeld = layout.DocumentTotals()
	answer.blocks, answer.everyBlock = parityBlocks(layout)
	answer.tasks, answer.tasksHeld = layout.TasksRecorded()
	ids, err := layout.StoredTaskIDs().IDsForContext(schema)
	if err != nil {
		answer.taskIDs = "refused: " + err.Error()
	} else {
		answer.taskIDs = fmt.Sprint(slices.Collect(ids))
	}
	return answer
}

// parityBlocks is the measured record of each block of layout, the one its records hold where
// they are measured and the one its edit measured where it holds totals, "" for a block it holds
// no record of, and whether it holds every block's.
func parityBlocks(layout *Layout) ([]string, bool) {
	blocks := make([]string, len(layout.ends))
	if records := layout.measuredRecords(); records != nil {
		for index := range blocks {
			if index >= len(records.blocks) || index >= len(records.since) {
				return blocks, false
			}
			block := measuredBlock{record: records.blocks[index], since: records.since[index]}
			for _, stored := range records.stored {
				if int(stored.block) == index {
					block.stored = stored
				}
			}
			for _, held := range records.uncreatable {
				if int(held.block) == index {
					block.elements = held.elements
				}
			}
			blocks[index] = fmt.Sprintf("%+v", block)
		}
		return blocks, true
	}
	if layout.HoldsDocumentTotals() {
		for index, block := range layout.partial.blocks {
			if index < 0 || index >= len(blocks) {
				continue
			}
			if block.stored.nonEmpty() {
				block.stored.block = int32(index)
			}
			blocks[index] = fmt.Sprintf("%+v", block)
		}
	}
	return blocks, false
}

// parityBlocksDiff is the first block whose record the incremental path holds otherwise than the
// whole path measures it, which holds every block's: where the incremental layout holds every
// block's record, each must be the whole path's, and where it holds totals, each record its edit
// measured must be.
func parityBlocksDiff(want, got parityLayout) string {
	if len(want.blocks) != len(got.blocks) {
		return fmt.Sprintf("the whole path records %d blocks, the incremental path %d", len(want.blocks), len(got.blocks))
	}
	for index, record := range got.blocks {
		if record == "" && !got.everyBlock || record == want.blocks[index] {
			continue
		}
		return fmt.Sprintf("block %d: the whole path measures %s, the incremental path holds %q", index, want.blocks[index], record)
	}
	return ""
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
	a.layout.blocks = slices.Clone(a.layout.blocks)
	for index := range a.layout.blocks {
		a.layout.blocks[index] = replace(a.layout.blocks[index])
	}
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
		{"measured records", "", parityBlocksDiff(want.layout, got.layout)},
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
	locate(quote string, heading bool, occurrence *int) (Range, error)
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
		r, err := side.locate(op.quote, heading, op.occurrence)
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

func (w *wholeParitySide) locate(quote string, heading bool, occurrence *int) (Range, error) {
	valid, err := w.schema.ValidateDocument(w.before, "FindQuote")
	if err != nil {
		return Range{}, err
	}
	if heading {
		return valid.FindHeading(quote, occurrence)
	}
	finder := valid.EditQuoteFinder()
	return parityCascade(quote, occurrence, finder.FindWritten, func(quote string, occurrence *int) (Range, error) {
		r, _, err := finder.FindListItem(quote, occurrence)
		return r, err
	}, func(quote string, occurrence *int) (Range, error) {
		r, _, err := finder.FindSpelling(quote, occurrence, nil)
		return r, err
	})
}

// parityCascade is the edit API's lookup of a quote (resolveEditQuote): a quote that opens with a
// list marker is looked up as written text, then as a list item, and every quote as its spelling
// last; a lookup that matched something answers, refused or not.
func parityCascade(quote string, occurrence *int, written, listItem, spelling func(quote string, occurrence *int) (Range, error)) (Range, error) {
	if ParseListItemQuote(quote).Text != "" {
		for _, lookup := range []func(string, *int) (Range, error){written, listItem} {
			r, err := lookup(quote, occurrence)
			var missing *ErrQuoteNotFound
			if err == nil || !errors.As(err, &missing) || missing.Matches != 0 {
				return r, err
			}
		}
	}
	return spelling(quote, occurrence)
}

// install reports, for an install of to after from, whether the document the whole path holds has
// a task holding minutes, and whether the install respells it: its rendering under to is other
// than its rendering under from.
func (w *wholeParitySide) install(from, to SchemaContext) (sized, respelled bool) {
	_ = w.ydoc.TransactE(func(txn *crdt.Transaction) error {
		tree, err := from.ReadInTransaction(txn, w.frag)
		if err != nil {
			return err
		}
		Walk(tree, func(node *Node) bool {
			sized = sized || node.Type == "plan_task" && node.Attrs.Block["size"] != nil
			return !sized
		})
		before, _ := from.Render(tree)
		after, _ := to.Render(tree)
		respelled = before != after
		return nil
	})
	return sized, respelled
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
	work     *parityWork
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

// render is the rendering a whole render of tree leaves the incremental path: its layout with
// every block's record measured, or, in the carried-totals arm, with no block measured and the
// totals a version stores of that rendering, which is what production carries (WithDocumentTotals).
// A measure that fails there leaves the layout holding neither, as production's does.
func (s *incrementalParitySide) render(tree *Node) error {
	markdown, offsets, layout, err := s.schema.RenderWithLayout(tree)
	if err != nil {
		return err
	}
	if !s.totals {
		if err := layout.MeasureBlocks(markdown, blocksOf(tree)); err != nil {
			return err
		}
	} else if _, _, measured, err := s.schema.RenderWithLayout(tree); err == nil && measured.MeasureBlocks(markdown, blocksOf(tree)) == nil {
		totals, _ := measured.DocumentTotals()
		layout = layout.WithDocumentTotals(totals)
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

func (s *incrementalParitySide) locate(quote string, heading bool, occurrence *int) (Range, error) {
	finder := s.finder(s.doc)
	if heading {
		return finder.Heading(quote, occurrence)
	}
	return parityCascade(quote, occurrence, finder.FindWritten, func(quote string, occurrence *int) (Range, error) {
		return s.spelled(finder.FindListItem(quote, occurrence))
	}, func(quote string, occurrence *int) (Range, error) {
		return s.spelled(finder.FindSpelling(quote, occurrence, nil))
	})
}

// spelled is the range a streamed lookup found, with the block it lies in read and its markdown
// needle spelled there, as the edit API's locator reads it (sparseLocator.spelled).
func (s *incrementalParitySide) spelled(r Range, needle string, err error) (Range, error) {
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
	fromBlocks := s.edit.WriteReadsBackFromBlocks(s.doc, out, runs)
	if !fromBlocks {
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
	s.work.written++
	if ok {
		s.work.spliced++
	}
	if fromBlocks {
		s.work.fromBlocks++
	}
	if !s.edit.measuredBlocks {
		s.work.unmeasured++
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
		failure, _ := candidate.run(contexts)
		return failure != ""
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
	schema := c.creatable
	for count := 1 + rng.IntN(6); len(c.ops) < count || c.ops[len(c.ops)-1].kind == "install"; {
		op, ok := facts.operation(rng)
		if !ok {
			continue
		}
		if op.kind == "install" {
			op.creatable = !schema
			schema = op.creatable
		}
		c.ops = append(c.ops, op)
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
	// markers are the rendered lines that open with a list marker. retypable and removable are
	// tops and all without the task blocks, which every install needs to respell the document.
	markers              []string
	retypable, removable []string
}

type parityListItem struct {
	id, text string
}

func parityFactsOf(tree *Node, schema SchemaContext) (parityFacts, error) {
	var facts parityFacts
	for _, block := range tree.Children {
		if id := block.ID(); id != "" {
			facts.tops = append(facts.tops, id)
			if block.Type != "plan_task" {
				facts.retypable = append(facts.retypable, id)
			}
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
			if ParseListItemQuote(line).Text != "" {
				facts.markers = append(facts.markers, line)
			}
		}
	}
	if len(facts.texts) == 0 || len(facts.retypable) == 0 {
		return facts, fmt.Errorf("the document holds no text or no block id beside its task:\n%s", markdown)
	}
	facts.all = slices.Concat(facts.tops, facts.items)
	facts.removable = slices.Concat(facts.retypable, facts.items)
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

// quote is a quote of the document an operation locates: a textblock's text, some of its words,
// one of them, its text up to the line feed, some words of a rendered line, or a rendered line that
// opens with a list marker - as written, or with its item's text behind a marker of either kind
// and no checkbox, which the edit API looks up as a list item.
func (f parityFacts) quote(rng *rand.Rand) string {
	text := parityPick(rng, f.texts)
	switch rng.IntN(6) {
	case 0:
		return text
	case 1:
		return parityWords(rng, text)
	case 2:
		return strings.TrimRight(text, " ") + "\n"
	case 3:
		if words := strings.Fields(text); len(words) > 0 {
			return parityPick(rng, words)
		}
		return text
	case 4:
		if len(f.markers) > 0 {
			line := parityPick(rng, f.markers)
			return parityPick(rng, []string{line, "- " + ParseListItemQuote(line).Text, "1. " + ParseListItemQuote(line).Text})
		}
		fallthrough
	default:
		return parityWords(rng, parityPick(rng, f.lines))
	}
}

// parityOccurrence is the occurrence an operation's quote selects: none for half the operations,
// the first, second or third match for the others.
func parityOccurrence(rng *rand.Rand) *int {
	if rng.IntN(2) == 0 {
		return nil
	}
	occurrence := rng.IntN(3)
	return &occurrence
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
		op.block = parityPick(rng, f.removable)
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
		op.block = parityPick(rng, f.retypable)
		op.retype, op.attrs = "callout", map[string]any{"kind": "warning", "title": "Retyped"}
	case "delete_row", "delete_column":
		if len(f.tables) == 0 {
			return op, false
		}
		op.block, op.index = parityPick(rng, f.tables), rng.IntN(3)
	case "install":
		op.mid = rng.IntN(2) == 0
	}
	if op.quote != "" {
		op.occurrence = parityOccurrence(rng)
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
	doing := func(c parityCase, work parityWork) parityCase {
		c.work = &work
		return c
	}
	return []parityCase{
		parityRow("a quote that ends at a paragraph's trailing white space", parsedTree(t, "Ship it.&#32;\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		parityRow("a quote that ends at a list item's trailing white space", parsedTree(t, "- Ship it.&#32;\n- Other.\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		parityRow("a quote that ends at a heading's trailing white space", parsedTree(t, "## Ship it.&#32;\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		doing(parityRow("a heading inserted after a code span whose line break starts a heading", document(paragraphOf(textOf("a\n# b", Mark{Type: "inlineCode"})), paragraph("x")), insert("x", false, "## New heading")),
			parityWork{written: 1, unmeasured: 1}),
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
		doing(parityRow("a definition repeating an existing footnote label in the same spelling deleted", parsedTree(t, "Text[^a] here.\n\n[^a]: One.\n\n[^a]: Two.\n\nLast.\n"), deleteTop(2)),
			parityWork{written: 1, spliced: 1, fromBlocks: 1}),
		doing(parityRow("a footnote definition's text edited, its label kept, a kept paragraph calling it", parsedTree(t, "Text[^a] here.\n\n[^a]: One.\n\nLast.\n"), replace("One.", "Uno.")),
			parityWork{written: 1, spliced: 1, fromBlocks: 1}),
		doing(parityRow("the only definition of a label a kept paragraph references deleted", parsedTree(t, "Text[^a] here.\n\n[^a]: One.\n\nLast.\n"), deleteTop(1)),
			parityWork{}),
		parityRow("the document's only block deleted", parsedTree(t, "Only.\n"), deleteTop(0)),
		parityRow("the document's only block, a footnote definition, deleted", parsedTree(t, "[^a]: Note.\n"), deleteTop(0)),
		doing(parityRow("a plain paragraph inserted first", document(paragraph("First."), paragraph("Second.")), insert("First.", false, "New paragraph.")),
			parityWork{written: 1, spliced: 1, fromBlocks: 1}),
	}
}
