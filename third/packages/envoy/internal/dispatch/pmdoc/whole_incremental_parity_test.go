package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"reflect"
	"runtime/debug"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

var (
	paritySeed  = flag.Uint64("parity.seed", 7430, "the fixed seed for generated whole/incremental parity")
	parityCases = flag.Int("parity.cases", 1000, "the number of generated whole/incremental sequences")
)

type parityOp struct {
	kind, quote, with, block, retype string
	occurrence                       *int
	heading, after, creatable, mid   bool
	index                            int
	attrs                            map[string]any
}

type parityAnswer struct {
	found, refusal, verdict, stored, markdown, token string
	ends                                             []uint32
	flags                                            []blockFlags
	offsets                                          []BlockOffset
	records                                          []string
	size                                             DocumentSize
	tasks                                            TaskProgress
	tasksHeld                                        bool
	totals                                           DocumentTotals
	totalsHeld                                       bool
}

type parityCase struct {
	name      string
	attrs     Attrs
	creatable bool
	blocks    []*Node
	ops       []parityOp
	work      *parityWork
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

func parityApply(side paritySide, op parityOp, answer *parityAnswer) (out *SparseDocument, err error) {
	defer func() {
		if op.block != "" && answer.found != "none" && errors.Is(err, ErrTargetNotFound) {
			err = fmt.Errorf("%w: block %q", ErrTargetNotFound, op.block)
		}
	}()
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
		if err != nil {
			return nil, err
		}
		inline, err := ParseInline(op.with, NewWriteBudget())
		if err != nil {
			return nil, err
		}
		valid, err := side.valid("Splice")
		if err != nil {
			return nil, err
		}
		return valid.Splice(r, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: inline}}})
	case "insert":
		target, err := locate()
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
			boundary, err = valid.ListBoundary(target, op.after)
			if err != nil {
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
		r, err := locate()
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
		return valid.Splice(r, &Node{Type: "doc", Children: []*Node{{Type: "paragraph"}}})
	case "move":
		target, err := locate()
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
	return nil, fmt.Errorf("unknown parity operation %q", op.kind)
}

func parityError(err error) string {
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
	return fmt.Sprintf("%T %v %s", err, classes, err.Error())
}

