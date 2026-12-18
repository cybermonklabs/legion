package pmdoc

// TD10402c probes of #10402 at ef8cb560. Scratch only: never pushed to the PR branch.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	base "github.com/sjawhar/envoy/internal/dispatch/pmdocbase"
)

// ---------- P1: a layout's records measured from a reader that does not match its rendering ----------

const tdTaskDoc = "Intro paragraph.\n\n- [ ] open task\n\n:::ask{#q1}\nWhich day?\n:::\n\nMiddle paragraph.\n\nLast paragraph.\n"

func tdParse(t testing.TB, md string) *Node {
	t.Helper()
	doc, err := Parse(md)
	if err != nil {
		t.Fatalf("parse %q: %v", md, err)
	}
	return doc
}

// After an edit that keeps the rendering's length (a task box ticked), a reader over the edited
// tree measures the old layout without error; the records then disagree with the markdown, every
// copy shares them, and a later splice carries them into the next layout.
func TestTDMeasureBlocksAcceptsAReaderOverAnEditedTree(t *testing.T) {
	doc0 := tdParse(t, tdTaskDoc)
	markdown, offsets, layout, err := RenderWithLayout(doc0)
	if err != nil {
		t.Fatal(err)
	}
	doc1 := tdParse(t, strings.Replace(tdTaskDoc, "[ ]", "[x]", 1))
	md1, err := Render(doc1)
	if err != nil || len(md1) != len(markdown) || md1 == markdown {
		t.Fatalf("control: the edited rendering is %d bytes (%v), the old %d; want the same length and other bytes", len(md1), err, len(markdown))
	}
	copied := layout.WithTransactionReaderRefusals([]int{1}, []error{ErrSchema})
	err = copied.MeasureBlocks(markdown, blocksOf(doc1))
	t.Logf("MeasureBlocks(old markdown, reader over the edited tree) = %v", err)
	got, ok := layout.TasksRecorded()
	t.Logf("TasksRecorded of the ORIGINAL layout (measured through its copy) = %+v ok=%v; CountTasks(tree it rendered) = %+v; CountTasksMarkdown(its markdown) = %v",
		got, ok, CountTasks(doc0), must(CountTasksMarkdown(markdown)))
	if err == nil && got != CountTasks(doc0) {
		t.Errorf("STALE: MeasureBlocks accepted a reader over another tree of the same length and memoized tasks %+v for a markdown holding %+v", got, CountTasks(doc0))
	}
	// A splice of that layout carries the stale record into the next layout.
	doc2 := replaceBlocks(doc0, map[int]*Node{4: oneBlock(t, "Last paragraph, edited.\n")})
	md2, _, l2, ok2, cause, _ := layout.AgentSplice(markdown, offsets, changedRuns(len(doc0.Children), []int{4}), blocksOf(doc2))
	if !ok2 {
		t.Fatalf("agent splice declined: %s", cause)
	}
	got2, _ := l2.TasksRecorded()
	want2 := must(CountTasksMarkdown(md2))
	t.Logf("after a splice of block 4: TasksRecorded %+v; CountTasksMarkdown(new markdown) %+v", got2, want2)
	if got2 != want2 {
		t.Errorf("STALE CARRIED: the spliced layout records tasks %+v for a markdown holding %+v", got2, want2)
	}
}

// A reader over a tree that gained a block in front (the read point moved past an insert) reads the
// first len(ends) blocks of the wrong tree: no error, records shifted by one block.
func TestTDMeasureBlocksAcceptsAShiftedReader(t *testing.T) {
	doc0 := tdParse(t, tdTaskDoc)
	markdown, _, layout, err := RenderWithLayout(doc0)
	if err != nil {
		t.Fatal(err)
	}
	shifted := &Node{Type: "doc", Attrs: doc0.Attrs, Children: append([]*Node{oneBlock(t, "A new first paragraph.\n")}, doc0.Children...)}
	err = layout.MeasureBlocks(markdown, blocksOf(shifted))
	got, _ := layout.TasksRecorded()
	asks, _ := layout.AskAttributeBlocks([]string{"state"})
	qs, _ := layout.QuestionBlocks()
	t.Logf("MeasureBlocks(shifted reader) = %v; tasks %+v (markdown holds %+v); ask-attribute blocks %v; question blocks %v; Since %d vs DocumentSince %d",
		err, got, CountTasks(doc0), asks, qs, layout.Since(doc0), DocumentSince(doc0))
	if err == nil {
		t.Errorf("SHIFTED: MeasureBlocks accepted a reader over a tree of %d blocks for a layout of %d", len(shifted.Children), len(doc0.Children))
	}
}

