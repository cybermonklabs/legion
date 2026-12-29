package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

var (
	paritySeed = flag.Uint64("parity.seed", 7430, "the fixed seed for generated whole/incremental parity")
	parityCases = flag.Int("parity.cases", 1000, "the number of generated whole/incremental sequences")
)

type parityOp struct {
	kind, quote, with, block, retype string
	occurrence *int
	heading, after, creatable bool
	index int
	attrs map[string]any
}

type parityAnswer struct {
	found, refusal, verdict, stored, markdown, token string
	ends []uint32
	flags []blockFlags
	offsets []BlockOffset
	records []string
	size DocumentSize
	tasks TaskProgress
}

type parityCase struct {
	name string
	blocks []*Node
	ops []parityOp
}

type paritySide interface {
	locate(string, bool, *int) (Range, error)
	need(Range) error
	needBlock(string) error
	valid(string) (parityValid, error)
	parse(string, bool, string) (*Node, error)
}

type parityValid interface {
	Splice(Range, *Node) (*SparseDocument, error)
	InsertAt(Boundary, *Node) (*SparseDocument, error)
	BlockBoundary(Range, bool) (Boundary, error)
	ListBoundary(Range, bool) (Boundary, error)
	DeleteTextblock(Range) (*SparseDocument, bool, error)
	BlockDescendantIDs(string) ([]string, error)
	DeleteBlockKeeping(string, map[string]struct{}) (*SparseDocument, error)
	InsertInto(string, func(string) (*Node, error)) (*SparseDocument, *Node, error)
	RetypeBlock(string, string, map[string]any) (*SparseDocument, error)
	DeleteTableRow(string, int) (*SparseDocument, error)
	DeleteTableColumn(string, int) (*SparseDocument, error)
	move(string, Range, bool) (*SparseDocument, error)
}

func parityApply(side paritySide, op parityOp, answer *parityAnswer) (*SparseDocument, error) {
	locate := func() (Range, error) {
		r, err := side.locate(op.quote, op.heading, op.occurrence)
		answer.found = "none"
		if err != nil {
			return Range{}, err
		}
		answer.found = fmt.Sprintf("%d-%d", r.From, r.To)
		return r, side.need(r)
	}
	switch op.kind {
	case "replace":
		r, err := locate()
		if err != nil { return nil, err }
		inline, err := ParseInline(op.with, NewWriteBudget())
		if err != nil { return nil, err }
		valid, err := side.valid("Splice")
		if err != nil { return nil, err }
		return valid.Splice(r, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: inline}}})
	case "insert":
		target, err := locate()
		if err != nil { return nil, err }
		valid, err := side.valid("InsertAt")
		if err != nil { return nil, err }
		boundary, err := valid.BlockBoundary(target, op.after)
		if err != nil { return nil, err }
		parent := ""
		if boundary.Holder != nil && IsTypedBlock(boundary.Holder.Type) { parent = boundary.Holder.Type }
		with, err := side.parse(op.with, parent == "" && boundary.Position == 0, parent)
		if err != nil { return nil, err }
		if ListContent(with) {
			boundary, err = valid.ListBoundary(target, op.after)
			if err != nil { return nil, err }
		}
		return valid.InsertAt(boundary, with)
	case "insert_into":
		if err := side.needBlock(op.block); err != nil { return nil, err }
		valid, err := side.valid("InsertInto")
		if err != nil { return nil, err }
		out, _, err := valid.InsertInto(op.block, func(parent string) (*Node, error) { return side.parse(op.with, false, parent) })
		return out, err
	case "delete_block":
		if err := side.needBlock(op.block); err != nil { return nil, err }
		valid, err := side.valid("DeleteBlock")
		if err != nil { return nil, err }
		ids, err := valid.BlockDescendantIDs(op.block)
		if err != nil { return nil, err }
		held := make(map[string]struct{}, len(ids))
		for _, id := range ids { held[id] = struct{}{} }
		return valid.DeleteBlockKeeping(op.block, held)
	case "delete_text":
		r, err := locate()
		if err != nil { return nil, err }
		valid, err := side.valid("DeleteTextblock")
		if err != nil { return nil, err }
		if out, removed, err := valid.DeleteTextblock(r); err != nil || removed { return out, err }
		return valid.Splice(r, &Node{Type: "doc", Children: []*Node{{Type: "paragraph"}}})
	case "move":
		target, err := locate()
		if err != nil { return nil, err }
		if err := side.needBlock(op.block); err != nil { return nil, err }
		valid, err := side.valid("MoveBlock")
		if err != nil { return nil, err }
		return valid.move(op.block, target, op.after)
	case "retype":
		if err := side.needBlock(op.block); err != nil { return nil, err }
		valid, err := side.valid("RetypeBlock")
		if err != nil { return nil, err }
		return valid.RetypeBlock(op.block, op.retype, maps.Clone(op.attrs))
	case "delete_row", "delete_column":
		if err := side.needBlock(op.block); err != nil { return nil, err }
		valid, err := side.valid("DeleteTable")
		if err != nil { return nil, err }
		if op.kind == "delete_row" { return valid.DeleteTableRow(op.block, op.index) }
		return valid.DeleteTableColumn(op.block, op.index)
	}
	return nil, fmt.Errorf("unknown parity operation %q", op.kind)
}

