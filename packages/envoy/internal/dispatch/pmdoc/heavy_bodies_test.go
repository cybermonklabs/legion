package pmdoc

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/heavybodies"
)

// These rows cover eleven bodies with long runs of list items, brackets or other Markdown
// markers, deep lists, and lazy continuations. Two bodies exercise footnote resolution and
// parsing bangs before carets. Six bodies share bytes with the browser suite, as
// shared-bodies.json records. The API checks the write verdicts on the same Go fixtures.
//
// Each leaf holds an operation's thread CPU time through the engine's adapter, as the caller
// pays it (runEngineCostRow): from the leaf's recorded sizes, doubled to the most a document may
// hold, each size may cost at most engineCostGrowth times the CPU time of a quarter of it.

// TestHeavyBodiesAtTheBlockCapAreStoredOrRefusedWithinTheirStepsAndBytesPerCharacter holds the
// write's parse from the cap on, the refused parses, and the rendering reads, each to its verdict
// at every size: stored, or refused in the shape's own words.
func TestHeavyBodiesAtTheBlockCapAreStoredOrRefusedWithinTheirStepsAndBytesPerCharacter(t *testing.T) {
	if heavybodies.MaxNesting != maxNesting {
		t.Fatalf("heavybodies.MaxNesting = %d, want pmdoc's maxNesting %d", heavybodies.MaxNesting, maxNesting)
	}
	for _, shape := range heavybodies.Shapes() {
		if characters := len(shape.Grow()); characters > heavybodies.BlockCap {
			t.Errorf("%s is %d characters, past the %d one block may hold", shape.Name, characters, heavybodies.BlockCap)
		}
	}
	runEngineCostRow(t)
}

// TestHeavyBodiesAtTheBlockCapParseInWorkProportionalToTheirLength holds the write's parse of
// each stored body, from an eighth of its full size.
func TestHeavyBodiesAtTheBlockCapParseInWorkProportionalToTheirLength(t *testing.T) {
	runEngineCostRow(t)
}

// TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength holds the parse,
// update and encode that precede a durable API write. Whole write also holds the read-back that
// detects a mismatch (documentMisread). It removes the element limit so that the footnote body
// can complete the write above the cap.
func TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength(t *testing.T) {
	runEngineCostRow(t)
}

// growthStep is the usual ratio of the full builder size to the small one.
const growthStep = 8

// linearSlack lets counts grow up to three times faster than the input. At an eightfold step a
// quadratic count grows 64 times, past the 24 times allowed for linear work.
const linearSlack = 3

// checkLength is the usual ratio between the sizes of a read or whole write: with a divisor of
// eight, the pair is Grown/8 and Grown.
const checkLength = 8

func checkLengthOf(shape heavybodies.Shape) int {
	if shape.ID == "footnote-references-then-definitions" {
		return footnoteCheckLength
	}
	return checkLength
}

// footnoteCheckLength gives the footnote body a longer step: its read reaches four times the cap.
const footnoteCheckLength = 32

// heavyBodyCapShapes holds all the stored and refused bodies from the cap and in a rendering
// read. A separate growth leaf holds each refused parse from an eighth of its full size.
func heavyBodyCapShapes() []countedShape {
	var leaves []countedShape
	for _, shape := range heavybodies.Shapes() {
		leaves = append(leaves, heavyBodyLeaf(shape, "parse at the cap"), heavyBodyLeaf(shape, "read"))
		if shape.Refusal != "" {
			leaves = append(leaves, heavyBodyLeaf(shape, "parse growth"))
		}
	}
	return leaves
}

// heavyBodyParseShapes holds the write's parse of each stored body.
func heavyBodyParseShapes() []countedShape {
	var leaves []countedShape
	for _, shape := range heavybodies.Shapes() {
		if shape.Refusal == "" {
			leaves = append(leaves, heavyBodyLeaf(shape, "parse"))
		}
	}
	return leaves
}

// heavyBodyWriteShapes holds the write steps of each stored body.
func heavyBodyWriteShapes() []countedShape {
	var leaves []countedShape
	for _, shape := range heavybodies.Shapes() {
		if shape.Refusal == "" {
			leaves = append(leaves, heavyBodyLeaf(shape, "write"), heavyBodyLeaf(shape, "whole write"))
		}
	}
	return leaves
}

// The parse at the cap holds the full builder size exactly because the cap is the claim. The plain
// list, the bracket run and the typed fence's bracket run start at Grown divided by cap, halving
// down from Grown: their parse is refused for its elements at twice or four times the cap, so a
// series from the cap would hold no size four times another for the verdict to judge
// (engineCostSeries). The bracket run starts parse and write at the full builder size too. Read and
// whole write start at Grown divided by the operation's divisor; parse and write at an eighth of
// Grown divided by theirs.
var heavyBodySizeDivisors = map[string]struct {
	cap, parse, write, read, wholeWrite int
}{
	"plain-list":                           {cap: 4, parse: 1, write: 4, read: 8, wholeWrite: 8},
	"lazy-quote":                           {parse: 2, write: 2, read: 8, wholeWrite: 8},
	"lazy-list-item":                       {parse: 2, write: 2, read: 8, wholeWrite: 8},
	"bracket-run":                          {cap: 2, parse: 1, write: 1, read: 8, wholeWrite: 8},
	"nested-49-items-then-blank-lines":     {parse: 4, write: 4, read: 8, wholeWrite: 8},
	"markers-49-then-blank-lines":          {parse: 8, write: 8, read: 8, wholeWrite: 8},
	"nested-100-items-then-blank-lines":    {parse: 4, read: 4},
	"marker-chain":                         {parse: 8, read: 8},
	"callout-bracket-run":                  {cap: 2, parse: 8, read: 8},
	"footnote-references-then-definitions": {parse: 1, write: 1, read: 8, wholeWrite: 8},
	"bangs-before-carets":                  {parse: 8, write: 8, read: 8, wholeWrite: 8},
}