func parityCascade(quote string, occurrence *int, written, listItem, spelling func(string, *int) (Range, error)) (Range, error) {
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

type wholeParitySide struct{ before *Node }

func (w *wholeParitySide) locate(quote string, heading bool, occurrence *int) (Range, error) {
	valid, err := ValidateDocument(w.before, "FindQuote")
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

func (*wholeParitySide) need(Range) error       { return nil }
func (*wholeParitySide) needBlock(string) error { return nil }
func (w *wholeParitySide) valid(operation string) (parityValid, error) {
	valid, err := ValidateDocument(w.before, operation)
	return wholeParityValid{valid}, err
}
func (w *wholeParitySide) parse(markdown string, opens bool, parent string) (*Node, error) {
	if parent != "" {
		return ParseFragmentInto(markdown, parent, NewWriteBudget(), w.before)
	}
	return ParseFragmentHolding(markdown, opens, NewWriteBudget(), w.before)
}

type wholeParityValid struct{ ValidDocument }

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
	out, err := v.ValidDocument.MoveBlock(id, target, after, nil)
	return WholeDocument(out), err
}

type incrementalParitySide struct {
	txn       *crdt.Transaction
	fragment  *crdt.YXmlFragment
	elements  []*crdt.YXmlElement
	doc       *SparseDocument
	layout    *Layout
	markdown  string
	offsets   []BlockOffset
	wholeFill bool
}

func (s *incrementalParitySide) was(index int) (*Node, error) {
	if block, read := s.doc.Block(index); read {
		return block, nil
	}
	return nil, nil
}

func (s *incrementalParitySide) begin() error {
	bounds, err := NewLiveFinder(s.txn, s.fragment).BlockBounds(nil)
	if err != nil {
		return err
	}
	s.elements = nil
	s.fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		element, _ := child.(*crdt.YXmlElement)
		s.elements = append(s.elements, element)
		return true
	})
	if len(s.elements) != len(bounds) {
		return fmt.Errorf("%w: %d elements and %d bounds", ErrStandIn, len(s.elements), len(bounds))
	}
	s.doc, err = NewSparseDocument(bounds)
	return err
}
func (s *incrementalParitySide) fill(index int) error {
	if _, held := s.doc.Block(index); held {
		return nil
	}
	if index < 0 || index >= len(s.elements) || s.elements[index] == nil {
		return ErrStandIn
	}
	block, err := ReadBlockInTransaction(s.txn, s.elements[index])
	if err != nil {
		return err
	}
	if err := s.doc.Fill(index, block); err != nil {
		return err
	}
	if s.layout.HoldsDocumentTotals() && !s.wholeFill {
		filled, _ := s.doc.Block(index)
		if err := s.layout.MeasureBlock(s.markdown, index, filled); err != nil {
			return err
		}
	}
	return nil
}
func (s *incrementalParitySide) fillAll() error {
	s.wholeFill = true
	for index := range s.elements {
		if err := s.fill(index); err != nil {
			return err
		}
	}
	return nil
}
func (s *incrementalParitySide) finder() *LiveFinder {
	runs, blocks := s.doc.Runs(len(s.elements))
	return NewSubstitutedFinder(s.txn, s.fragment, runs, blocks)
}
func (s *incrementalParitySide) locate(quote string, heading bool, occurrence *int) (Range, error) {
	finder := s.finder()
	if heading {
		return finder.Heading(quote, occurrence)
	}
	spelled := func(r Range, needle string, err error) (Range, error) {
		if err != nil || needle == "" {
			return r, err
		}
		if err := s.need(r); err != nil {
			return Range{}, err
		}
		at, ok := s.doc.ContainingTextblock(r.From)
		if !ok {
			return Range{}, fmt.Errorf("%w: streamed match has no textblock", ErrSchema)
		}
		if _, ok := at.SpellingOf(r, needle); !ok {
			return Range{}, fmt.Errorf("%w: streamed match has no spelling", ErrSchema)
		}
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
	if err != nil {
		return err
	}
	for index := first; index <= last && index < s.doc.Blocks(); index++ {
		if _, held := s.doc.Block(index); held {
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
	index, held, err := s.finder().BlockIndex(id, false)
	if err != nil {
		return err
	}
	if !held {
		return ErrTargetNotFound
	}
	if _, read := s.doc.Block(index); read {
		return nil
	}
	if live, stands := s.doc.LiveIndex(index); stands {
		return s.fill(live)
	}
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
		if block, held := after.Block(index); held {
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

type sparseParityValid struct {
	ValidSparseDocument
	side *incrementalParitySide
}

func (v sparseParityValid) move(id string, target Range, after bool) (*SparseDocument, error) {
	out, first, last, err := v.MoveBlock(id, target, after)
	if err != nil || last < first {
		return out, err
	}
	read := v.side.read(out)
	for index := first; index <= last; index++ {
		if _, err := read(index); err != nil {
			return nil, err
		}
	}
	if agreed, decided := v.side.layout.AgreeWithReadBackFromBlocks(v.Document(), out, first, last, false); decided {
		return agreed, nil
	}
	if err := v.side.fillAll(); err != nil {
		return nil, err
	}
	return out.derived(AgreeWithReadBack(v.Document().node(), out.node(), first, last, false, nil)), nil
}

func parityToken(tree *Node) (string, error) {
	valid, err := ValidateDocument(tree, "TokenJSON")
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
func parityLayoutOf(markdown string, offsets []BlockOffset, layout *Layout, answer *parityAnswer) {
	answer.markdown, answer.ends, answer.flags, answer.offsets = markdown, slices.Clone(layout.ends), slices.Clone(layout.flags), slices.Clone(offsets)
	_, _, _, answer.size = layout.Measure(markdown)
	answer.tasks, answer.tasksHeld = layout.TasksRecorded()
	answer.totals, answer.totalsHeld = layout.DocumentTotals()
	answer.records = make([]string, len(layout.ends))
	layout.measurements().each(func(index int, block *measuredBlock) bool {
		answer.records[index] = parityRecord(*block)
		return true
	})
	if layout.HoldsDocumentTotals() {
		for index, block := range layout.partial.blocks {
			answer.records[index] = parityRecord(block)
		}
	}
}

func parityRecord(block measuredBlock) string {
	block.stored.block = 0
	return fmt.Sprintf("%+v", block)
}

type parityRendered struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
}

func wholeParityEdit(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, op parityOp, want *parityAnswer) (stored *Node, keep bool, err error) {
	t.Helper()
	before, err := ReadInTransaction(txn, fragment)
	if err != nil {
		return nil, false, err
	}
	out, err := parityApply(&wholeParitySide{before}, op, want)
	if err != nil {
		return nil, false, err
	}
	after, err := out.Whole()
	if err != nil {
		return nil, false, err
	}
	if want.verdict = parityError(RefuseMisreadWrite(before, after, nil)); want.verdict != "" {
		return nil, false, nil
	}
	valid, err := ValidateDocument(after, "UpdateDocument")
	if err != nil {
		return nil, false, err
	}
	if err := UpdateDocument(txn, fragment, valid, before); err != nil {
		return nil, false, err
	}
	if stored, err = ReadInTransaction(txn, fragment); err != nil {
		return nil, false, err
	}
	previous, _, _ := measuredReadbackLayout(t, before)
	markdown, offsets, layout := measuredReadbackLayout(t, stored)
	verdict, err := RefuseMisreadStored(before, previous, stored, markdown, nil)
	if err != nil {
		return stored, false, err
	}
	want.stored = fmt.Sprint(verdict.Block, parityError(verdict.Refusal), verdict.Excused)
	if verdict.Refusal != nil {
		return stored, false, nil
	}
	if want.token, err = parityToken(stored); err != nil {
		return stored, false, err
	}
	parityLayoutOf(markdown, offsets, layout, want)
	return stored, true, nil
}

func incrementalParityEdit(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, op parityOp, held parityRendered, totals bool, got *parityAnswer) (made parityRendered, did parityWork, keep bool, err error) {
	t.Helper()
	if held.layout == nil || held.layout.Schema() != ServedSchema() {
		before, err := ReadInTransaction(txn, fragment)
		if err != nil {
			return made, did, false, err
		}
		held.markdown, held.offsets, held.layout = parityRendering(t, before, totals)
	}
	side := &incrementalParitySide{txn: txn, fragment: fragment, layout: held.layout.ForEdit(), markdown: held.markdown, offsets: held.offsets}
	if err := side.begin(); err != nil {
		return made, did, false, err
	}
	out, err := parityApply(side, op, got)
	if err != nil {
		return made, did, false, err
	}
	runs, _ := out.Runs(len(side.elements))
	fromBlocks := side.layout.WriteReadsBackFromBlocks(side.doc, out, runs)
	if !fromBlocks {
		before, after, err := side.whole(out)
		if err != nil {
			return made, did, false, err
		}
		if got.verdict = parityError(RefuseMisreadWrite(before, after, nil)); got.verdict != "" {
			return made, did, false, nil
		}
	}
	valid, err := side.layout.ValidateSparseDocument(out, "UpdateDocumentBlocks")
	if err != nil {
		return made, did, false, err
	}
	if err := UpdateDocumentBlocks(txn, fragment, side.doc, runs, valid); err != nil {
		return made, did, false, err
	}
	if out, err = side.asStored(out, runs); err != nil {
		return made, did, false, err
	}
	var spliced bool
	made.markdown, made.offsets, made.layout, spliced, _, _ = side.layout.AgentSplice(side.markdown, side.offsets, runs, side.read(out), side.was)
	if !spliced {
		_, after, err := side.whole(out)
		if err != nil {
			return made, did, false, err
		}
		made.markdown, made.offsets, made.layout = parityRendering(t, after, totals)
	}
	verdict, cause := made.layout.StoredVerdictFromBlocks(side.layout, side.doc, out)
	if cause != "" {
		before, after, err := side.whole(out)
		if err != nil {
			return made, did, false, err
		}
		if verdict, err = RefuseMisreadStored(before, side.markdown, after, made.markdown, nil); err != nil {
			return made, did, false, err
		}
	}
	got.stored = fmt.Sprint(verdict.Block, parityError(verdict.Refusal), verdict.Excused)
	if verdict.Refusal != nil {
		return made, did, false, nil
	}
	if got.token, err = StreamDocumentToken(txn, fragment, nil, nil); err != nil {
		return made, did, false, err
	}
	parityLayoutOf(made.markdown, made.offsets, made.layout, got)
	did = parityWork{written: 1, spliced: boolInt(spliced), fromBlocks: boolInt(fromBlocks), unmeasured: boolInt(!side.layout.blocksReadAlone())}
	return made, did, true, nil
}

func (s *incrementalParitySide) whole(out *SparseDocument) (before, after *Node, err error) {
	if err := s.fillAll(); err != nil {
		return nil, nil, err
	}
	if before, err = s.doc.Whole(); err != nil {
		return nil, nil, err
	}
	after, err = out.Whole()
	return before, after, err
}

func (s *incrementalParitySide) asStored(out *SparseDocument, runs []BlockRun) (*SparseDocument, error) {
	stored := map[int]*Node{}
	doubled := out.DoubledMarkWrites(runs)
	var readErr error
	s.fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		element, ok := child.(*crdt.YXmlElement)
		if ok && slices.Contains(doubled, index) {
			stored[index], readErr = ReadBlockInTransaction(s.txn, element)
		}
		return readErr == nil
	})
	return out.Replacing(stored), readErr
}

func parityTokenMarksOnce(t *testing.T, tree *Node) string {
	t.Helper()
	Walk(tree, func(node *Node) bool {
		node.Marks = slices.CompactFunc(slices.Clone(node.Marks), func(left, right Mark) bool { return left.Type == right.Type })
		return true
	})
	token, err := parityToken(tree)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func parityStoredMarksOnce(t *testing.T, wrote *Node, incrementalDoc *crdt.Doc, got parityAnswer) bool {
	t.Helper()
	if wrote == nil {
		return false
	}
	if token, err := parityToken(wrote); err != nil {
		t.Fatal(err)
	} else if token == got.token {
		return false
	}
	incremental, err := ReadForRendering(incrementalDoc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	return parityTokenMarksOnce(t, wrote) == parityTokenMarksOnce(t, incremental)
}

func (c parityCase) run(t *testing.T, schema [2]BlockSchema, totals bool) (work parityWork, installs int) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("parity path panicked: %v\n%s", recovered, debug.Stack())
		}
	}()
	if err := Install(schema[1]); err != nil {
		t.Fatal(err)
	}
	wholeDoc, incrementalDoc := crdt.New(crdt.WithClientID(1)), crdt.New(crdt.WithClientID(1))
	defer func() {
		wholeDoc.Destroy()
		incrementalDoc.Destroy()
	}()
	seed := &Node{Type: "doc", Attrs: c.attrs, Children: c.blocks}
	for _, doc := range []*crdt.Doc{wholeDoc, incrementalDoc} {
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(txn *crdt.Transaction) error {
			if err := Update(txn, fragment, seed); err != nil {
				return err
			}
			return doubleParityMarks(txn, fragment)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var held parityRendered
	if err := Install(schema[boolInt(c.creatable)]); err != nil {
		t.Fatal(err)
	}
	var pending *bool
	creatable := c.creatable
	wholeNames, incrementalNames := map[string]string{}, map[string]string{}
	for step, op := range c.ops {
		if op.kind == "install" {
			if err := Install(schema[boolInt(op.creatable)]); err != nil {
				t.Fatal(err)
			}
			before, err := ReadForRendering(wholeDoc.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatal(err)
			}
			old, err := Render(before)
			if err != nil {
				t.Fatal(err)
			}
			if err := Install(schema[boolInt(!op.creatable)]); err != nil {
				t.Fatal(err)
			}
			other, err := Render(before)
			if err != nil || other == old {
				t.Fatalf("install did not respell generated minutes: %v", err)
			}
			if op.mid {
				target := op.creatable
				pending = &target
				if err := Install(schema[boolInt(creatable)]); err != nil {
					t.Fatal(err)
				}
			} else {
				creatable = op.creatable
				if err := Install(schema[boolInt(creatable)]); err != nil {
					t.Fatal(err)
				}
			}
			installs++
			continue
		}
		if err := Install(schema[boolInt(creatable)]); err != nil {
			t.Fatal(err)
		}
		minted := fmt.Sprintf("op%d", step)
		mint := func() func() string { return parityMint(minted) }
		mid := func() {}
		if pending != nil {
			target := *pending
			mid = func() {
				if err := Install(schema[boolInt(target)]); err != nil {
					t.Fatal(err)
				}
			}
		}
		var want, got parityAnswer
		var wrote *Node
		if _, err := paritySchemaTransaction(&wholeDoc, &want, mint, mid, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) (keep bool, err error) {
			wrote, keep, err = wholeParityEdit(t, txn, fragment, op, &want)
			return keep, err
		}); err != nil {
			t.Fatal(err)
		}
		if err := Install(schema[boolInt(creatable)]); err != nil {
			t.Fatal(err)
		}
		var made parityRendered
		var did parityWork
		kept, err := paritySchemaTransaction(&incrementalDoc, &got, mint, mid, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) (keep bool, err error) {
			made, did, keep, err = incrementalParityEdit(t, txn, fragment, op, held, totals, &got)
			return keep, err
		})
		if err != nil {
			t.Fatal(err)
		}
		if kept {
			held = made
			work.add(did)
		}
		if op.kind == "move" && kept && want.token != got.token && parityStoredMarksOnce(t, wrote, incrementalDoc, got) {
			if want.found != got.found {
				t.Fatalf("%s step %d move: whole found %s, incremental %s", c.name, step, want.found, got.found)
			}
			t.Logf("%s step %d move: the whole path stored a neighbour's doubled mark once", c.name, step)
			return
		}
		want, got = want.renamed(wholeNames, minted), got.renamed(incrementalNames, minted)
		if pending != nil {
			creatable, pending = *pending, nil
		}
		if got.refusal != "" || got.verdict != "" || got.stored != "" && len(got.records) == 0 {
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("%s step %d %s: whole %+v, incremental %+v", c.name, step, op.kind, want, got)
			}
			continue
		}
		if len(got.records) != len(want.records) {
			t.Fatalf("different record counts: whole %d, incremental %d", len(want.records), len(got.records))
		}
		for index, record := range got.records {
			if (!totals || record != "") && record != want.records[index] {
				t.Fatalf("%s step %d block %d: whole record %s, incremental %s", c.name, step, index, want.records[index], record)
			}
		}
		want.records, got.records = nil, nil
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("%s step %d %s: whole %+v, incremental %+v", c.name, step, op.kind, want, got)
		}
	}
	return
}

