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
// The verdicts count statements, allocated bytes and bytes searched because elapsed time
// varies with machine load. The coverage build counts statements in pmdoc and its non-standard
// dependencies, including Goldmark's extensions. Each leaf counts the operation alone and with
// preparation. The invoking build checks the same outcome and measures allocation, including
// under -race. Fixed budgets use both the builder size and the body length because a prefix
// or rounding can make them differ.
//
// The counted build reads sources from disk. Go's coverage build does not apply -overlay to the
// packages it instruments (Go 1.27.3). Apply changes to those sources before counting them.

// TestHeavyBodiesAtTheBlockCapAreStoredOrRefusedWithinTheirStepsAndBytesPerCharacter checks
// the write's parse at the cap and the growth of refused parses and rendering reads.
// The larger rendering read can exceed the cap for the footnote and 100-nested-item bodies.
func TestHeavyBodiesAtTheBlockCapAreStoredOrRefusedWithinTheirStepsAndBytesPerCharacter(t *testing.T) {
	if heavybodies.MaxNesting != maxNesting {
		t.Fatalf("heavybodies.MaxNesting = %d, want pmdoc's maxNesting %d", heavybodies.MaxNesting, maxNesting)
	}
	for _, shape := range heavybodies.Shapes() {
		if characters := len(shape.Grow()); characters > heavybodies.BlockCap {
			t.Errorf("%s is %d characters, past the %d one block may hold", shape.Name, characters, heavybodies.BlockCap)
		}
	}
	runLinearRow(t)
}

// TestHeavyBodiesAtTheBlockCapParseInWorkProportionalToTheirLength counts the parser's work on
// each stored body at two sizes an eighth-to-whole step apart in builder units.
func TestHeavyBodiesAtTheBlockCapParseInWorkProportionalToTheirLength(t *testing.T) {
	runLinearRow(t)
}

// TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength counts the parse,
// update and encode that precede a durable API write. Whole write also counts the read-back
// that detects a mismatch (documentMisread). It removes the element limit so that the
// footnote body can complete the write at the larger size above the cap.
func TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength(t *testing.T) {
	runLinearRow(t)
}

// statementsPerCharacter allows 200 statements per character for each permitted nesting level.
// This leaves about twice the cost of parsing the most expensive bodies at the cap.
const statementsPerCharacter = 200 * maxNesting

// bytesPerCharacter leaves room for the plain list's allocation even when the race detector
// causes sync.Pool to drop regexp backtrackers. Copying a list's events for each item exceeds
// this budget on the plain list.
const bytesPerCharacter = 64 << 10

// growthStep is the usual ratio of the full builder size to the small one.
const growthStep = 8

// linearSlack lets counts grow up to three times faster than the input. At an eightfold step a
// quadratic count grows 64 times, past the 24 times allowed for linear work.
const linearSlack = 3

// checkLength is the usual ratio between the sizes of a read or whole write. With a divisor
// of eight, the pair is Grown/8 and Grown. At this step, quadratic work per character grows
// eightfold and linear work per character stays constant.
const checkLength = 8

func checkLengthOf(shape heavybodies.Shape) int {
	if shape.ID == "footnote-references-then-definitions" {
		return footnoteCheckLength
	}
	return checkLength
}

// footnoteCheckLength gives the footnote body a longer step. A resolver that walks every
// definition for each reference can still contribute little to the total work at eight times
// the small size. A 32-fold step makes that quadratic cost stand out.
const footnoteCheckLength = 32

// growthPerCharacter bounds growth in work per body character between the two read or whole
// write sizes, whether the larger size is inside or above the cap.
const growthPerCharacter = 2.5

// heavyBodyCapShapes checks all the stored and refused bodies at the cap and in a rendering read.
// A separate growth leaf counts each refused parse at two sizes an eighth-to-whole step apart.
func heavyBodyCapShapes() []countedShape {
	var leaves []countedShape
	for _, shape := range heavybodies.Shapes() {
		leaves = append(leaves,
			heavyBodyLeaf(shape, "parse at the cap", heavyCapReadings[shape.ID]),
			heavyBodyLeaf(shape, "read", heavyReadReadings[shape.ID]),
		)
		if shape.Refusal != "" {
			leaves = append(leaves, heavyBodyLeaf(shape, "parse growth", heavyParseReadings[shape.ID]))
		}
	}
	return leaves
}