func parityError(err error) string {
	if err == nil { return "" }
	return fmt.Sprintf("%T %v", err, err)
}

func parityCascade(quote string, occurrence *int, written, listItem, spelling func(string, *int) (Range, error)) (Range, error) {
	if ParseListItemQuote(quote).Text != "" {
		for _, lookup := range []func(string, *int) (Range, error){written, listItem} {
			r, err := lookup(quote, occurrence)
			var missing *ErrQuoteNotFound
			if err == nil || !errors.As(err, &missing) || missing.Matches != 0 { return r, err }
		}
	}
	return spelling(quote, occurrence)
}

type wholeParitySide struct { before *Node }

func (w *wholeParitySide) locate(quote string, heading bool, occurrence *int) (Range, error) {
	valid, err := ValidateDocument(w.before, "FindQuote")
	if err != nil { return Range{}, err }
	if heading { return valid.FindHeading(quote, occurrence) }
	finder := valid.EditQuoteFinder()
	return parityCascade(quote, occurrence, finder.FindWritten, func(quote string, occurrence *int) (Range, error) {
		r, _, err := finder.FindListItem(quote, occurrence)
		return r, err
	}, func(quote string, occurrence *int) (Range, error) {
		r, _, err := finder.FindSpelling(quote, occurrence, nil)
		return r, err
	})
}

func (*wholeParitySide) need(Range) error { return nil }
func (*wholeParitySide) needBlock(string) error { return nil }
func (w *wholeParitySide) valid(operation string) (parityValid, error) {
	valid, err := ValidateDocument(w.before, operation)
	return wholeParityValid{valid}, err
}
func (w *wholeParitySide) parse(markdown string, opens bool, parent string) (*Node, error) {
	if parent != "" { return ParseFragmentInto(markdown, parent, NewWriteBudget(), w.before) }
	return ParseFragmentHolding(markdown, opens, NewWriteBudget(), w.before)
}

type wholeParityValid struct { ValidDocument }

func (v wholeParityValid) Splice(r Range, with *Node) (*SparseDocument, error) {
	out, err := v.ValidDocument.Splice(r, with)
	return WholeDocument(out), err
}
func (v wholeParityValid) InsertAt(boundary Boundary, with *Node) (*SparseDocument, error) {
	out, err := v.ValidDocument.InsertAt(boundary, with)
	return WholeDocument(out), err
}
func (v wholeParityValid) DeleteTextblock(r Range) (*SparseDocument, bool, error) {
	out, removed, err := v.ValidDocument.DeleteTextblock(r)
	return WholeDocument(out), removed, err
}
func (v wholeParityValid) DeleteBlockKeeping(id string, held map[string]struct{}) (*SparseDocument, error) {
	out, err := v.ValidDocument.DeleteBlockKeeping(id, held)
	return WholeDocument(out), err
}
func (v wholeParityValid) InsertInto(id string, parse func(string) (*Node, error)) (*SparseDocument, *Node, error) {
	out, fragment, err := v.ValidDocument.InsertInto(id, parse)
	return WholeDocument(out), fragment, err
}
func (v wholeParityValid) RetypeBlock(id, typ string, attrs map[string]any) (*SparseDocument, error) {
	out, err := v.ValidDocument.RetypeBlock(id, typ, attrs)
	return WholeDocument(out), err
}
func (v wholeParityValid) DeleteTableRow(id string, index int) (*SparseDocument, error) {
	out, err := v.ValidDocument.DeleteTableRow(id, index)
	return WholeDocument(out), err
}
func (v wholeParityValid) DeleteTableColumn(id string, index int) (*SparseDocument, error) {
	out, err := v.ValidDocument.DeleteTableColumn(id, index)
	return WholeDocument(out), err
}
func (v wholeParityValid) move(id string, target Range, after bool) (*SparseDocument, error) {
	out, err := v.ValidDocument.MoveBlock(id, target, after)
	return WholeDocument(out), err
}

