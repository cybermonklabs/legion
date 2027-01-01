//go:build testhooks

package docs

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type workShape struct {
	name     string
	markdown string
	find     func(at int) string
	holds    string
}

const workRows = 1180

func workWords(at, cell, bytes int) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Text %d of part %d says **what** it says, with `code%d` and [a link](https://example.com/%d).", cell, at, at, at)
	for word := 0; out.Len() < bytes; word++ {
		fmt.Fprintf(&out, " Word %d is plain.", word)
	}
	return out.String()
}

func workProse(sections int) string {
	var out strings.Builder
	for section := range sections {
		fmt.Fprintf(&out, "## Section %d\n\n%s\n\n", section, workWords(section, 90, 600))
	}
	return out.String()
}

func workShapes() []workShape {
	var table, container, list, prose strings.Builder
	table.WriteString("| Key | State | Code | What it says | Owner | Why |\n| --- | --- | --- | --- | --- | --- |\n")
	container.WriteString("::::plan_task{#big}\n")
	for row := range workRows {
		fmt.Fprintf(&table, "| key %d | open | `c%d` | %s | owner %d | %s |\n", row, row, workWords(row, 3, 300), row, workWords(row, 5, 300))
		fmt.Fprintf(&container, "%s\n\n", workWords(row, 3, 650))
		fmt.Fprintf(&list, "- %s\n", workWords(row, 3, 650))
		fmt.Fprintf(&prose, "%s\n\n", workWords(row, 3, 650))
	}
	container.WriteString("::::\n")
	find := func(at int) string { return fmt.Sprintf("Text 3 of part %d says", at) }
	rest := workProse(400)
	return []workShape{
		{"table", rest + table.String() + "\n## End\n", find, "table"},
		{"container", rest + container.String() + "\n## End\n", find, "plan_task"},
		{"list", rest + list.String() + "\n## End\n", find, "bullet_list"},
		{"prose", rest + prose.String() + "\n## End\n", find, "paragraph"},
	}
}

func (s workShape) tree(t *testing.T, marked bool) *pmdoc.Node {
	t.Helper()
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(s.markdown, func() string { minted++; return fmt.Sprintf("b%d", minted) })
	if err != nil {
		t.Fatal(err)
	}
	nodes, largest, ids, done := 0, 0, 0, false
	for _, block := range tree.Children {
		own := 0
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			own++
			if node.ID() != "" {
				ids++
			}
			if marked && !done && node.Type == "text" && strings.HasPrefix(node.Text, "Text 3 of part 600 says") {
				done = true
				attrs := pmdoc.RecordMarkAttrs{ID: pmdoc.Some("m1"), By: pmdoc.Some("user:alice")}
				node.Marks = append(node.Marks, pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: attrs}})
			}
			return true
		})
		nodes += own
		largest = max(largest, own)
	}
	fmt.Printf("SHAPE %s marked=%t bytes=%d top_blocks=%d nodes=%d largest_block=%d ids=%d\n", s.name, done, len(s.markdown), len(tree.Children), nodes+1, largest, ids)
	return tree
}

func (s workShape) ops(count int) []model.EditOp {
	ops := make([]model.EditOp, count)
	for index := range ops {
		at := 7 + index*(workRows-20)/max(count, 1)
		if at == 600 {
			at++
		}
		ops[index] = model.EditOp{Op: "replace", Find: s.find(at), With: fmt.Sprintf("Text 3 of part %d now *says*", at)}
	}
	return ops
}

type workCall func(name string, index int, do func())

func workLoop(t *testing.T, tree *pmdoc.Node, ops []model.EditOp, call workCall) {
	t.Helper()
	current := newBatchTree(tree)
	budget, backs, kept := pmdoc.NewWriteBudget(), blockReadBacks{}, &pmdoc.WrittenReadBack{}
	fail := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	var texts *pmdoc.BlockTexts
	var splits pmdoc.MarkSplits
	call("before the loop: validated", -1, func() { _, err := current.validated("FindQuote"); fail(err) })
	call("before the loop: NewBlockTexts", -1, func() { texts = pmdoc.NewBlockTexts(tree) })
	call("before the loop: MarkSplits.Of", -1, func() { splits.Of(tree) })
	for index, op := range ops {
		call("1 validated", index, func() { _, err := current.validated("FindQuote"); fail(err) })
		call("2 finder", index, func() { _, err := current.finder(); fail(err) })
		var next *pmdoc.Node
		call("6 applyOperation", index, func() {
			var err error
			next, err = applyOperation(current, op, budget, backs, kept)
			fail(err)
		})
		call("3 next.Equal", index, func() {
			if next.Equal(current.node) {
				t.Fatalf("operation %d changed nothing", index)
			}
		})
		call("5 BlockTexts.Next", index, func() { texts.Next(next) })
		call("4 MarkSplits.Of", index, func() { splits.Of(next) })
		current = current.next(next, nil)
	}
}

func workMedian(values []float64) float64 {
	slices.Sort(values)
	return values[len(values)/2]
}