// A reader over a sparse document answers a stand-in for a block no edit read: MeasureBlocks
// measures the stand-in as the block.
func TestTDMeasureBlocksMeasuresAStandIn(t *testing.T) {
	doc0 := tdParse(t, tdTaskDoc)
	markdown, _, layout, err := RenderWithLayout(doc0)
	if err != nil {
		t.Fatal(err)
	}
	sparse := func(index int) (*Node, error) {
		if index == 1 {
			return StandIn(1, 40), nil
		}
		return doc0.Children[index], nil
	}
	err = layout.MeasureBlocks(markdown, sparse)
	got, ok := layout.TasksRecorded()
	t.Logf("MeasureBlocks(reader answering a stand-in for block 1) = %v; TasksRecorded %+v ok=%v; the markdown holds %+v", err, got, ok, CountTasks(doc0))
	if err == nil {
		t.Errorf("STAND-IN: MeasureBlocks measured a stand-in as block 1 and recorded tasks %+v for a markdown holding %+v; want ErrStandIn", got, CountTasks(doc0))
	}
}

// The same with a block whose element raises the schema version: Since then under-reports.
func TestTDMeasureBlocksStandInUnderReportsSince(t *testing.T) {
	src := "Intro paragraph.\n\n:::check{#c1 subject=\"code\" branches=\"main\"}\nIt builds.\n:::\n\nLast paragraph.\n"
	doc0 := tdParse(t, src)
	markdown, _, layout, err := RenderWithLayout(doc0)
	if err != nil {
		t.Fatal(err)
	}
	err = layout.MeasureBlocks(markdown, func(index int) (*Node, error) {
		if index == 1 {
			return StandIn(1, 60), nil
		}
		return doc0.Children[index], nil
	})
	marked, ok := layout.MarkedCheckBlocks()
	t.Logf("MeasureBlocks = %v; Since %d, DocumentSince(tree) %d; markdown %q; marked checks %v %v", err, layout.Since(doc0), DocumentSince(doc0), markdown, marked, ok)
	if err == nil && layout.Since(doc0) != DocumentSince(doc0) {
		t.Errorf("STAND-IN SINCE: the layout says the document needs schema %d; it needs %d", layout.Since(doc0), DocumentSince(doc0))
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ---------- P2: the lazy measure under concurrent readers, splices and copies ----------
// Control for the race probe: an unsynchronized write to the records a reader reads must be
// reported by -race, so the probe's clean run means something. Expected to FAIL under -race.
func TestTDRaceControlFires(t *testing.T) {
	doc := tdParse(t, tdTaskDoc)
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() { layout.records = &layoutRecords{} })
	wg.Go(func() { _, _ = layout.TasksRecorded() })
	wg.Wait()
}


func TestTDLazyMeasureRacesReadersAndSplices(t *testing.T) {
	doc := generatedDocument(t, 48<<10)
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !layout.incremental {
		t.Fatal("generated document is not incremental")
	}
	// change one paragraph block
	at := -1
	for index, block := range doc.Children {
		if index > 2 && block.Type == "paragraph" {
			at = index
			break
		}
	}
	changed := cloneNode(doc.Children[at])
	changed.Children = append(changed.Children, &Node{Type: "text", Text: " more words"})
	next := replaceBlocks(doc, map[int]*Node{at: changed})
	runs := changedRuns(len(doc.Children), []int{at})
	want, wantOffsets, wantLayout, err := RenderWithLayout(next)
	if err != nil {
		t.Fatal(err)
	}
	measureLayout(t, want, wantLayout, next)
	wantTasks := CountTasks(doc)
	wantSince := DocumentSince(doc)
	wantSize := MeasureDocument(markdown)
	wantQuestions := QuestionBlocks(markdown)
	refusedCopy := layout.WithTransactionReaderRefusals([]int{1}, []error{ErrSchema})
	copies := []*Layout{layout, refusedCopy}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var spliced []*Layout
	var measuredSeen, unmeasuredSeen, splicedMeasured, splicedUnmeasured atomic.Int64
	var measuredDone atomic.Bool
	start := make(chan struct{})
	for g := range 24 {
		wg.Go(func() {
			<-start
			l := copies[g%2]
			if g == 0 || g == 1 {
				// two measurers, one per copy, start while the others are under way
				for range 3 {
					l.Splice(markdown, offsets, runs, blocksOf(next))
				}
				if err := l.MeasureBlocks(markdown, blocksOf(doc)); err != nil {
					t.Error(err)
				}
				measuredDone.Store(true)
				return
			}
			after := 0
			for iter := 0; iter < 400 && after < 3; iter++ {
				if measuredDone.Load() {
					after++
				}
				switch g%3 + 1 {
				case 1:
					got, gotOffsets, gotLayout, ok := l.Splice(markdown, offsets, runs, blocksOf(next))
					if !ok || got != want || !reflect.DeepEqual(gotOffsets, wantOffsets) {
						t.Errorf("concurrent Splice ok=%v differs from the whole render", ok)
						return
					}
					if gotLayout.BlocksMeasured() {
						splicedMeasured.Add(1)
					} else {
						splicedUnmeasured.Add(1)
					}
					mu.Lock()
					spliced = append(spliced, gotLayout)
					mu.Unlock()
				case 2:
					if tasks, ok := l.TasksRecorded(); ok && tasks != wantTasks {
						t.Errorf("concurrent TasksRecorded %+v want %+v", tasks, wantTasks)
					} else if ok {
						measuredSeen.Add(1)
					} else {
						unmeasuredSeen.Add(1)
					}
					if _, _, _, size := l.Measure(markdown); size != wantSize {
						t.Errorf("concurrent Measure %+v want %+v", size, wantSize)
					}
					if since := l.Since(doc); since != wantSince {
						t.Errorf("concurrent Since %d want %d", since, wantSince)
					}
					if qs, ok := l.QuestionBlocks(); ok && !slices.Equal(qs, wantQuestions) {
						t.Errorf("concurrent QuestionBlocks %+v want %+v", qs, wantQuestions)
					}
					if _, err := l.ParseBlocks(markdown, []int{at}); err != nil {
						t.Errorf("concurrent ParseBlocks: %v", err)
					}
					_ = l.ReadsBack(doc, next, runs)
				case 3:
					got, _, gotLayout, ok, cause, _ := layout.AgentSplice(markdown, offsets, runs, blocksOf(next))
					if !ok || got != want {
						t.Errorf("concurrent AgentSplice ok=%v cause=%q differs", ok, cause)
						return
					}
					if gotLayout.BlocksMeasured() {
						splicedMeasured.Add(1)
					} else {
						splicedUnmeasured.Add(1)
					}
					sum, ok, _ := layout.SpliceSum(markdown, offsets, runs, blocksOf(next))
					if !ok || sum != sha256.Sum256([]byte(want)) {
						t.Errorf("concurrent SpliceSum differs")
					}
					mu.Lock()
					spliced = append(spliced, gotLayout)
					mu.Unlock()
				}
			}
		})
	}
	close(start)
	wg.Wait()
	t.Logf("spliced measured %d unmeasured %d", splicedMeasured.Load(), splicedUnmeasured.Load())
	measured := 0
	for _, s := range spliced {
		if s.BlocksMeasured() {
			measured++
		}
		if !sameLayout(t, s, wantLayout, want, next) {
			t.Errorf("a concurrently spliced layout (measured %v) differs from the whole render's", s.BlocksMeasured())
		}
	}
	t.Logf("splices %d (measured when spliced: %d); readers saw measured %d, unmeasured %d", len(spliced), measured, measuredSeen.Load(), unmeasuredSeen.Load())
}

// ---------- P3: whole render at the head against main's renderer (pmdocbase = a72ad9d9) ----------

// tdBase converts doc to the base package's tree through ProseMirror JSON. ok false where the head
// cannot write doc as JSON, or the round trip through the head's own decoder renders otherwise
// (the conversion would not be the same tree).
func tdBase(doc *Node) (*base.Node, bool) {
	raw, err := doc.JSON()
	if err != nil {
		return nil, false
	}
	again, err := FromJSON(raw)
	if err != nil {
		return nil, false
	}
	a, aerr := Render(doc)
	b, berr := Render(again)
	if a != b || (aerr == nil) != (berr == nil) {
		return nil, false
	}
	converted, err := base.FromJSON(raw)
	if err != nil {
		return nil, false
	}
	return converted, true
}

var tdCounts sync.Map

func tdCount(key string) {
	v, _ := tdCounts.LoadOrStore(key, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
}

func tdSeeds(f *testing.F) {
	paths, _ := filepath.Glob(filepath.Join("testdata", "corpus", "*.md"))
	for index, path := range paths {
		source, err := os.ReadFile(path)
		if err != nil || len(source) > 8<<10 {
			continue
		}
		f.Add(int64(index), string(source))
	}
	for _, s := range []string{
		"a\n\n- b\n\n* c\n\n1. d\n",
		"[^a]: note\n\ntext[^a]\n\n[^b]: other\n",
		"---\ntitle: x\n---\n\nbody\n",
		"| a | b |\n| - | - |\n| 1 | 2 |\n\nafter\n",
		"\ufeffhead\n\npara\n",
		"<div>\n\ntext\n\n</div>\n",
		"```\ncode\n\n\n```\n\npara\n",
		"- [ ] a\n- [x] b\n\n> quote\n> - item\n",
	} {
		f.Add(int64(len(s)), s)
	}
}

func tdMutated(doc *Node, rng *rand.Rand, edits int) *Node {
	out := cloneNode(doc)
	if len(out.Children) == 0 {
		return out
	}
	texts := insertionsFor(out)
	for range edits {
		block := out.Children[rng.IntN(len(out.Children))]
		mutate(block, mutationKinds[rng.IntN(len(mutationKinds))], rng, texts)
	}
	return out
}

func FuzzTDRenderMatchesMain(f *testing.F) {
	tdSeeds(f)
	f.Fuzz(func(t *testing.T, seed int64, markdown string) {
		if len(markdown) > 32<<10 {
			return
		}
		// Parse at the head and at main.
		headDoc, headErr := Parse(markdown)
		baseDoc, baseErr := base.Parse(markdown)
		if (headErr == nil) != (baseErr == nil) {
			t.Fatalf("Parse refusal differs: head %v, main %v, of %q", headErr, baseErr, markdown)
		}
		if headErr != nil {
			return
		}
		hj, herr := headDoc.JSON()
		bj, berr := baseDoc.JSON()
		if (herr == nil) != (berr == nil) || tdMinted.ReplaceAllString(string(hj), "*") != tdMinted.ReplaceAllString(string(bj), "*") {
			t.Fatalf("Parse trees differ for %q:\n head %s\n main %s", markdown, hj, bj)
		}
		tdCount("parse: compared")
		rng := rand.New(rand.NewPCG(uint64(seed), uint64(len(markdown))))
		for round := range 3 {
			doc := headDoc
			if round > 0 {
				doc = tdMutated(headDoc, rng, round)
			}
			converted, ok := tdBase(doc)
			if !ok {
				tdCount("render: no conversion")
				continue
			}
			got, gotErr := Render(doc)
			withLayout, _, _, layoutErr := RenderWithLayout(doc)
			want, wantErr := base.Render(converted)
			if (gotErr == nil) != (wantErr == nil) || (layoutErr == nil) != (wantErr == nil) {
				t.Fatalf("render refusal differs (round %d): head %v / %v, main %v, of %q", round, gotErr, layoutErr, wantErr, markdown)
			}
			if gotErr != nil {
				tdCount("render: refused by both")
				continue
			}
			if got != want || withLayout != want {
				i := 0
				for i < len(got) && i < len(want) && got[i] == want[i] {
					i++
				}
				t.Fatalf("RENDER DIFFERS from main (round %d) at byte %d:\n head   %q\n layout %q\n main   %q\n source %q", round, i, excerpt(got, i), excerpt(withLayout, i), excerpt(want, i), markdown)
			}
			tdCount("render: compared")
		}
	})
	tdLogCounts(f)
}

// ---------- P4: the room's splice (and the agent's) against main's room pipeline ----------

// tdStructuralEdit makes a change of 1-3 edits to doc's top-level blocks: change, delete, insert a
// copy (mutated or not) or move a block. It answers the new document and its runs.
func tdStructuralEdit(doc *Node, rng *rand.Rand) (*Node, []BlockRun) {
	n := len(doc.Children)
	texts := insertionsFor(doc)
	action := make([]int, n) // 0 keep, 1 change, 2 delete
	inserts := make([][]*Node, n+1)
	for range 1 + rng.IntN(3) {
		switch rng.IntN(6) {
		case 0, 1:
			action[rng.IntN(n)] = 1
		case 2:
			action[rng.IntN(n)] = 2
		case 3:
			at := rng.IntN(n + 1)
			inserts[at] = append(inserts[at], cloneNode(doc.Children[rng.IntN(n)]))
		case 4:
			i := rng.IntN(n)
			action[i] = 2
			j := rng.IntN(n + 1)
			inserts[j] = append(inserts[j], cloneNode(doc.Children[i]))
		case 5:
			at := rng.IntN(n + 1)
			c := cloneNode(doc.Children[rng.IntN(n)])
			mutate(c, mutationKinds[rng.IntN(len(mutationKinds))], rng, texts)
			inserts[at] = append(inserts[at], c)
		}
	}
	var children []*Node
	var runs []BlockRun
	for i := 0; i <= n; i++ {
		for _, b := range inserts[i] {
			children = append(children, b)
			runs = AppendBlockRun(runs, BlockInserted, 1)
		}
		if i == n {
			break
		}
		switch action[i] {
		case 0:
			children = append(children, doc.Children[i])
			runs = AppendBlockRun(runs, BlockKept, 1)
		case 1:
			c := cloneNode(doc.Children[i])
			mutate(c, mutationKinds[rng.IntN(len(mutationKinds))], rng, texts)
			children = append(children, c)
			runs = AppendBlockRun(runs, BlockChanged, 1)
		case 2:
			runs = AppendBlockRun(runs, BlockDeleted, 1)
		}
	}
	return &Node{Type: "doc", Attrs: doc.Attrs, Children: children}, runs
}

func tdBaseRuns(runs []BlockRun) []base.BlockRun {
	out := make([]base.BlockRun, len(runs))
	for i, r := range runs {
		out[i] = base.BlockRun{Edit: base.BlockEdit(r.Edit), Blocks: r.Blocks}
	}
	return out
}

func FuzzTDRoomSpliceMatchesMain(f *testing.F) {
	tdSeeds(f)
	f.Fuzz(func(t *testing.T, seed int64, markdown string) {
		if len(markdown) > 32<<10 {
			return
		}
		parsed, err := Parse(markdown)
		if err != nil {
			return
		}
		rng := rand.New(rand.NewPCG(uint64(seed), uint64(len(markdown))))
		doc := parsed
		if seed%3 == 1 {
			doc = tdMutated(parsed, rng, 1)
		}
		if len(doc.Children) < 2 {
			return
		}
		md0, offsets0, layout0, err := RenderWithLayout(doc)
		if err != nil {
			return
		}
		baseDoc, ok := tdBase(doc)
		if !ok {
			return
		}
		bmd0, boff0, blayout0, berr := base.RenderWithLayout(baseDoc)
		if berr != nil || bmd0 != md0 {
			t.Fatalf("whole render of the old document differs from main (%v)", berr)
		}
		for trial := range 4 {
			next, runs := tdStructuralEdit(doc, rng)
			baseNext, ok := tdBase(next)
			if !ok {
				tdCount("splice: no conversion")
				continue
			}
			wantMd, wantOffsets, wantLayout, wantErr := RenderWithLayout(next)
			// main's room: its splice where it answers, the whole render otherwise.
			mainMd, _, _, mainOK := blayout0.Splice(bmd0, boff0, tdBaseRuns(runs), func(i int) (*base.Node, error) {
				if i < 0 || i >= len(baseNext.Children) {
					return nil, base.ErrSchema
				}
				return baseNext.Children[i], nil
			})
			mainWhole, mainErr := base.Render(baseNext)
			if !mainOK {
				mainMd = mainWhole
			}
			if (wantErr == nil) != (mainErr == nil) {
				t.Fatalf("whole render refusal differs: head %v main %v", wantErr, mainErr)
			}
			// the head's room
			headRuns := runs
			if os.Getenv("TD_CONTROL") == "1" {
				// Control: tell the splice a changed block was kept; the comparison must catch it.
				headRuns = slices.Clone(runs)
				for i := range headRuns {
					if headRuns[i].Edit == BlockChanged {
						headRuns[i].Edit = BlockKept
						break
					}
				}
			}
			got, gotOffsets, gotLayout, ok := layout0.Splice(md0, offsets0, headRuns, blocksOf(next))
			kind := fmt.Sprintf("splice ok=%v main-splice=%v", ok, mainOK)
			tdCount(kind)
			if ok && wantErr != nil {
				t.Fatalf("trial %d: the head's room splice answered %v where the whole render refuses: %v (main's room: splice %v, whole %v)", trial, runs, wantErr, mainOK, mainErr)
			}
			if !ok {
				continue
			}
			if got != wantMd || got != mainMd {
				i := 0
				for i < len(got) && i < len(wantMd) && got[i] == wantMd[i] {
					i++
				}
				t.Fatalf("ROOM SPLICE DIFFERS trial %d runs %v (main spliced %v) at byte %d:\n splice %q\n whole  %q\n main   %q", trial, runs, mainOK, i, excerpt(got, i), excerpt(wantMd, i), excerpt(mainMd, i))
			}
			if !reflect.DeepEqual(gotOffsets, wantOffsets) {
				t.Fatalf("ROOM SPLICE OFFSETS differ trial %d runs %v", trial, runs)
			}
			if !sameLayout(t, gotLayout, wantLayout, wantMd, next) {
				t.Fatalf("ROOM SPLICE LAYOUT differs trial %d runs %v:\n got  %+v\n want %+v", trial, runs, *gotLayout, *wantLayout)
			}
		}
		// The agent's splice, measured: records carried and measured equal the whole render's.
		if err := layout0.MeasureBlocks(md0, blocksOf(doc)); err != nil {
			t.Fatalf("MeasureBlocks of the render's own tree: %v", err)
		}
		for trial := range 3 {
			next, runs := tdStructuralEdit(doc, rng)
			wantMd, _, wantLayout, wantErr := RenderWithLayout(next)
			got, _, gotLayout, ok, cause, _ := layout0.AgentSplice(md0, offsets0, runs, blocksOf(next))
			tdCount("agent ok=" + fmt.Sprint(ok) + " " + cause)
			if !ok {
				continue
			}
			if wantErr != nil {
				t.Fatalf("agent trial %d: splice answered where the whole render refuses: %v", trial, wantErr)
			}
			if got != wantMd {
				t.Fatalf("AGENT SPLICE DIFFERS trial %d runs %v", trial, runs)
			}
			if !gotLayout.BlocksMeasured() {
				t.Fatalf("agent trial %d: splice of a measured layout answered an unmeasured one", trial)
			}
			if !sameLayout(t, gotLayout, wantLayout, wantMd, next) {
				g, w := *gotLayout.recorded(), *func() *blockRecords { measureLayout(t, wantMd, wantLayout, next); return wantLayout.recorded() }()
				t.Fatalf("AGENT SPLICE RECORDS differ trial %d runs %v:\n got  %+v\n want %+v", trial, runs, g, w)
			}
			sum, sok, _ := layout0.SpliceSum(md0, offsets0, runs, blocksOf(next))
			if !sok || sum != sha256.Sum256([]byte(wantMd)) {
				t.Fatalf("SpliceSum differs trial %d", trial)
			}
		}
	})
	tdLogCounts(f)
}

// ---------- P5: measured records against the whole-document answers on fuzzed documents ----------

func FuzzTDMeasuredRecordsMatchWhole(f *testing.F) {
	tdSeeds(f)
	f.Fuzz(func(t *testing.T, seed int64, markdown string) {
		if len(markdown) > 32<<10 {
			return
		}
		parsed, err := Parse(markdown)
		if err != nil {
			return
		}
		rng := rand.New(rand.NewPCG(uint64(seed), uint64(len(markdown))))
		doc := parsed
		if seed%2 == 1 {
			doc = tdMutated(parsed, rng, 2)
		}
		md, _, layout, err := RenderWithLayout(doc)
		if err != nil {
			return
		}
		var measureErr error
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("MeasureBlocks PANICKED on %q: %v", md, r)
				}
			}()
			read := blocksOf(doc)
			if os.Getenv("TD_CONTROL") == "1" && len(doc.Children) > 1 {
				// Control: a reader shifted by one block; the comparisons must catch it.
				read = func(i int) (*Node, error) { return doc.Children[(i+1)%len(doc.Children)], nil }
			}
			measureErr = layout.MeasureBlocks(md, read)
		}()
		if measureErr != nil {
			if errors.Is(measureErr, ErrSchema) && len(doc.Children) == 0 {
				return
			}
			t.Fatalf("MeasureBlocks of the render's own tree: %v", measureErr)
		}
		if tasks, ok := layout.TasksRecorded(); !ok || tasks != CountTasks(doc) {
			t.Fatalf("TasksRecorded %+v %v, CountTasks %+v", tasks, ok, CountTasks(doc))
		}
		if since := layout.Since(doc); since != DocumentSince(doc) {
			t.Fatalf("Since %d, DocumentSince %d", since, DocumentSince(doc))
		}
		if qs, ok := layout.QuestionBlocks(); !ok || !slices.Equal(qs, QuestionBlocks(md)) {
			t.Fatalf("QuestionBlocks %+v %v, whole %+v", qs, ok, QuestionBlocks(md))
		}
		w1, n1, p1, s1 := layout.Measure(md)
		w2, n2, p2, s2 := measureMarkdown(md)
		if s1 != s2 || w1 != w2 || n1 != n2 || p1 != p2 {
			t.Fatalf("Measure (%d %d %d %+v), whole (%d %d %d %+v) of %q", w1, n1, p1, s1, w2, n2, p2, s2, md)
		}
		_, wholeErr := ParseRendering(md)
		knownShape := strings.Trim(md, "\n") == ""
		for index := range layout.ends {
			bytes := md[layout.start(index):layout.ends[index]]
			if bytes != "" && strings.Trim(bytes, "\n \t") == "" {
				knownShape = true
			}
		}
		if knownShape {
			// Reported shapes (empty paragraphs only, a block of line feeds): compared, no longer skipped.
			tdCount("records: known shape compared")
		}
		for index := range layout.ends {
			parsedBlocks, err := layout.ParseBlocks(md, []int{index})
			if wholeErr != nil {
				if !sameRefusal(err, wholeErr) {
					t.Fatalf("ParseBlocks of block %d answers %v where the whole parse refuses %v", index, err, wholeErr)
				}
				continue
			}
			if err != nil {
				t.Fatalf("ParseBlocks of block %d refuses %v where the whole parse reads", index, err)
			}
			wantNodes, groupErr := wholeParseTouchedBlocks(md, layout, []int{index})
			if groupErr != nil {
				t.Fatalf("whole parse grouped by block refuses %v", groupErr)
			}
			if !document(parsedBlocks...).Equal(document(wantNodes...)) {
				t.Fatalf("ParseBlocks of block %d differs from the whole parse of %q", index, md)
			}
		}
		// Per block: the records of block i describe doc's block i, not a neighbour.
		if len(layout.ends) == len(doc.Children) {
			records := layout.recorded()
			for i, block := range doc.Children {
				progress := CountTasks(block)
				if int(records.blocks[i].tasks) != progress.Total || int(records.blocks[i].checked) != progress.Done {
					t.Fatalf("block %d records tasks %d/%d; the block holds %+v", i, records.blocks[i].checked, records.blocks[i].tasks, progress)
				}
				if int(records.since[i]) != DocumentSince(block) {
					t.Fatalf("block %d records since %d; the block needs %d", i, records.since[i], DocumentSince(block))
				}
			}
		}
		tdCount("records: compared")
	})
	tdLogCounts(f)
}