type incrementalParitySide struct {
	txn *crdt.Transaction
	fragment *crdt.YXmlFragment
	elements []*crdt.YXmlElement
	doc *SparseDocument
	layout *Layout
	markdown string
	offsets []BlockOffset
}

func (s *incrementalParitySide) begin() error {
	bounds, err := NewLiveFinder(s.txn, s.fragment).BlockBounds(nil)
	if err != nil { return err }
	s.elements = nil
	s.fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		element, _ := child.(*crdt.YXmlElement)
		s.elements = append(s.elements, element)
		return true
	})
	if len(s.elements) != len(bounds) { return fmt.Errorf("%w: %d elements and %d bounds", ErrStandIn, len(s.elements), len(bounds)) }
	s.doc, err = NewSparseDocument(bounds)
	return err
}
func (s *incrementalParitySide) fill(index int) error {
	if _, held := s.doc.Block(index); held { return nil }
	if index < 0 || index >= len(s.elements) || s.elements[index] == nil { return ErrStandIn }
	block, _, err := ReadBlockInTransaction(s.txn, s.elements[index])
	if err != nil { return err }
	if err := s.doc.Fill(index, block); err != nil { return err }
	return nil
}
func (s *incrementalParitySide) fillAll() error {
	for index := range s.elements {
		if err := s.fill(index); err != nil { return err }
	}
	return nil
}
func (s *incrementalParitySide) finder() *LiveFinder {
	runs, blocks := s.doc.Runs(len(s.elements))
	return NewSubstitutedFinder(s.txn, s.fragment, runs, blocks)
}
func (s *incrementalParitySide) locate(quote string, heading bool, occurrence *int) (Range, error) {
	finder := s.finder()
	if heading { return finder.Heading(quote, occurrence) }
	spelled := func(r Range, needle string, err error) (Range, error) {
		if err != nil || needle == "" { return r, err }
		if err := s.need(r); err != nil { return Range{}, err }
		at, ok := s.doc.ContainingTextblock(r.From)
		if !ok { return Range{}, fmt.Errorf("%w: streamed match has no textblock", ErrSchema) }
		if _, ok := at.SpellingOf(r, needle); !ok { return Range{}, fmt.Errorf("%w: streamed match has no spelling", ErrSchema) }
		return r, nil
	}
	return parityCascade(quote, occurrence, finder.FindWritten, func(quote string, occurrence *int) (Range, error) {
		return spelled(finder.FindListItem(quote, occurrence))
	}, func(quote string, occurrence *int) (Range, error) {
		return spelled(finder.FindSpelling(quote, occurrence, nil))
	})
}
func (s *incrementalParitySide) need(r Range) error {
	first, last, err := s.finder().BlockIndexes(r)
	if err != nil { return err }
	for index := first; index <= last && index < s.doc.Blocks(); index++ {
		if _, held := s.doc.Block(index); held { continue }
		if live, stands := s.doc.LiveIndex(index); stands {
			if err := s.fill(live); err != nil { return err }
		}
	}
	return nil
}
func (s *incrementalParitySide) needBlock(id string) error {
	index, held, err := s.finder().BlockIndex(id, false)
	if err != nil { return err }
	if !held { return fmt.Errorf("%w: block %q", ErrTargetNotFound, id) }
	if _, read := s.doc.Block(index); read { return nil }
	if live, stands := s.doc.LiveIndex(index); stands { return s.fill(live) }
	return nil
}
func (s *incrementalParitySide) valid(operation string) (parityValid, error) {
	valid, err := s.layout.ValidateSparseDocument(s.doc, operation)
	return sparseParityValid{ValidSparseDocument: valid, side: s}, err
}
func (s *incrementalParitySide) parse(markdown string, opens bool, parent string) (*Node, error) {
	return s.layout.ParseSparseFragment(markdown, opens, parent, NewWriteBudget(), s.doc)
}
func (s *incrementalParitySide) read(after *SparseDocument) func(int) (*Node, error) {
	return func(index int) (*Node, error) {
		if block, held := after.Block(index); held { return block, nil }
		live, stands := after.LiveIndex(index)
		if !stands { return nil, ErrStandIn }
		if err := s.fill(live); err != nil { return nil, err }
		block, _ := after.Block(index)
		return block, nil
	}
}