func paritySchemas(t *testing.T) [2]BlockSchema {
	t.Helper()
	var base BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &base); err != nil {
		t.Fatal(err)
	}
	var schemas [2]BlockSchema
	for index := range schemas {
		encoded, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &schemas[index]); err != nil {
			t.Fatal(err)
		}
		found := false
		for typ := range schemas[index].Types {
			if schemas[index].Types[typ].Name != "plan_task" {
				continue
			}
			for attr := range schemas[index].Types[typ].Attributes {
				attribute := &schemas[index].Types[typ].Attributes[attr]
				if attribute.Name != "size" {
					continue
				}
				attribute.CreatableSince = attribute.Since
				if index == 0 {
					attribute.CreatableSince = base.Version + 1
				}
				found = true
			}
		}
		if !found {
			t.Fatal("plan_task has no size attribute")
		}
	}
	return schemas
}

//nolint:paralleltest // It installs process-wide schemas and assigns deterministic block IDs.
func TestTheIncrementalPathAnswersWhatTheWholePathAnswers(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	schemas := paritySchemas(t)
	var work [2]parityWork
	var installs int
	diagnosed := false
	for trial := range *parityCases {
		c, err := generateParityCase(t, schemas, *paritySeed, trial)
		if err != nil {
			t.Fatalf("generate case %d of seed %d: %v", trial, *paritySeed, err)
		}
		t.Run(fmt.Sprintf("generated/%d", trial), func(t *testing.T) {
			ran, installed, failed := c.runArms(t, schemas)
			for arm, next := range ran {
				work[arm].add(next)
			}
			installs += installed
			if !diagnosed {
				for arm, failed := range failed {
					if failed {
						diagnosed = true
						shrunk := c.shrunk(t, schemas, arm == 1)
						t.Logf("%s arm:\n%s\nshrunk to:\n%s", parityArms[arm], c.describe(t, schemas), shrunk.describe(t, schemas))
						break
					}
				}
			}
		})
	}
	for _, c := range parityRegressionRows(t) {
		t.Run("regression/"+c.name, func(t *testing.T) { c.runArms(t, schemas) })
	}
	for arm, ran := range work {
		if ran.written == 0 || ran.spliced == 0 || ran.fromBlocks == 0 || installs == 0 {
			t.Fatalf("%s missing path: %+v installs=%d", parityArms[arm], ran, installs)
		}
		t.Logf("seed=%d S=%d arm=%s work=%+v schema installs=%d", *paritySeed, *parityCases, parityArms[arm], ran, installs)
	}
}