var tdMinted = regexp.MustCompile(`"blockId":"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"`)

func tdLogCounts(f *testing.F) {
	tdCounts.Range(func(k, v any) bool {
		f.Logf("%s: %d", k, v.(*atomic.Int64).Load())
		return true
	})
}

// ---------- P6: what a room's layout retains beside main's ----------

func tdRetained(build func() any) uint64 {
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m2)
	held := build()
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m1)
	runtime.KeepAlive(held)
	if m1.HeapAlloc < m2.HeapAlloc {
		return 0
	}
	return m1.HeapAlloc - m2.HeapAlloc
}

func TestTDLayoutRetainsMarkedBlockTrees(t *testing.T) {
	for _, shape := range []struct{ name, para string }{
		{"plain prose", "Paragraph %d holds plain words and nothing else, long enough to weigh a little in the tree."},
		{"inline html", "Paragraph %d holds <span>inline html</span> and plain words, long enough to weigh in the tree."},
		{"multi-line code span", "Paragraph %d holds `a code span\nacross a line` and plain words, long enough to weigh in the tree."},
		{"task forms", "Section %d.\n\n- [ ] A task with a form <!-- -->\n- [x] another task with a form <!-- -->"},
	} {
		var src strings.Builder
		for i := range 3000 {
			if strings.Contains(shape.para, "<!--") && i >= 1500 {
				break
			}
			fmt.Fprintf(&src, shape.para+"\n\n", i)
		}
		markdown := src.String()
		head := tdRetained(func() any {
			doc, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			_, _, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			return layout
		})
		mainBytes := tdRetained(func() any {
			doc, err := base.Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			_, _, layout, err := base.RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			return layout
		})
		tree := tdRetained(func() any {
			doc, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			return doc
		})
		doc, _ := Parse(markdown)
		_, _, layout, _ := RenderWithLayout(doc)
		t.Logf("%s: markdown %d B; tree alone %d B; layout retains head %d B (marked blocks %d of %d, incremental %v), main %d B",
			shape.name, len(markdown), tree, head, len(layout.marked), len(layout.ends), layout.incremental, mainBytes)
	}
}