type sparseParityValid struct { ValidSparseDocument; side *incrementalParitySide }
func (v sparseParityValid) move(id string, target Range, after bool) (*SparseDocument, error) {
	out, err := v.MoveBlock(id, target, after, nil)
	if !errors.Is(err, ErrStandIn) { return out, err }
	if err := v.side.fillAll(); err != nil { return nil, err }
	valid, err := v.side.layout.ValidateSparseDocument(v.side.doc, "MoveBlock")
	if err != nil { return nil, err }
	return valid.MoveBlock(id, target, after, nil)
}

func parityToken(tree *Node) (string, error) {
	valid, err := ValidateDocument(tree, "TokenJSON")
	if err != nil { return "", err }
	encoded, err := valid.TokenJSON(nil)
	if err != nil { return "", err }
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
func parityLayoutOf(markdown string, offsets []BlockOffset, layout *Layout, answer *parityAnswer) {
	answer.markdown, answer.ends, answer.flags, answer.offsets = markdown, slices.Clone(layout.ends), slices.Clone(layout.flags), slices.Clone(offsets)
	_, _, _, answer.size = layout.Measure(markdown)
	answer.tasks, _ = layout.TasksRecorded()
	answer.records = make([]string, len(layout.ends))
	layout.measurements().each(func(index int, block *measuredBlock) bool {
		copy := *block
		copy.stored.block = 0
		answer.records[index] = fmt.Sprintf("%+v", copy)
		return true
	})
}

func (c parityCase) run(t *testing.T, schema [2]BlockSchema) (written, spliced, decided, installs int) {
	t.Helper()
	if err := Install(schema[1]); err != nil { t.Fatal(err) }
	wholeDoc, incrementalDoc := crdt.New(crdt.WithClientID(1)), crdt.New(crdt.WithClientID(1))
	defer wholeDoc.Destroy()
	defer incrementalDoc.Destroy()
	wholeFragment, incrementalFragment := wholeDoc.GetXmlFragment("prosemirror"), incrementalDoc.GetXmlFragment("prosemirror")
	seed := &Node{Type: "doc", Children: c.blocks}
	for _, pair := range []struct{ doc *crdt.Doc; fragment *crdt.YXmlFragment }{{wholeDoc, wholeFragment}, {incrementalDoc, incrementalFragment}} {
		if err := pair.doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, pair.fragment, seed) }); err != nil { t.Fatal(err) }
	}
	var heldMarkdown string
	var heldOffsets []BlockOffset
	var heldLayout *Layout
	if err := Install(schema[0]); err != nil { t.Fatal(err) }
	creatable := false
	for step, op := range c.ops {
		if op.kind == "install" {
			if err := Install(schema[boolInt(op.creatable)]); err != nil { t.Fatal(err) }
			before, err := ReadForRendering(wholeFragment)
			if err != nil { t.Fatal(err) }
			old, err := Render(before)
			if err != nil { t.Fatal(err) }
			if err := Install(schema[boolInt(!op.creatable)]); err != nil { t.Fatal(err) }
			other, err := Render(before)
			if err != nil || other == old { t.Fatalf("install did not respell generated minutes: %v", err) }
			if err := Install(schema[boolInt(op.creatable)]); err != nil { t.Fatal(err) }
			creatable = op.creatable
			installs++
			continue
		}
		if err := Install(schema[boolInt(creatable)]); err != nil { t.Fatal(err) }
		mintPrefix := fmt.Sprintf("case-%s-step-%d", c.name, step)
		mint := func() func() string { count := 0; return func() string { count++; return fmt.Sprintf("%s-%d", mintPrefix, count) } }
		var want, got parityAnswer
		var wholeAfter *Node
		SetBlockIDGenerator(mint())
		if err := wholeDoc.TransactE(func(txn *crdt.Transaction) error {
			before, err := ReadInTransaction(txn, wholeFragment)
			if err != nil { want.refusal = parityError(err); return nil }
			out, err := parityApply(&wholeParitySide{before}, op, &want)
			if err != nil { want.refusal = parityError(err); return nil }
			wholeAfter, err = out.Whole()
			if err != nil { want.refusal = parityError(err); return nil }
			want.verdict = parityError(RefuseMisreadWrite(before, wholeAfter))
			if want.verdict != "" { return nil }
			previous, _, _ := measuredReadbackLayout(t, before)
			markdown, offsets, layout := measuredReadbackLayout(t, wholeAfter)
			verdict, err := RefuseMisreadStored(before, previous, wholeAfter, markdown)
			if err != nil { want.refusal = parityError(err); return nil }
			want.stored = fmt.Sprint(verdict.Block, parityError(verdict.Refusal), verdict.Excused)
			valid, err := ValidateDocument(wholeAfter, "UpdateDocument")
			if err == nil { err = UpdateDocument(txn, wholeFragment, valid, before) }
			if err != nil { want.refusal = parityError(err); return nil }
			want.token, err = parityToken(wholeAfter)
			if err != nil { want.refusal = parityError(err); return nil }
			parityLayoutOf(markdown, offsets, layout, &want)
			return nil
		}); err != nil { t.Fatal(err) }
		SetBlockIDGenerator(mint())
		if err := incrementalDoc.TransactE(func(txn *crdt.Transaction) error {
			if heldLayout == nil || heldLayout.Schema() != ServedSchema() {
				before, err := ReadInTransaction(txn, incrementalFragment)
				if err != nil { got.refusal = parityError(err); return nil }
				heldMarkdown, heldOffsets, heldLayout = measuredReadbackLayout(t, before)
			}
			side := &incrementalParitySide{txn: txn, fragment: incrementalFragment, layout: heldLayout, markdown: heldMarkdown, offsets: heldOffsets}
			if err := side.begin(); err != nil { got.refusal = parityError(err); return nil }
			out, err := parityApply(side, op, &got)
			if err != nil { got.refusal = parityError(err); return nil }
			runs, _ := out.Runs(len(side.elements))
			markdown, offsets, layout, ok, _, _ := side.layout.AgentSplice(side.markdown, side.offsets, runs, side.read(out))
			if !ok {
				if err := side.fillAll(); err != nil { got.refusal = parityError(err); return nil }
				after, err := out.Whole()
				if err != nil { got.refusal = parityError(err); return nil }
				markdown, offsets, layout = measuredReadbackLayout(t, after)
			}
			fromBlocks := side.layout.WriteReadsBackWithLayout(layout, side.doc, out, runs)
			if !fromBlocks {
				if err := side.fillAll(); err != nil { got.refusal = parityError(err); return nil }
				got.verdict = parityError(side.layout.RefuseMisreadWrite(side.doc, out, runs))
			}
			if got.verdict != "" { return nil }
			verdict, cause := layout.StoredVerdictFromBlocks(side.layout, side.doc, out)
			if cause != "" {
				if err := side.fillAll(); err != nil { got.refusal = parityError(err); return nil }
				before, err := side.doc.Whole()
				if err != nil { got.refusal = parityError(err); return nil }
				after, err := out.Whole()
				if err != nil { got.refusal = parityError(err); return nil }
				verdict, err = RefuseMisreadStored(before, side.markdown, after, markdown)
				if err != nil { got.refusal = parityError(err); return nil }
			}
			got.stored = fmt.Sprint(verdict.Block, parityError(verdict.Refusal), verdict.Excused)
			valid, err := side.layout.ValidateSparseDocument(out, "UpdateDocumentBlocks")
			if err == nil { err = UpdateDocumentBlocks(txn, incrementalFragment, valid, runs) }
			if err != nil { got.refusal = parityError(err); return nil }
			got.token, err = StreamDocumentToken(txn, incrementalFragment, nil, nil)
			if err != nil { got.refusal = parityError(err); return nil }
			parityLayoutOf(markdown, offsets, layout, &got)
			heldMarkdown, heldOffsets, heldLayout = markdown, offsets, layout
			written++
			if ok { spliced++ }
			if fromBlocks { decided++ }
			return nil
		}); err != nil { t.Fatal(err) }
		if got.refusal != "" || got.verdict != "" {
			if !reflect.DeepEqual(want, got) { t.Fatalf("%s step %d %s: whole %+v, incremental %+v", c.name, step, op.kind, want, got) }
			continue
		}
		if len(got.records) != len(want.records) { t.Fatalf("different record counts: whole %d, incremental %d", len(want.records), len(got.records)) }
		for index, record := range got.records {
			if record != want.records[index] { t.Fatalf("%s step %d block %d: whole record %s, incremental %s", c.name, step, index, want.records[index], record) }
		}
		want.records, got.records = nil, nil
		if !reflect.DeepEqual(want, got) { t.Fatalf("%s step %d %s: whole %+v, incremental %+v", c.name, step, op.kind, want, got) }
	}
	return
}