// heavyBodyParseShapes checks the growth of the write's parse on each stored body.
func heavyBodyParseShapes() []countedShape {
	var leaves []countedShape
	for _, shape := range heavybodies.Shapes() {
		if shape.Refusal == "" {
			leaves = append(leaves, heavyBodyLeaf(shape, "parse", heavyParseReadings[shape.ID]))
		}
	}
	return leaves
}

// heavyBodyWriteShapes counts the write steps on each stored body at both pairs of sizes.
func heavyBodyWriteShapes() []countedShape {
	var leaves []countedShape
	for _, shape := range heavybodies.Shapes() {
		if shape.Refusal == "" {
			leaves = append(leaves,
				heavyBodyLeaf(shape, "write", heavyWriteReadings[shape.ID]),
				heavyBodyLeaf(shape, "whole write", heavyWholeWriteReadings[shape.ID]),
			)
		}
	}
	return leaves
}

// Parse at the cap uses the full builder size because the cap is the claim. The bracket run
// also needs the full builder size for parse and write to expose repeated bracket scans.
// Read and whole write start at Grown divided by the operation's divisor and grow by
// checkLengthOf. Most use Grown/8 and Grown. The read of 100 nested items uses Grown/4 and
// 2*Grown, and the footnote read and whole write use Grown/8 and 4*Grown.
var heavyBodySizeDivisors = map[string]struct {
	parse, write, read, wholeWrite int
}{
	"plain-list":                           {parse: 1, write: 4, read: 8, wholeWrite: 8},
	"lazy-quote":                           {parse: 2, write: 2, read: 8, wholeWrite: 8},
	"lazy-list-item":                       {parse: 2, write: 2, read: 8, wholeWrite: 8},
	"bracket-run":                          {parse: 1, write: 1, read: 8, wholeWrite: 8},
	"nested-49-items-then-blank-lines":     {parse: 4, write: 4, read: 8, wholeWrite: 8},
	"markers-49-then-blank-lines":          {parse: 8, write: 8, read: 8, wholeWrite: 8},
	"nested-100-items-then-blank-lines":    {parse: 4, read: 4},
	"marker-chain":                         {parse: 8, read: 8},
	"callout-bracket-run":                  {parse: 8, read: 8},
	"footnote-references-then-definitions": {parse: 1, write: 1, read: 8, wholeWrite: 8},
	"bangs-before-carets":                  {parse: 8, write: 8, read: 8, wholeWrite: 8},
}