// The fuzz failure 26064aa2ca56b9f5: a document of two empty paragraphs, rendered "\n\n\n".
func TestTDParseBlocksOfEmptyParagraphs(t *testing.T) {
	for _, doc := range []*Node{
		document(paragraphOf(), paragraphOf(), paragraphOf(textOf("c"))),
		document(paragraphOf(textOf("a")), paragraphOf(), paragraphOf(), paragraphOf(textOf("c"))),
		document(paragraphOf(), paragraphOf()),
		document(paragraphOf(), paragraphOf(), paragraphOf()),
		document(paragraphOf(textOf("a")), paragraphOf(), paragraphOf(textOf("b"))),
		document(paragraphOf(), paragraphOf(textOf("b"))),
	} {
		md, _, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := layout.MeasureBlocks(md, blocksOf(doc)); err != nil {
			t.Fatal(err)
		}
		whole, wholeErr := ParseRendering(md)
		t.Logf("doc %d blocks; markdown %q; ends %v; flags %v; incremental %v; measuredBlocks %v; whole parse %d blocks (%v)",
			len(doc.Children), md, layout.ends, layout.flags, layout.incremental, layout.measuredBlocks, len(whole.Children), wholeErr)
		for index := range layout.ends {
			got, gotErr := layout.ParseBlocks(md, []int{index})
			want, wantErr := wholeParseTouchedBlocks(md, layout, []int{index})
			equal := document(got...).Equal(document(want...))
			t.Logf("  block %d: ParseBlocks %d nodes %v (%v); whole grouped %d nodes %v (%v); equal %v", index, len(got), got, gotErr, len(want), want, wantErr, equal)
		}
		// What an agent edit reads: the read-back of a write that changes block 1 only.
		next := replaceBlocks(doc, map[int]*Node{1: paragraphOf(textOf("x"))})
		runs := changedRuns(len(doc.Children), []int{1})
		t.Logf("  ReadsBack(change block 1) = %v; ReadsBackFromBlocks = %v", layout.ReadsBack(doc, next, runs), func() string {
			r, d := layout.ReadsBackFromBlocks(doc, next, runs)
			return fmt.Sprintf("%v decided %v", r, d)
		}())
	}
}