func paritySchemas(t *testing.T) [2]BlockSchema {
	t.Helper()
	var base BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &base); err != nil { t.Fatal(err) }
	var schemas [2]BlockSchema
	for index := range schemas {
		encoded, err := json.Marshal(base)
		if err != nil { t.Fatal(err) }
		if err := json.Unmarshal(encoded, &schemas[index]); err != nil { t.Fatal(err) }
		found := false
		for typ := range schemas[index].Types {
			if schemas[index].Types[typ].Name != "plan_task" { continue }
			for attr := range schemas[index].Types[typ].Attributes {
				attribute := &schemas[index].Types[typ].Attributes[attr]
				if attribute.Name != "size" { continue }
				attribute.CreatableSince = attribute.Since
				if index == 0 { attribute.CreatableSince = base.Version + 1 }
				found = true
			}
		}
		if !found { t.Fatal("plan_task has no size attribute") }
	}
	return schemas
}

func parityDocument(rng *rand.Rand) (*Node, error) {
	pieces := []string{":::plan_task{#task}\nWork.\n:::"}
	for index := range 3 + rng.IntN(9) {
		switch rng.IntN(12) {
		case 0: pieces = append(pieces, fmt.Sprintf("Ship it %d.&#32;", index))
		case 1: pieces = append(pieces, fmt.Sprintf("Plain %d with **strong** and _emphasis_ and [link](https://example.com) and `code`.", index))
		case 2: pieces = append(pieces, fmt.Sprintf("## Heading %d", index))
		case 3: pieces = append(pieces, fmt.Sprintf(":::callout{#callout%d kind=\"note\" title=\"Note\"}\nBody %d.\n:::", index, index))
		case 4: pieces = append(pieces, fmt.Sprintf("- one %d\n- two %d", index, index))
		case 5: pieces = append(pieces, fmt.Sprintf("* loose %d\n\n* spread %d", index, index))
		case 6: pieces = append(pieces, fmt.Sprintf("1. first %d\n2. second %d", index, index))
		case 7: pieces = append(pieces, fmt.Sprintf("- [ ] open %d\n- [x] done %d", index, index))
		case 8: pieces = append(pieces, fmt.Sprintf("+ item %d\n\n  more %d\n\n+ other %d", index, index, index))
		case 9: pieces = append(pieces, fmt.Sprintf("| head %d | col |\n| --- | --- |\n| x%d | y%d |\n| z%d | w%d |", index, index, index, index, index))
		case 10: pieces = append(pieces, fmt.Sprintf("Text[^a] here %d.", index), fmt.Sprintf("[^a]: Note %d.", index))
		default: pieces = append(pieces, fmt.Sprintf("Words %d as they stand.", index))
		}
	}
	tree, err := ParseRendering(strings.Join(pieces, "\n\n") + "\n")
	if err != nil { return nil, err }
	tree.Children[0].Attrs.Block["size"] = float64(30)
	EnsureBlockIDs(tree)
	return tree, nil
}

