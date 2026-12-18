package pmdoc

import (
	"errors"
	"reflect"
	"testing"
)

// reachesNode reports whether v reaches a Node through any pointer, slice, array, map, interface
// or struct field, unexported ones included; seen keeps it from walking a pointer twice.
func reachesNode(v reflect.Value, seen map[uintptr]bool) bool {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return false
		}
		if v.Type().Elem() == reflect.TypeFor[Node]() {
			return true
		}
		if seen[v.Pointer()] {
			return false
		}
		seen[v.Pointer()] = true
		return reachesNode(v.Elem(), seen)
	case reflect.Interface:
		return !v.IsNil() && reachesNode(v.Elem(), seen)
	case reflect.Struct:
		for field := range v.NumField() {
			if reachesNode(v.Field(field), seen) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for index := range v.Len() {
			if reachesNode(v.Index(index), seen) {
				return true
			}
		}
	case reflect.Map:
		for entry := v.MapRange(); entry.Next(); {
			if reachesNode(entry.Key(), seen) || reachesNode(entry.Value(), seen) {
				return true
			}
		}
	}
	return false
}

// TestALayoutKeepsNoNode holds the layout a room keeps to holding no tree: the layout a render
// records of a document whose blocks the writer rule marks (inline HTML, a task item ending in a
// comment) reaches no Node, and neither does the layout a splice answers after it changed the
// block after a marked one, whose narrowed flag the splice decides again by reading the marked
// block through its reader. The splice answers what the whole render answers.
func TestALayoutKeepsNoNode(t *testing.T) {
	t.Parallel()
	if !reachesNode(reflect.ValueOf(&blockMarked{node: &Node{Type: "paragraph"}}), map[uintptr]bool{}) {
		t.Fatal("the walk finds no node in a value holding one, so it could not find one in a layout")
	}
	doc, err := Parse("Text with <span>inline HTML</span> in it.\n\nA plain paragraph.\n\n- [ ] task <!-- note -->\n\nThe last paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(layout.marked) < 2 {
		t.Fatalf("UNKNOWN: the layout marks the blocks %v, want the paragraph and the task list, so the check below could see no kept node", layout.marked)
	}
	if reachesNode(reflect.ValueOf(layout), map[uintptr]bool{}) {
		t.Error("the layout a render records reaches a node")
	}
	next := replaceBlocks(doc, map[int]*Node{1: paragraph("A plain paragraph, edited.")})
	want, _, wantLayout, err := RenderWithLayout(next)
	if err != nil {
		t.Fatal(err)
	}
	got, _, gotLayout, ok := layout.Splice(markdown, offsets, changedRuns(4, []int{1}), func(index int) (*Node, error) { return next.Children[index], nil })
	if !ok || got != want || !sameLayout(t, gotLayout, wantLayout, want, next) {
		t.Fatalf("the splice after a marked block answers %q (%v), want the whole render's %q and its layout", got, ok, want)
	}
	if reachesNode(reflect.ValueOf(gotLayout), map[uintptr]bool{}) {
		t.Error("the layout a splice answers reaches a node")
	}
}

// TestMeasureBlocksHoldsItsReaderToTheLayoutsBlocks holds MeasureBlocks to measuring only the
// blocks the layout records: a reader answering a block as another version holds it (a ticked
// task box, the same length), a reader answering another document's blocks (one more first
// block) and a reader answering a block no edit read (a stand-in) are each refused, a reader that
// panics is answered as an error, and none of them leaves records behind. The control: the
// document's own reader measures, and the layout then counts its task.
func TestMeasureBlocksHoldsItsReaderToTheLayoutsBlocks(t *testing.T) {
	t.Parallel()
	const source = "- [ ] first task\n\nA paragraph.\n\nThe last paragraph.\n"
	doc, err := Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	ticked, err := Parse("- [x] first task\n\nA paragraph.\n\nThe last paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	shifted, err := Parse("Intro.\n\n" + source)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		read func(int) (*Node, error)
		want error
	}{
		{"a ticked task box", func(index int) (*Node, error) { return ticked.Children[index], nil }, ErrSchema},
		{"one more first block", func(index int) (*Node, error) { return shifted.Children[index], nil }, ErrSchema},
		{"a stand-in", func(index int) (*Node, error) {
			if index == 1 {
				return StandIn(1, nodeSize(doc.Children[1])), nil
			}
			return doc.Children[index], nil
		}, ErrStandIn},
		{"a reader that panics", func(int) (*Node, error) { panic("the reader fails") }, nil},
	} {
		err := layout.MeasureBlocks(markdown, row.read)
		switch {
		case err == nil:
			t.Errorf("%s: MeasureBlocks answers nil", row.name)
		case row.want != nil && !errors.Is(err, row.want):
			t.Errorf("%s: MeasureBlocks answers %v, want %v", row.name, err, row.want)
		}
		if layout.BlocksMeasured() {
			t.Fatalf("%s: MeasureBlocks kept records after refusing the reader", row.name)
		}
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return doc.Children[index], nil }); err != nil || !layout.BlocksMeasured() {
		t.Fatalf("the document's own reader: MeasureBlocks answers %v, measured %v", err, layout.BlocksMeasured())
	}
	if progress, ok := layout.TasksRecorded(); !ok || progress != (TaskProgress{Total: 1}) {
		t.Errorf("the measured layout counts the tasks %+v (%v), want one open task", progress, ok)
	}
}