// heavyBodyLeaf gives the parent and child the same sizes and operation. A body that is meant
// to stay within the cap is checked by its actual length, not by the builder's size.
func heavyBodyLeaf(shape heavybodies.Shape, operation string, reading countedReading) countedShape {
	leaf := linearShape(shape.Name, operation, "repeated character")
	leaf.reading = reading
	leaf.heavyBody = true
	leaf.fixedSize = operation == "parse at the cap"
	leaf.perCharacterGrowth = operation == "read" || operation == "whole write"
	divisors := heavyBodySizeDivisors[shape.ID]
	switch operation {
	case "parse at the cap":
		leaf.sizes = [2]int{shape.Grown}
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
	name, pastCap, small := leaf.name, leaf.perCharacterGrowth, leaf.sizes[0]
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		body := shape.Body(size)
		bounded := !pastCap || (operation == "read" && size == small)
		if bounded && len(body) > heavybodies.BlockCap {
			t.Fatalf("%s at builder size %d is %d characters, past the %d one block may hold", name, size, len(body), heavybodies.BlockCap)
		}
		switch operation {
		case "read":
			return size, len(body), func() countedResult {
				_, err := ParseRendering(body)
				return countedResult{text: expectVerdict(t, name, shape.Refusal, len(body), err)}
			}
		case "parse at the cap", "parse growth", "parse":
			return size, len(body), func() countedResult {
				_, err := ParseForWrite(body, nil)
				return countedResult{text: expectVerdict(t, name, shape.Refusal, len(body), err)}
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

// expectVerdict checks the intended outcome before reporting it for the build comparison.
func expectVerdict(t *testing.T, what, refusal string, characters int, err error) string {
	t.Helper()
	if refusal == "" {
		if err != nil {
			t.Fatalf("%s at %d characters: %v, want it stored", what, characters, err)
		}
		return "stored"
	}
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("%s at %d characters: %v, want ErrSchema saying %q", what, characters, err, refusal)
	}
	return err.Error()
}

// heavyClientID fixes the encoded client ID's length so the statement count does not vary
// with the one to five bytes ygo uses for a random ID.
const heavyClientID = crdt.ClientID(math.MaxUint32)

// wholeWriteBudget removes the element limit so the footnote write above the cap runs every step.
func wholeWriteBudget() *WriteBudget {
	budget := NewWriteBudget()
	budget.elements = newElementCount(0)
	return budget
}

// prepareHeavyWrite builds a fresh document before the operation-only count starts. The
// operation checks that the parse, update and encode succeed and reports the encoded length.
func prepareHeavyWrite(t *testing.T, what, body string, whole bool) func() countedResult {
	// The document service writes to the same fragment (internal/dispatch/docs/tree.go).
	doc := crdt.New(crdt.WithClientID(heavyClientID))
	fragment := doc.GetXmlFragment("prosemirror")
	return func() countedResult {
		var tree *Node
		var err error
		if whole {
			// Use ParseWritten's steps, but do not count elements against the write budget.
			tree, err = parseForWrite(body, nil, true, wholeWriteBudget())
			if err == nil {
				_, misread, refused, readErr := documentMisread(tree)
				err = refuseMisread(misread, refused, readErr)
			}
		} else {
			tree, err = ParseForWrite(body, nil)
		}
		expectVerdict(t, what, "", len(body), err)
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

// heavyCapReadings records the parse at the cap for each body by fixture ID (Go 1.27.3).
var heavyCapReadings = map[string]countedReading{
	"plain-list":                           {most: 1563.1380625, scanMost: 2},
	"lazy-quote":                           {most: 578.7509376172021, scanMost: 2.000250031253907},
	"lazy-list-item":                       {most: 617.3309476184523, scanMost: 2.000250031253907},
	"bracket-run":                          {most: 2462.482233333333, searchedMost: 0.5, scanMost: 2.0000333333333336},
	"nested-49-items-then-blank-lines":     {most: 9621.696658970528, scanMost: 1.1730272986554393},
	"markers-49-then-blank-lines":          {most: 9543.809780564263, scanMost: 1.006269592476489},
	"nested-100-items-then-blank-lines":    {most: 8449.694838709678, scanMost: 1.4746543778801844},
	"marker-chain":                         {most: 672.7853682927591, scanMost: 1},
	"callout-bracket-run":                  {most: 1.0928340391476874, scanMost: 1.0003668011604254},
	"footnote-references-then-definitions": {most: 622.9147134195887, searchedMost: 0.11091318207387962, scanMost: 2.0467216701043816},
	"bangs-before-carets":                  {most: 302.9734375, scanMost: 1.9999375},
}

// Parse growth readings (Go 1.27.3).
var heavyParseReadings = map[string]countedReading{
	"plain-list":                           {past: 1563.0078571428571, most: 1564.0495, scanMost: 2},
	"lazy-quote":                           {past: 578.5428244874633, most: 582.216608304152, scanMost: 2.003001500750375},
	"lazy-list-item":                       {past: 617.045574683906, most: 621.9779889944972, scanMost: 2.003001500750375},
	"bracket-run":                          {past: 2525, most: 2462.482233333333, searchedMost: 0.5, scanMost: 2.0002666666666666},
	"nested-49-items-then-blank-lines":     {past: 9533, most: 12372.45, scanMost: 6.539130434782609},
	"markers-49-then-blank-lines":          {past: 9533, most: 10225.43373493976, scanMost: 1.4016064257028114},
	"nested-100-items-then-blank-lines":    {past: 8173, most: 17028.867256637168, scanMost: 16.19174041297935},
	"marker-chain":                         {past: 672, most: 722.3627254509018, scanMost: 1},
	"callout-bracket-run":                  {past: 1, most: 6.948717948717949, scanMost: 1.0235042735042734},
	"footnote-references-then-definitions": {past: 622.9333904782313, most: 622.9147134195887, searchedMost: 0.11091318207387962, scanMost: 2.0467216701043816},
	"bangs-before-carets":                  {past: 302.75314285714285, most: 322.3, scanMost: 2},
}

// Write growth readings within the cap (Go 1.27.3).
var heavyWriteReadings = map[string]countedReading{
	"plain-list":                           {past: 2079.9691428571427, most: 2084.379, scanMost: 2},
	"lazy-quote":                           {past: 580.542967354811, most: 585.0695347673837, scanMost: 2.003001500750375},
	"lazy-list-item":                       {past: 619.0457175512537, most: 625.4627313656829, scanMost: 2.003001500750375},
	"bracket-run":                          {past: 2527.000076190476, most: 2464.5228666666667, searchedMost: 0.5, scanMost: 2.0002666666666666},
	"nested-49-items-then-blank-lines":     {past: 9533, most: 12518.804347826086, scanMost: 6.539130434782609},
	"markers-49-then-blank-lines":          {past: 9533, most: 10444.058232931728, scanMost: 1.4016064257028114},
	"footnote-references-then-definitions": {past: 732.2235436979892, most: 732.1644790299393, searchedMost: 0.11091318207387962, scanMost: 2.0467216701043816},
	"bangs-before-carets":                  {past: 304.7537142857143, most: 330.046, scanMost: 2},
}

// Rendering read growth readings (Go 1.27.3).
var heavyReadReadings = map[string]countedReading{
	"plain-list":                           {past: 641.0039285714286, most: 641.6885, scanMost: 1},
	"lazy-quote":                           {past: 419.0149658892024, most: 419.63968015992003, scanMost: 1},
	"lazy-list-item":                       {past: 457.0163231774833, most: 457.8740629685157, scanMost: 1},
	"bracket-run":                          {past: 1237, most: 1205.7551666666666, scanMost: 1},
	"nested-49-items-then-blank-lines":     {past: 9484, most: 8768.56925, scanMost: 1},
	"markers-49-then-blank-lines":          {past: 9484, most: 9459.091, scanMost: 1},
	"nested-100-items-then-blank-lines":    {past: 8123, most: 6676.630242085661, scanMost: 1},
	"marker-chain":                         {past: 664, most: 670.2550637659415, scanMost: 1},
	"callout-bracket-run":                  {past: 1, most: 1.7233306730513434, scanMost: 1},
	"footnote-references-then-definitions": {past: 245.31626785383045, most: 246.04909819639278, scanMost: 1},
	"bangs-before-carets":                  {past: 135.66182142857141, most: 136.889, scanMost: 1},
}

// Whole write growth readings (Go 1.27.3).
var heavyWholeWriteReadings = map[string]countedReading{
	"plain-list":                           {past: 2054.230285714286, most: 2053.88434375, scanMost: 2},
	"lazy-quote":                           {past: 548.0196449619602, most: 549.8498250874562, scanMost: 2},
	"lazy-list-item":                       {past: 586.021002250241, most: 588.7591204397801, scanMost: 2},
	"bracket-run":                          {past: 2507.000076190476, most: 2444.518666666667, searchedMost: 0.5, scanMost: 2.0002666666666666},
	"nested-49-items-then-blank-lines":     {past: 9484, most: 8814.41721875, scanMost: 1.4090544228608124},
	"markers-49-then-blank-lines":          {past: 9484, most: 9468.4394375, scanMost: 1.0244678248103745},
	"footnote-references-then-definitions": {past: 723.2193591573717, most: 723.3542084168337, searchedMost: 0.11109114208914171, scanMost: 2.0476026755016568},
	"bangs-before-carets":                  {past: 298.32317857142857, most: 301.53575, scanMost: 2},
}