type parityFacts struct { texts, headings, markers, tops, items, typed, tables []string }
func parityFactsOf(tree *Node) parityFacts {
	var facts parityFacts
	for _, block := range tree.Children {
		if block.Type != "plan_task" && block.ID() != "" { facts.tops = append(facts.tops, block.ID()) }
		if IsTypedBlock(block.Type) && block.Type != "plan_task" { facts.typed = append(facts.typed, block.ID()) }
		if block.Type == "table" { facts.tables = append(facts.tables, block.ID()) }
	}
	Walk(tree, func(node *Node) bool {
		if node.Type == "list_item" { facts.items = append(facts.items, node.ID()) }
		if !isTextblock(node.Type) { return true }
		if text := TextContent(node); text != "" {
			facts.texts = append(facts.texts, text)
			if node.Type == "heading" { facts.headings = append(facts.headings, text) }
		}
		return true
	})
	return facts
}
func parityPick(rng *rand.Rand, values []string) string { return values[rng.IntN(len(values))] }
func (facts parityFacts) operation(rng *rand.Rand, kind string) (parityOp, bool) {
	op := parityOp{kind: kind, after: rng.IntN(2) == 0}
	if len(facts.texts) == 0 || len(facts.tops) == 0 { return op, false }
	switch kind {
	case "replace", "insert", "delete_text", "move":
		op.quote = parityPick(rng, facts.texts)
		if rng.IntN(3) == 0 { op.quote = strings.TrimRight(op.quote, " ") + "\n" }
		if len(facts.headings) > 0 && kind != "replace" && kind != "delete_text" && rng.IntN(4) == 0 { op.quote, op.heading = parityPick(rng, facts.headings), true }
		if rng.IntN(2) == 0 { occurrence := rng.IntN(3); op.occurrence = &occurrence }
	}
	switch kind {
	case "replace": op.with = parityPick(rng, []string{"Shipped", "**bold** words", "`code`", "[link](https://example.com/x)", "_emphasis_", "two words"})
	case "insert": op.with = parityPick(rng, []string{"## New heading", "New paragraph.", "- new item", "| a | b |\n| --- | --- |\n| 1 | 2 |", "[^a]: Added.", "> Quoted.", "Ship it.&#32;"})
	case "insert_into":
		if len(facts.typed) == 0 { return op, false }
		op.block, op.with = parityPick(rng, facts.typed), "Inserted into."
	case "delete_block", "retype":
		op.block = parityPick(rng, facts.tops)
		op.retype, op.attrs = "callout", map[string]any{"kind": "warning", "title": "Retyped"}
	case "move":
		op.block = parityPick(rng, slices.Concat(facts.tops, facts.items))
	case "delete_row", "delete_column":
		if len(facts.tables) == 0 { return op, false }
		op.block, op.index = parityPick(rng, facts.tables), rng.IntN(3)
	case "install": op.creatable = rng.IntN(2) == 0
	}
	return op, true
}

