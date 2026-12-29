package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func measuredReadbackLayout(t testing.TB, doc *Node) (string, []BlockOffset, *Layout) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return doc.Children[index], nil }); err != nil {
		t.Fatal(err)
	}
	return markdown, offsets, layout
}

func compareBlockReadback(t *testing.T, before, after *Node, runs []BlockRun) {
	t.Helper()
	previous, offsets, from := measuredReadbackLayout(t, before)
	markdown, _, now := measuredReadbackLayout(t, after)
	wantWrite := RefuseMisreadWrite(before, after)
	gotWrite := from.RefuseMisreadWrite(WholeDocument(before), WholeDocument(after), runs)
	if fmt.Sprint(gotWrite) != fmt.Sprint(wantWrite) {
		t.Fatalf("block write %v, whole write %v", gotWrite, wantWrite)
	}
	want, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil {
		t.Fatal(err)
	}
	check := func(layout *Layout) {
		if from.WriteReadsBackWithLayout(layout, WholeDocument(before), WholeDocument(after), runs) && wantWrite != nil {
			t.Fatalf("candidate layout accepted a write the whole check refuses: %v", wantWrite)
		}
		got, cause := layout.StoredVerdictFromBlocks(from, WholeDocument(before), WholeDocument(after))
		if cause == "" && (want.Refusal != nil || got.Refusal != nil || got.Block != want.Block || !slices.Equal(got.Excused, want.Excused)) {
			t.Fatalf("block stored verdict %+v, whole %+v", got, want)
		}
		_, _, _, size := layout.Measure(markdown)
		if whole := MeasureDocument(markdown); size != whole {
			t.Fatalf("block measure %+v, whole %+v", size, whole)
		}
		progress, measured := layout.TasksRecorded()
		if !measured || progress != CountTasks(after) {
			t.Fatalf("block tasks %+v, measured=%v, whole %+v", progress, measured, CountTasks(after))
		}
	}
	check(now)
	spliced, _, next, ok, _, _ := from.AgentSplice(previous, offsets, runs, func(index int) (*Node, error) { return after.Children[index], nil })
	if ok {
		if spliced != markdown {
			t.Fatalf("splice %q, whole %q", spliced, markdown)
		}
		check(next)
	}
}

func TestTouchedReadbackMatchesWholeOnCorpus(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("testdata", "corpus", "*.md"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %d paths, %v", len(paths), err)
	}
	checked := 0
	for _, path := range paths {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := Parse(string(source))
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			before := &Node{Type: "doc", Attrs: doc.Attrs, Children: append(slices.Clone(doc.Children), paragraph("untouched sibling"))}
			after := &Node{Type: "doc", Attrs: before.Attrs, Children: append(slices.Clone(before.Children), paragraph("inserted paragraph"))}
			compareBlockReadback(t, before, after, []BlockRun{{Edit: BlockKept, Blocks: len(before.Children)}, {Edit: BlockInserted, Blocks: 1}})
			for index := range before.Children {
				after := replaceBlocks(before, map[int]*Node{index: paragraph("replacement paragraph")})
				compareBlockReadback(t, before, after, changedRuns(len(before.Children), []int{index}))
			}
		})
		checked++
	}
	t.Logf("corpus shapes=%d", checked)
}

func TestTouchedReadbackMatchesWholeOnEditorFixtures(t *testing.T) {
	for _, fixture := range loadFixtures(t) {
		t.Run(fixture.Name, func(t *testing.T) {
			doc := crdt.New()
			defer doc.Destroy()
			if err := crdt.ApplyUpdateV1(doc, fixture.YjsUpdateV1, nil); err != nil {
				t.Fatal(err)
			}
			before, err := ReadForRendering(doc.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Render(before); err != nil {
				t.Fatalf("render %s: %v", fixture.Name, err)
			}
			after := &Node{Type: "doc", Children: append(slices.Clone(before.Children), paragraph("inserted"))}
			compareBlockReadback(t, before, after, []BlockRun{{Edit: BlockKept, Blocks: len(before.Children)}, {Edit: BlockInserted, Blocks: 1}})
		})
	}
}

func TestTouchedReadbackRequiresEveryBlockMeasurement(t *testing.T) {
	before := &Node{Type: "doc", Children: []*Node{paragraph("one"), paragraph("two"), paragraph("three")}}
	_, _, layout := measuredReadbackLayout(t, before)
	after := replaceBlocks(before, map[int]*Node{1: paragraph("changed")})
	broken := *layout
	broken.records = heldRecords(measuredLeaf([]measuredBlock{*layout.measurements().at(0)}))
	broken.records.readAlone = layout.records.readAlone
	if broken.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), changedRuns(3, []int{1})) {
		t.Fatal("an incomplete layout accepted a whole-document verdict")
	}
	if _, cause := broken.StoredVerdictFromBlocks(layout, WholeDocument(before), WholeDocument(after)); cause == "" {
		t.Fatal("an incomplete layout decided a stored verdict")
	}
}

