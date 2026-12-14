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

// exceptionWorkTree is an image whose alt holds backtick runs of every length 1 to m, each before
// an x, then a span of two spaces, spans code spans of one letter that alternate strong, and a span
// of m+3 backticks.
func exceptionWorkTree(spans, m int) *Node {
	var alt strings.Builder
	for length := 1; length <= m; length++ {
		alt.WriteString(strings.Repeat("`", length) + "x")
	}
	children := []*Node{{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("/i.png"), Alt: Some(alt.String())}}}}
	children = append(children, codeSpanWorkTree(spans+2, m+3, true, true).Children[0].Children...)
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	sortNodeMarks(doc)
	return doc
}

// linkWorkTree is one link over texts that alternate strong, each holding a `[`, and a strong text
// that closes beside U+0085, so the run reads back under no reader and is written in every spelling,
// one of which opens the link again at each text.
func linkWorkTree(texts int) *Node {
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test/a")}}}
	var children []*Node
	for i := range texts {
		marks := []Mark{link}
		if i%2 == 0 {
			marks = append(marks, Mark{Type: "strong"})
		}
		children = append(children, &Node{Type: "text", Text: "w" + strings.Repeat("x", 40) + "[", Marks: marks})
	}
	children = append(children, &Node{Type: "text", Text: " tail \u0085", Marks: []Mark{{Type: "strong"}}}, &Node{Type: "text", Text: "after"})
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	sortNodeMarks(doc)
	return doc
}

// Each measurement runs alone in a fresh test process, so another test's allocations cannot move
// it. The byte bound includes the whole render and its spelling search, including segment groups
// and read-backs, not just fence computation. The code-span shapes are held to 192 bytes allocated
// per byte of input text plus 64 bytes per span, with 4 MiB for fixed work, and CPU time to one
// microsecond per byte and one second for fixed work; R3's exception has 128 bytes and one
// microsecond more for each span times each length its alt holds. The link, written in every spelling, is held
// to 1 KiB and two microseconds per byte of its text. Wall time is reported, not used as the clock
// of work: a scheduler can leave the child off a core without the renderer doing anything.
func TestRenderBuiltTreeCost(t *testing.T) {
	if child := os.Getenv(builtTreeCostChild); child != "" {
		runtime.GOMAXPROCS(1)
		var tree *Node
		var want error
		var allocationBound uint64
		var cpuBound time.Duration
		var shortest int
		switch child {
		case "quoted":
			perLine := 2*maxNesting + 2
			tree = quotedCode(30 * MaxDocumentBytes / perLine)
			want = ErrRenderTooLarge
			// The render stops past MaxDocumentBytes, so geometric buffer growth takes less than
			// four times that in all. One more leaves room for the tree copy, code text and the
			// renderer's state.
			allocationBound = 5 * MaxDocumentBytes
			cpuBound = 2 * time.Second
		case "500", "2000":
			spans, _ := strconv.Atoi(child)
			tree = codeSpanWorkTree(spans+1, 700_000, false, false)
			input := 700_000 + spans
			allocationBound = uint64(192*input+64*spans) + 4<<20
			cpuBound = time.Second + time.Duration(input)*time.Microsecond
			shortest = 700_000
		case "spans":
			// N code spans after a span of spaces, before one of B = 100·N backticks. The floor is
			// that last span alone, fenced by one backtick and padded by a space on each side: no
			// code span holding B backticks and nothing else is written in fewer bytes.
			tree = codeSpanWorkTree(2050, 204_800, true, true)
			input := 204_800 + 2049 + 2
			allocationBound = uint64(192*input+64*2050) + 4<<20
			cpuBound = time.Second + time.Duration(input)*time.Microsecond
			shortest = 204_800 + 4
		case "exception":
			// The trial sizes each span's fences past the alt's m lengths.
			const spans, m = 1024, 267
			tree = exceptionWorkTree(spans, m)
			input := m*(m+1)/2 + m + spans + m + 3
			allocationBound = uint64(192*input+64*spans+128*spans*m) + 4<<20
			cpuBound = time.Second + time.Duration(input+spans*m)*time.Microsecond
		case "links":
			tree = linkWorkTree(2000)
			input := 2000*42 + len(" tail \u0085after")
			allocationBound = uint64(1024*input) + 4<<20
			cpuBound = time.Second + time.Duration(2*input)*time.Microsecond
			shortest = 2000 * 42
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
		t.Logf("%s: CPU %v, elapsed %v, allocated %d bytes (%.2f times the document bound), output %d bytes", child, cpu, elapsed, allocated, float64(allocated)/MaxDocumentBytes, len(markdown))
		if !errors.Is(err, want) {
			t.Errorf("render error = %v, want %v", err, want)
		}
		if want == nil && (len(markdown) < shortest || len(markdown) > MaxDocumentBytes) {
			t.Errorf("output = %d bytes, want %d through %d", len(markdown), shortest, MaxDocumentBytes)
		}
		if allocated > allocationBound {
			t.Errorf("allocated %d bytes, linear bound %d", allocated, allocationBound)
		}
		if cpu > cpuBound {
			t.Errorf("CPU time %v, linear bound %v", cpu, cpuBound)
		}
		return
	}
	for _, child := range []string{"quoted", "500", "2000", "spans", "exception", "links"} {
		t.Run(child, func(t *testing.T) {
			out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestRenderBuiltTreeCost$", builtTreeCostChild+"="+child, "GOMAXPROCS=1")
			if err != nil {
				t.Fatalf("isolated %s render: %v\n%s%s", child, err, out, stderr)
			}
			t.Log(out)
		})
	}
}