//nolint:paralleltest // It installs process-wide schemas and assigns deterministic block IDs.
func TestTheIncrementalPathAnswersWhatTheWholePathAnswers(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	schemas := paritySchemas(t)
	kinds := []string{"replace", "insert", "insert_into", "delete_block", "delete_text", "move", "retype", "delete_row", "delete_column", "install"}
	var written, spliced, decided, installs int
	for trial := range *parityCases {
		rng := rand.New(rand.NewPCG(*paritySeed, uint64(trial)))
		if err := Install(schemas[0]); err != nil { t.Fatal(err) }
		count := 0
		SetBlockIDGenerator(func() string { count++; return fmt.Sprintf("g-%d", count) })
		tree, err := parityDocument(rng)
		if err != nil { t.Fatal(err) }
		facts := parityFactsOf(tree)
		c := parityCase{name: fmt.Sprint(trial), blocks: tree.Children}
		for step := range 1 + rng.IntN(6) {
			kind := kinds[(trial+step)%len(kinds)]
			op, ok := facts.operation(rng, kind)
			if ok { c.ops = append(c.ops, op) }
		}
		if len(c.ops) > 0 && c.ops[len(c.ops)-1].kind == "install" { c.ops = append(c.ops, parityOp{kind: "replace", quote: "Work.", with: "Work done."}) }
		t.Run(fmt.Sprintf("generated/%d", trial), func(t *testing.T) {
			w, s, d, i := c.run(t, schemas)
			written, spliced, decided, installs = written+w, spliced+s, decided+d, installs+i
		})
	}
	for _, c := range parityRegressionRows(t) {
		t.Run("regression/"+c.name, func(t *testing.T) { c.run(t, schemas) })
	}
	if written == 0 || spliced == 0 || decided == 0 || installs == 0 { t.Fatalf("missing path: written=%d spliced=%d block verdicts=%d installs=%d", written, spliced, decided, installs) }
	t.Logf("seed=%d S=%d written=%d spliced=%d block verdicts=%d schema installs=%d", *paritySeed, *parityCases, written, spliced, decided, installs)
}