func TestMeasuredReadbackRejectsAnotherReadersBytes(t *testing.T) {
	doc := &Node{Type: "doc", Children: []*Node{paragraph("one"), paragraph("two")}}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(markdown, func(int) (*Node, error) { return paragraph("wrong"), nil }); !errors.Is(err, ErrSchema) {
		t.Fatalf("another reader's block: %v", err)
	}
	if layout.BlocksMeasured() {
		t.Fatal("a failed measure published partial records")
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return doc.Children[index], nil }); err != nil {
		t.Fatal(err)
	}
}

func TestMeasuredReadbackPreservesParserAndSpanlessRefusals(t *testing.T) {
	for _, before := range []*Node{
		documentBesideSpannedTable(100, 60),
		documentBesideSpannedTable(1000, 101),
		{Type: "doc", Children: []*Node{paragraph(""), paragraph("\n")}},
		{Type: "doc", Children: []*Node{paragraph("before"), {Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}, paragraph("after")}},
	} {
		after := &Node{Type: "doc", Children: append(slices.Clone(before.Children), paragraph("new"))}
		compareBlockReadback(t, before, after, []BlockRun{{Edit: BlockKept, Blocks: len(before.Children)}, {Edit: BlockInserted, Blocks: 1}})
	}
	before := documentBesideSpannedTable(100, 60)
	after := documentAdding(before, spanTable([][2]int{{1, 1}, {1, 1}}, [][2]int{{1, 1}}))
	_, _, layout := measuredReadbackLayout(t, before)
	if layout.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), []BlockRun{{Edit: BlockKept, Blocks: len(before.Children)}, {Edit: BlockInserted, Blocks: 1}}) {
		t.Fatal("a short table accepted the spanless write verdict")
	}
}

func TestMeasuredReadbackSharesUntouchedRecords(t *testing.T) {
	before := &Node{Type: "doc"}
	for index := range 1024 {
		before.Children = append(before.Children, paragraph(fmt.Sprintf("paragraph %d", index)))
	}
	markdown, offsets, layout := measuredReadbackLayout(t, before)
	after := replaceBlocks(before, map[int]*Node{512: paragraph("changed")})
	_, _, next, ok, _, _ := layout.AgentSplice(markdown, offsets, changedRuns(1024, []int{512}), func(index int) (*Node, error) {
		if index != 512 {
			t.Fatalf("read untouched block %d", index)
		}
		return after.Children[index], nil
	})
	if !ok {
		t.Fatal("ordinary paragraph splice declined")
	}
	for _, index := range []int{0, 511, 513, 1023} {
		if layout.measurements().at(index) != next.measurements().at(index) {
			t.Fatalf("copied untouched record %d", index)
		}
	}
	if layout.measurements().at(512) == next.measurements().at(512) {
		t.Fatal("kept the changed block's old measurement")
	}
}


func BenchmarkTouchedBlockReadback(b *testing.B) {
	for _, size := range []int{100 << 10, 1 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			before := &Node{Type: "doc"}
			for total := 0; total < size; total += 110 {
				before.Children = append(before.Children, paragraph(strings.Repeat("plain text ", 10)))
			}
			_, _, layout := measuredReadbackLayout(b, before)
			index := len(before.Children) / 2
			after := replaceBlocks(before, map[int]*Node{index: paragraph("replacement paragraph")})
			runs := changedRuns(len(before.Children), []int{index})
			b.Run("whole", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if err := RefuseMisreadWrite(before, after); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("touched", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if !layout.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), runs) {
						b.Fatal("undecided")
					}
				}
			})
		})
	}
}

func TestReadbackFingerprintMatchesWholeEquality(t *testing.T) {
	var nodes []*Node
	for _, fixture := range loadFixtures(t) {
		doc, err := FromJSON(fixture.PMJSON)
		if err == nil {
			nodes = append(nodes, asWritten(doc).Children...)
		}
	}
	for _, a := range nodes {
		for _, b := range nodes {
			for _, aside := range []bool{false, true} {
				ignore := skip{}
				if aside {
					ignore = spreadAside
				}
				if got, want := fingerprint(a, true).equal(fingerprint(b, false), aside), readDifference(a, b, ignore) == ""; got != want {
					t.Fatalf("%s vs %s aside=%v: fingerprint=%v, whole equality=%v", a.Type, b.Type, aside, got, want)
				}
			}
		}
	}
	if len(nodes) == 0 {
		t.Fatal("no fixture nodes")
	}
}