// heavyBodyLeaf gives the leaf its recorded sizes and its operation. A body meant to stay within
// the cap is checked by its actual length at those sizes, not by the builder's size.
func heavyBodyLeaf(shape heavybodies.Shape, operation string) countedShape {
	leaf := linearShape(shape.Name, operation, "repeated character")
	divisors := heavyBodySizeDivisors[shape.ID]
	switch operation {
	case "parse at the cap":
		leaf.sizes = [2]int{shape.Grown / max(divisors.cap, 1), shape.Grown}
		leaf.seriesFromTop = true
	case "read":
		leaf.sizes = [2]int{shape.Grown / divisors.read, checkLengthOf(shape) * shape.Grown / divisors.read}
	case "whole write":
		leaf.sizes = [2]int{shape.Grown / divisors.wholeWrite, checkLengthOf(shape) * shape.Grown / divisors.wholeWrite}
	case "parse", "parse growth":
		whole := shape.Grown / divisors.parse
		leaf.sizes = [2]int{whole / growthStep, whole}
	case "write":
		whole := shape.Grown / divisors.write
		leaf.sizes = [2]int{whole / growthStep, whole}
	}
	name, pastCap := leaf.name, operation == "read" || operation == "whole write"
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		body := shape.Body(size)
		bounded := size <= leaf.sizes[1] && (!pastCap || operation == "read" && size == leaf.sizes[0])
		if bounded && len(body) > heavybodies.BlockCap {
			t.Fatalf("%s at builder size %d is %d characters, past the %d one block may hold", name, size, len(body), heavybodies.BlockCap)
		}
		switch operation {
		case "read":
			return size, len(body), func() countedResult {
				_, err := ParseRendering(body)
				return expectVerdict(t, name, shape.Refusal, len(body), err)
			}
		case "parse at the cap", "parse growth", "parse":
			return size, len(body), func() countedResult {
				_, err := ParseForWrite(body, nil)
				return expectVerdict(t, name, shape.Refusal, len(body), err)
			}
		case "write", "whole write":
			return size, len(body), prepareHeavyWrite(t, name, body, operation == "whole write")
		default:
			t.Fatalf("unknown heavy body operation %q", operation)
			return 0, 0, nil
		}
	}
	return leaf
}

// expectVerdict checks the intended outcome: stored, or refused under ErrSchema in the shape's
// own words. A refusal for the elements or the nesting the document makes is the operation's own
// bound, which ends a size series past the leaf's recorded sizes (engineCostSeries).
func expectVerdict(t *testing.T, what, refusal string, characters int, err error) countedResult {
	t.Helper()
	switch {
	case refusal == "" && err == nil:
		return countedResult{text: "stored"}
	case refusal != "" && errors.Is(err, ErrSchema) && strings.Contains(err.Error(), refusal):
		return countedResult{text: err.Error()}
	case refusedAtItsBound(err):
		return countedResult{capped: err}
	case refusal == "":
		t.Fatalf("%s at %d characters: %v, want it stored", what, characters, err)
	default:
		t.Fatalf("%s at %d characters: %v, want ErrSchema saying %q", what, characters, err, refusal)
	}
	return countedResult{}
}

// heavyClientID fixes the encoded client ID's length so the update's size does not vary with the
// one to five bytes ygo uses for a random ID.
const heavyClientID = crdt.ClientID(math.MaxUint32)

// wholeWriteBudget removes the element limit so the footnote write above the cap runs every step.
func wholeWriteBudget() *WriteBudget {
	budget := NewWriteBudget()
	budget.elements = newElementCount(0)
	return budget
}

// prepareHeavyWrite builds a fresh document before the operation runs. The operation checks that
// the parse, update and encode succeed and reports the encoded length.
func prepareHeavyWrite(t *testing.T, what, body string, whole bool) func() countedResult {
	// The document service writes to the same fragment (internal/dispatch/docs/tree.go).
	doc := crdt.New(crdt.WithClientID(heavyClientID))
	fragment := doc.GetXmlFragment("prosemirror")
	return func() countedResult {
		var tree *Node
		var err error
		if whole {
			// Use ParseWritten's steps, but do not count elements against the write budget.
			tree, err = parseForWrite(body, nil, wholeWriteBudget())
			if err == nil {
				_, misread, refused, readErr := documentMisread(tree)
				err = refuseMisread(misread, refused, readErr)
			}
		} else {
			tree, err = ParseForWrite(body, nil)
		}
		if verdict := expectVerdict(t, what, "", len(body), err); verdict.capped != nil {
			return verdict
		}
		if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) }); err != nil {
			t.Fatalf("%s at %d characters: update: %v", what, len(body), err)
		}
		encoded := len(crdt.EncodeStateAsUpdateV1(doc, nil))
		if encoded == 0 {
			t.Fatalf("%s at %d characters encoded no update", what, len(body))
		}
		return countedResult{text: fmt.Sprintf("stored; %d bytes encoded", encoded)}
	}
}