func parityRegressionRows(t *testing.T) []parityCase {
	t.Helper()
	parse := func(source string) *Node {
		tree, err := Parse(source)
		if err != nil { t.Fatal(err) }
		return tree
	}
	row := func(name string, tree *Node, op func(*Node) parityOp) parityCase {
		EnsureBlockIDs(tree)
		return parityCase{name: name, blocks: tree.Children, ops: []parityOp{op(tree)}}
	}
	moveItem := func(text, target string) func(*Node) parityOp {
		return func(tree *Node) parityOp {
			id := ""
			Walk(tree, func(node *Node) bool { if node.Type == "list_item" && len(node.Children) > 0 && TextContent(node.Children[0]) == text { id = node.ID() }; return true })
			return parityOp{kind: "move", block: id, quote: target, after: true}
		}
	}
	return []parityCase{
		row("trailing white space", parse("Ship it.&#32;\n\nAfter.\n"), func(*Node) parityOp { return parityOp{kind: "replace", quote: "Ship it.\n", with: "Shipped."} }),
		row("code span fence then heading", &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "a\n~~~", Marks: []Mark{{Type: "inlineCode"}}}}}, paragraph("last")}}, func(*Node) parityOp { return parityOp{kind: "insert", quote: "last", with: "## New heading"} }),
		row("two paragraph item into loose list", parse("* x\n\n* y\n\nBetween.\n\n- p one\n\n  p two\n"), moveItem("p one", "x")),
		row("two paragraph item out of loose list", parse("* p one\n\n  p two\n\n* r\n\nBetween.\n\n- s\n- t\n"), moveItem("p one", "s")),
		row("leading mark becomes first", &Node{Type: "doc", Children: []*Node{paragraph("First."), paragraph("\ufeffSecond."), paragraph("Third.")}}, func(tree *Node) parityOp { return parityOp{kind: "move", block: tree.Children[1].ID(), quote: "First."} }),
		row("leading mark stops being first", &Node{Type: "doc", Children: []*Node{paragraph("\ufeffFirst."), paragraph("Second."), paragraph("Third.")}}, func(tree *Node) parityOp { return parityOp{kind: "move", block: tree.Children[0].ID(), quote: "Second.", after: true} }),
		row("charged span table deleted", documentAdding(documentBesideSpannedTable(2, 2), paragraph("last")), func(tree *Node) parityOp { return parityOp{kind: "delete_block", block: tree.Children[1].ID()} }),
		row("duplicate footnote added", parse("Text[^a] here.\n\n[^a]: One.\n\nLast.\n"), func(*Node) parityOp { return parityOp{kind: "insert", quote: "One.", after: true, with: "[^a]: Two."} }),
		row("duplicate footnote deleted", parse("Text[^a] here.\n\n[^a]: One.\n\n[^a]: Two.\n\nLast.\n"), func(tree *Node) parityOp { return parityOp{kind: "delete_block", block: tree.Children[2].ID()} }),
	}
}