func TestTDReproduceRecordsFuzzCfc34b(t *testing.T) {
	markdown := "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000\n# 00000000000000000000000000000000000000000000\n0000"
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(uint64(193), uint64(len(markdown))))
	doc := tdMutated(parsed, rng, 2)
	raw, _ := doc.JSON()
	md, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(md, blocksOf(doc)); err != nil {
		t.Fatal(err)
	}
	whole, wholeErr := ParseRendering(md)
	wj, _ := whole.JSON()
	t.Logf("tree %s\nmarkdown %q ends %v flags %v measuredBlocks %v\nwhole %s (%v)", tdMinted.ReplaceAllString(string(raw), "*"), md, layout.ends, layout.flags, layout.measuredBlocks, tdMinted.ReplaceAllString(string(wj), "*"), wholeErr)
	for index := range layout.ends {
		got, _ := layout.ParseBlocks(md, []int{index})
		want, _ := wholeParseTouchedBlocks(md, layout, []int{index})
		gj, _ := document(got...).JSON()
		wj, _ := document(want...).JSON()
		t.Logf("block %d bytes %q\n ParseBlocks %s\n whole       %s", index, md[layout.start(index):layout.ends[index]], tdMinted.ReplaceAllString(string(gj), "*"), tdMinted.ReplaceAllString(string(wj), "*"))
	}
	// main's whole render of the same tree, for the record
	if converted, ok := tdBase(doc); ok {
		mainMd, mainErr := base.Render(converted)
		t.Logf("main renders %q (%v)", mainMd, mainErr)
	}
	// The read-back verdicts of a write that changes block 2, from the blocks and whole.
	next := replaceBlocks(doc, map[int]*Node{2: paragraphOf(textOf("1111"))})
	runs := changedRuns(len(doc.Children), []int{2})
	_, wholeReadErr := ReadBack(next)
	t.Logf("ReadsBack from blocks %v; whole ReadBack err %v; RefuseMisreadWrite from blocks %v; whole %v",
		layout.ReadsBack(doc, next, runs), wholeReadErr, layout.RefuseMisreadWrite(doc, next, runs), RefuseMisreadWrite(doc, next))
	// The same for the all-empty document.
	empty := document(paragraphOf(), paragraphOf())
	emd, _, el, _ := RenderWithLayout(empty)
	_ = el.MeasureBlocks(emd, blocksOf(empty))
	enext := replaceBlocks(empty, map[int]*Node{1: paragraphOf(textOf("x"))})
	eruns := changedRuns(2, []int{1})
	_, ewhole := ReadBack(enext)
	t.Logf("all-empty: ReadsBack from blocks %v; whole ReadBack err %v; RefuseMisreadWrite from blocks %v; whole %v",
		el.ReadsBack(empty, enext, eruns), ewhole, el.RefuseMisreadWrite(empty, enext, eruns), RefuseMisreadWrite(empty, enext))
}
