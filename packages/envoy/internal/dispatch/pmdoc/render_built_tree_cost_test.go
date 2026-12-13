package pmdoc

import (
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const builtTreeCostChild = "PMDOC_BUILT_TREE_COST_CHILD"

func codeSpanWorkTree(spans, tail int, backticks, leadingSpaces bool) *Node {
	code := func(text string, strong bool) *Node {
		marks := []Mark{{Type: "inlineCode"}}
		if strong {
			marks = append(marks, Mark{Type: "strong"})
		}
		return &Node{Type: "text", Text: text, Marks: marks}
	}
	var children []*Node
	if leadingSpaces {
		children = append(children, code("  ", false))
	}
	for i := range spans - 1 - len(children) {
		children = append(children, code("a", i%2 == 0))
	}
	last := "x"
	if backticks {
		last = "`"
	}
	children = append(children, code(strings.Repeat(last, tail), false))
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	sortNodeMarks(doc)
	return doc
}

// Each measurement runs alone in a fresh test process, so another test's allocations cannot move
// it. The byte bound includes the whole render and its spelling search, including segment groups
// and read-backs, not just fence computation. The code-span shapes are held to 192 bytes allocated
// per byte of input text plus 64 bytes per span, with 4 MiB for fixed work. CPU time is held to one
// microsecond per byte and one second for fixed work. Wall time is reported, not used as the clock
// of work: a scheduler can leave the child off a core without the renderer doing anything.
func TestRenderBuiltTreeCost(t *testing.T) {
	if child := os.Getenv(builtTreeCostChild); child != "" {
		runtime.GOMAXPROCS(1)
		var tree *Node
		var want error
		var allocationBound uint64
		var cpuBound time.Duration
		switch child {
		case "quoted":
			perLine := 2*maxNesting + 2
			tree = quotedCode(30 * MaxDocumentBytes / perLine)
			want = ErrRenderTooLarge
			// Geometric buffer growth takes less than four times the ceiling in all. One
			// ceiling more leaves room for the tree copy, code text and the renderer's state.
			allocationBound = 5 * builtTreeCeiling
			cpuBound = 2 * time.Second
		case "500", "2000":
			spans, _ := strconv.Atoi(child)
			tree = codeSpanWorkTree(spans+1, 700_000, false, false)
			input := 700_000 + spans
			allocationBound = uint64(192*input+64*spans) + 4<<20
			cpuBound = time.Second + time.Duration(input)*time.Microsecond
		default:
			t.Fatalf("unknown cost child %q", child)
		}
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		var markdown string
		var err error
		cpu := cputest.OnThread(func() { markdown, err = RenderBuiltTree(tree) })
		elapsed := time.Since(start)
		runtime.ReadMemStats(&after)
		allocated := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: CPU %v, elapsed %v, allocated %d bytes (%.2f times construction ceiling), output %d bytes", child, cpu, elapsed, allocated, float64(allocated)/builtTreeCeiling, len(markdown))
		if !errors.Is(err, want) {
			t.Errorf("render error = %v, want %v", err, want)
		}
		if want == nil && (len(markdown) < 700_000 || len(markdown) > MaxDocumentBytes) {
			t.Errorf("code span output = %d bytes, want 700000 through %d", len(markdown), MaxDocumentBytes)
		}
		if allocated > allocationBound {
			t.Errorf("allocated %d bytes, linear bound %d", allocated, allocationBound)
		}
		if cpu > cpuBound {
			t.Errorf("CPU time %v, linear bound %v", cpu, cpuBound)
		}
		return
	}
	for _, child := range []string{"quoted", "500", "2000"} {
		t.Run(child, func(t *testing.T) {
			out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestRenderBuiltTreeCost$", builtTreeCostChild+"="+child, "GOMAXPROCS=1")
			if err != nil {
				t.Fatalf("isolated %s render: %v\n%s%s", child, err, out, stderr)
			}
			t.Log(out)
		})
	}
}