func TestScratchManyChangesWork(t *testing.T) {
	out := os.Getenv("WORK_OUT")
	if out == "" {
		t.Skip("WORK_OUT names no directory")
	}
	commit := os.Getenv("WORK_COMMIT")
	for _, shape := range workShapes() {
		for _, marked := range []bool{false, true} {
			tree := shape.tree(t, marked)
			count := func(ops []model.EditOp) int {
				read := 0
				stop := pmdoc.CountTreeWorkForTest(func(nodes int) { read += nodes })
				defer stop()
				if _, err := applyOperations(tree, ops); err != nil {
					t.Fatal(err)
				}
				return read
			}
			counts := map[int]int{}
			for _, changes := range []int{1, 2, 10, 40, 85} {
				counts[changes] = count(shape.ops(changes))
			}
			fmt.Printf("NODES %s %s marked=%t 1=%d 2=%d 10=%d 40=%d 85=%d each=%d\n", commit, shape.name, marked,
				counts[1], counts[2], counts[10], counts[40], counts[85], (counts[85]-counts[2])/83)
			if !marked {
				var elapsed []float64
				for _, changes := range []int{1, 2, 10, 40, 85} {
					var times []float64
					for range 7 {
						ops := shape.ops(changes)
						runtime.GC()
						start := time.Now()
						if _, err := applyOperations(tree, ops); err != nil {
							t.Fatal(err)
						}
						times = append(times, time.Since(start).Seconds()*1000)
					}
					elapsed = append(elapsed, workMedian(times))
				}
				fmt.Printf("TIME %s %s 1=%.1f 2=%.1f 10=%.1f 40=%.1f 85=%.1f each=%.2f ms\n", commit, shape.name,
					elapsed[0], elapsed[1], elapsed[2], elapsed[3], elapsed[4], (elapsed[4]-elapsed[1])/83)
			}
		}
		workByCall(t, commit, out, shape)
	}
}

func workByCall(t *testing.T, commit, out string, shape workShape) {
	t.Helper()
	tree := shape.tree(t, true)
	const changes = 41
	ops := shape.ops(changes)
	nodes := map[string]int{}
	workLoop(t, tree, ops, func(name string, index int, do func()) {
		stop := pmdoc.CountTreeWorkForTest(func(read int) {
			if index != 0 {
				nodes[name] += read
			}
		})
		defer stop()
		do()
	})
	times, allocated := map[string][]float64{}, map[string][]float64{}
	sample := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	heap := func() float64 { metrics.Read(sample); return float64(sample[0].Value.Uint64()) }
	previous := debug.SetGCPercent(400)
	for range 3 {
		workLoop(t, tree, ops, func(name string, index int, do func()) {
			before := heap()
			start := time.Now()
			do()
			took := time.Since(start)
			if index != 0 {
				times[name] = append(times[name], took.Seconds()*1000)
				allocated[name] = append(allocated[name], (heap()-before)/1e6)
			}
		})
	}
	debug.SetGCPercent(previous)
	for _, name := range slices.Sorted(maps.Keys(nodes)) {
		each := nodes[name]
		if !strings.HasPrefix(name, "before") {
			each /= changes - 1
		}
		fmt.Printf("CALL %s %s %-32s nodes=%d ms=%.3f MB=%.2f\n", commit, shape.name, strings.ReplaceAll(name, " ", "_"), each, workMedian(times[name]), workMedian(allocated[name]))
	}
	chains := map[[40]uintptr]int{}
	few := shape.ops(5)
	workLoop(t, tree, few, func(_ string, index int, do func()) {
		if index < 1 {
			do()
			return
		}
		stop := pmdoc.CountTreeWorkForTest(func(read int) {
			var at [40]uintptr
			runtime.Callers(3, at[:])
			chains[at] += read
		})
		defer stop()
		do()
	})
	named := map[string]int{}
	for at, read := range chains {
		frames := runtime.CallersFrames(at[:])
		var path []string
		for {
			frame, more := frames.Next()
			name := frame.Function[strings.LastIndex(frame.Function, "/")+1:]
			if strings.Contains(name, "workLoop") || strings.Contains(name, "workByCall") || name == "" {
				break
			}
			if !strings.Contains(name, ".func") && name != "pmdoc.countTreeWork" && (len(path) == 0 || path[len(path)-1] != name) && !slices.Contains(path, name) {
				path = append(path, name)
			}
			if !more {
				break
			}
		}
		slices.Reverse(path)
		named[strings.Join(path, " > ")] += read
	}
	paths := slices.SortedFunc(maps.Keys(named), func(a, b string) int { return cmp.Compare(named[b], named[a]) })
	for _, path := range paths[:min(len(paths), 45)] {
		fmt.Printf("CHAIN %s %s %d %s\n", commit, shape.name, named[path]/4, path)
	}
	file, err := os.Create(fmt.Sprintf("%s/cpu-%s-%s.pb.gz", out, commit, shape.name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	runtime.GC()
	if err := pprof.StartCPUProfile(file); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		workLoop(t, tree, shape.ops(85), func(_ string, _ int, do func()) { do() })
	}
	pprof.StopCPUProfile()
}
