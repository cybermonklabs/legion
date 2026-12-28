package pmdoc

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/yuin/goldmark/ast"
)

var equalityTests = []string{
	"TestTheStreamedTokenEqualsTokenJSON", "TestBlockReadsEqualTheWholeRead",
	"TestTheLocatorsAnswerWhatTheWholeTreeAnswers", "TestTheSubstitutedLocatorsAnswerWhatTheWholeTreeAnswers",
	"TestMarkTreeRangeEqualsTheReadBackAfterMarkRange", "TestTouchedBlockParseEqualsTheWholeParse",
	"TestPathCopyOperationsEqualTheWholeOperations", "TestTheStreamedAnchorQuotesEqualFindMarks",
	"TestTheIndexedIdsAreTheRenderedOffsets", "TestSpliceEqualsTheWholeRender",
	"TestLayoutReadBackPaddingIsTheParsersCount", "TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict",
	"TestTheBlocksDecideReadBackAsTheWholeDocument", "TestTheBlocksMentionsEqualTheWholeScan",
	"TestTheBlocksSinceEqualsDocumentSince",
}

type equalityText struct {
	Path    []int    `json:"path"`
	Strings [][]byte `json:"strings"`
}

type equalityInput struct {
	Kind       string            `json:"kind"`
	BlobID     string            `json:"blob_id,omitempty"`
	BlobData   json.RawMessage   `json:"blob_data,omitempty"`
	Test       string            `json:"test,omitempty"`
	Case       string            `json:"case,omitempty"`
	Shape      string            `json:"shape,omitempty"`
	Method     string            `json:"method,omitempty"`
	Args       []json.RawMessage `json:"args,omitempty"`
	UpdateBlob string            `json:"update_blob,omitempty"`
	Text       []equalityText    `json:"text,omitempty"`
	LayoutBlob string            `json:"layout_blob,omitempty"`
	NextBlob   string            `json:"next_blob,omitempty"`
	Future     bool              `json:"future,omitempty"`
	Source     string            `json:"source,omitempty"`
	Count      int               `json:"count,omitempty"`
}

type equalityOutput struct {
	Test           string          `json:"test"`
	Case           string          `json:"case"`
	Shape          string          `json:"shape"`
	Method         string          `json:"method"`
	InputDigest    string          `json:"input_digest"`
	Source         string          `json:"source"`
	Implementation string          `json:"implementation"`
	Output         json.RawMessage `json:"output"`
	Decision       json.RawMessage `json:"decision"`
}

var equalityState = struct {
	sync.Mutex
	counts     map[string]int
	registered map[string]bool
	blobs      map[string]bool
	trees      map[*Node]string
	fragments  map[*crdt.YXmlFragment]*Node
	layouts    map[*Layout]*Node
}{
	counts:     map[string]int{},
	registered: map[string]bool{},
	blobs:      map[string]bool{},
	trees:      map[*Node]string{},
	fragments:  map[*crdt.YXmlFragment]*Node{},
	layouts:    map[*Layout]*Node{},
}

func equalityDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func equalityJSON(t testing.TB, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("equality encode %T: %v", value, err)
	}
	return encoded
}

var equalitySourceOnce sync.Once
var equalitySourceValue string
var equalitySourceError error

func equalitySource(t testing.TB) string {
	t.Helper()
	equalitySourceOnce.Do(func() {
		out, err := exec.Command("git", "rev-parse", "HEAD").Output()
		equalitySourceError = err
		equalitySourceValue = strings.TrimSpace(string(out))
	})
	if equalitySourceError != nil {
		t.Fatalf("equality source: %v", equalitySourceError)
	}
	actual := equalitySourceValue
	if expected := os.Getenv("PMDOC_EQUALITY_SOURCE"); len(actual) != 40 || expected != actual {
		t.Fatalf("equality checkout is %q, PMDOC_EQUALITY_SOURCE is %q", actual, expected)
	}
	return actual
}

func equalityWrite(t testing.TB, path string, row any) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	err = json.NewEncoder(file).Encode(row)
	closed := file.Close()
	if err != nil || closed != nil {
		t.Fatalf("equality write: %v; close: %v", err, closed)
	}
}

func equalityRecordBlobLocked(t testing.TB, data json.RawMessage) string {
	t.Helper()
	id := equalityDigest(data)
	if !equalityState.blobs[id] {
		equalityState.blobs[id] = true
		equalityWrite(t, os.Getenv("PMDOC_EQUALITY_FREEZE_OUT"), equalityInput{
			Kind:     "blob",
			BlobID:   id,
			BlobData: data,
			Source:   equalitySource(t),
		})
	}
	return id
}

func equalityNode(t testing.TB, node *Node) json.RawMessage {
	t.Helper()
	if node == nil {
		return json.RawMessage("null")
	}
	encoded := equalityJSON(t, node.toJSON())
	var decoded jsonNode
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !node.EqualWithBlockIDs(decoded.toNode()) {
		t.Fatalf("equality node does not survive JSON round trip\nraw:\n%s\ndecoded:\n%s", readerDump(node), readerDump(decoded.toNode()))
	}
	return encoded
}

func equalityDecodeNode(t testing.TB, raw json.RawMessage) *Node {
	t.Helper()
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var node jsonNode
	if err := json.Unmarshal(raw, &node); err != nil {
		t.Fatal(err)
	}
	return node.toNode()
}

func equalityParallel(t *testing.T) {
	t.Helper()
	if os.Getenv("PMDOC_EQUALITY_FREEZE_OUT") == "" {
		t.Parallel()
		return
	}
	equalityFreezeSerial(t)
}

func equalityFreezeSerial(t *testing.T) {
	t.Helper()
	if os.Getenv("PMDOC_EQUALITY_FREEZE_OUT") != "" && !strings.Contains(t.Name(), "/") {
		SetBlockIDGenerator(countingMint("equality-fixture"))
		t.Cleanup(func() { SetBlockIDGenerator(nil) })
		equalityState.Lock()
		registerEqualityCompletionLocked(t, t.Name())
		equalityState.Unlock()
	}
}

func rememberEqualityTree(tree *Node, shape string) {
	if os.Getenv("PMDOC_EQUALITY_FREEZE_OUT") == "" {
		return
	}
	equalityState.Lock()
	defer equalityState.Unlock()
	equalityState.trees[tree] = shape
}

func rememberEqualityFragment(fragment *crdt.YXmlFragment, tree *Node) {
	if os.Getenv("PMDOC_EQUALITY_FREEZE_OUT") == "" {
		return
	}
	equalityState.Lock()
	defer equalityState.Unlock()
	equalityState.fragments[fragment] = tree
}

func rememberEqualityLayout(layout *Layout, tree *Node) {
	if os.Getenv("PMDOC_EQUALITY_FREEZE_OUT") == "" {
		return
	}
	equalityState.Lock()
	defer equalityState.Unlock()
	equalityState.layouts[layout] = tree
}

func registerEqualityCompletionLocked(t testing.TB, root string) {
	if equalityState.registered[root] {
		return
	}
	equalityState.registered[root] = true
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		equalityState.Lock()
		defer equalityState.Unlock()
		equalityWrite(t, os.Getenv("PMDOC_EQUALITY_FREEZE_OUT"), equalityInput{
			Kind:   "complete",
			Test:   root,
			Count:  equalityState.counts[root],
			Source: equalitySource(t),
		})
	})
}

func freezeEqualityDocumentBlocks(t testing.TB, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment) {
	t.Helper()
	if os.Getenv("PMDOC_EQUALITY_FREEZE_OUT") == "" {
		return
	}
	equalityState.Lock()
	defer equalityState.Unlock()
	root, _, _ := strings.Cut(t.Name(), "/")
	registerEqualityCompletionLocked(t, root)
	equalityState.counts[root]++
	shape := name
	var layoutBlob string
	if tree := equalityState.fragments[fragment]; tree != nil {
		layoutBlob = equalityRecordBlobLocked(t, equalityNode(t, tree))
		if known := equalityState.trees[tree]; known != "" {
			shape = known
		}
	}
	updateBlob := equalityRecordBlobLocked(t, equalityJSON(t, crdt.EncodeStateAsUpdateV1(doc, nil)))
	input := equalityInput{
		Kind:       "case",
		Test:       root,
		Case:       fmt.Sprintf("ReadDocumentBlocks/%08d", equalityState.counts[root]),
		Shape:      shape,
		Method:     "ReadDocumentBlocks",
		Args:       []json.RawMessage{equalityJSON(t, len(fragment.Children()))},
		UpdateBlob: updateBlob,
		Text:       equalitySyntheticText(t, fragment),
		LayoutBlob: layoutBlob,
		Source:     equalitySource(t),
	}
	equalityWrite(t, os.Getenv("PMDOC_EQUALITY_FREEZE_OUT"), input)
}

func equalityPrimitive[F any](t testing.TB, probe blockPrimitives, name string, whole F) F {
	t.Helper()
	selected := primitive(t, probe, name, whole)
	if os.Getenv("PMDOC_EQUALITY_FREEZE_OUT") == "" {
		return selected
	}
	if !probe.probe.IsValid() {
		t.Fatal("only the candidate freezes inputs; the reference executes the frozen cases")
	}
	fn := reflect.ValueOf(selected)
	return reflect.MakeFunc(fn.Type(), func(args []reflect.Value) []reflect.Value {
		freezeEquality(t, name, args)
		return fn.Call(args)
	}).Interface().(F)
}

func freezeEquality(t testing.TB, method string, args []reflect.Value) {
	t.Helper()
	equalityState.Lock()
	defer equalityState.Unlock()
	root, _, _ := strings.Cut(t.Name(), "/")
	registerEqualityCompletionLocked(t, root)
	equalityState.counts[root]++
	input := equalityInput{
		Kind:   "case",
		Test:   root,
		Case:   fmt.Sprintf("%s/%08d", method, equalityState.counts[root]),
		Shape:  t.Name(),
		Method: method,
		Source: equalitySource(t),
	}
	var doc *crdt.Doc
	var fragment *crdt.YXmlFragment
	var layout *Layout
	for _, arg := range args {
		switch value := arg.Interface().(type) {
		case *crdt.Doc:
			doc = value
		case *crdt.YXmlFragment:
			fragment = value
		case *Layout:
			layout = value
		}
	}
	if doc != nil {
		input.UpdateBlob = equalityRecordBlobLocked(t, equalityJSON(t, crdt.EncodeStateAsUpdateV1(doc, nil)))
		input.Text = equalitySyntheticText(t, fragment)
		if tree := equalityState.fragments[fragment]; tree != nil {
			input.LayoutBlob = equalityRecordBlobLocked(t, equalityNode(t, tree))
			if equalityState.trees[tree] != "" {
				input.Shape = equalityState.trees[tree]
			}
		}
	}
	if layout != nil {
		tree := equalityState.layouts[layout]
		if tree == nil {
			t.Fatal("equality layout has no producer tree")
		}
		input.LayoutBlob = equalityRecordBlobLocked(t, equalityNode(t, tree))
		if equalityState.trees[tree] != "" {
			input.Shape = equalityState.trees[tree]
		}
	}
	for _, arg := range args {
		switch value := arg.Interface().(type) {
		case *crdt.Doc, *crdt.YXmlFragment, *Layout:
			input.Args = append(input.Args, json.RawMessage("null"))
		case *Node:
			if value == nil {
				input.Args = append(input.Args, json.RawMessage("null"))
			} else {
				blob := equalityRecordBlobLocked(t, equalityNode(t, value))
				input.Args = append(input.Args, equalityJSON(t, blob))
				if equalityState.trees[value] != "" {
					input.Shape = equalityState.trees[value]
				}
				Walk(value, func(n *Node) bool {
					input.Future = input.Future || n.Type == "future"
					return true
				})
			}
		case ValidDocument:
			blob := equalityRecordBlobLocked(t, equalityNode(t, value.Node()))
			input.Args = append(input.Args, equalityJSON(t, blob))
			if equalityState.trees[value.Node()] != "" {
				input.Shape = equalityState.trees[value.Node()]
			}
		case []*Node:
			blobs := make([]string, len(value))
			for index, node := range value {
				if node != nil {
					blobs[index] = equalityRecordBlobLocked(t, equalityNode(t, node))
				}
			}
			input.Args = append(input.Args, equalityJSON(t, blobs))
		case Mark:
			input.Args = append(input.Args, equalityJSON(t, jsonMark{Type: value.Type, Attrs: value.Attrs.asMap(value.Type, false)}))
		case text.Origins:
			input.Args = append(input.Args, equalityJSON(t, value.Key()))
		case mentions.Resolver:
			resolver, ok := value.(editCostResolver)
			if !ok {
				t.Fatalf("unfrozen equality resolver %T", value)
			}
			input.Args = append(input.Args, equalityJSON(t, resolver.questions))
		case func(int) (*Node, error):
			var runs []BlockRun
			for _, candidate := range args {
				if r, ok := candidate.Interface().([]BlockRun); ok {
					runs = r
				}
			}
			count, ok := newBlocks(runs, len(layout.ends))
			if !ok {
				t.Fatal("invalid equality splice runs")
			}
			next := &Node{Type: "doc"}
			for index := range count {
				node, err := value(index)
				if err != nil {
					t.Fatal(err)
				}
				next.Children = append(next.Children, node)
			}
			input.NextBlob = equalityRecordBlobLocked(t, equalityNode(t, next))
			input.Args = append(input.Args, json.RawMessage("null"))
		default:
			input.Args = append(input.Args, equalityJSON(t, value))
		}
	}
	equalityWrite(t, os.Getenv("PMDOC_EQUALITY_FREEZE_OUT"), input)
}

func equalitySyntheticText(t testing.TB, fragment *crdt.YXmlFragment) []equalityText {
	t.Helper()
	var overrides []equalityText
	var walk func(*crdt.YXmlFragment, []int)
	walk = func(fragment *crdt.YXmlFragment, path []int) {
		for index, child := range fragment.Children() {
			at := append(slices.Clone(path), index)
			switch child := child.(type) {
			case *crdt.YXmlElement:
				walk(&child.YXmlFragment, at)
			case *crdt.YXmlText:
				first := yTextStart(child)
				if first == nil || first.ID.Client != 0 {
					continue
				}
				override := equalityText{Path: at}
				for item := first; item != nil; item = item.Right {
					content, ok := item.Content.(*crdt.ContentString)
					if !ok || item.Deleted {
						t.Fatalf("unsupported synthetic equality item %T", item.Content)
					}
					override.Strings = append(override.Strings, []byte(content.Str))
				}
				overrides = append(overrides, override)
			}
		}
	}
	walk(fragment, nil)
	return overrides
}

type equalityReplayCache struct {
	blobs        map[string]json.RawMessage
	docKey       string
	doc          *crdt.Doc
	layoutKey    string
	layout       *Layout
	layoutTree   *Node
	layoutMD     string
	layoutOffset []BlockOffset
}

func (c *equalityReplayCache) blob(t testing.TB, id string) json.RawMessage {
	t.Helper()
	data, ok := c.blobs[id]
	if !ok {
		t.Fatalf("missing frozen equality blob %s", id)
	}
	return data
}

func (c *equalityReplayCache) document(t testing.TB, input equalityInput) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	if input.UpdateBlob == "" {
		doc := crdt.New(crdt.WithClientID(1))
		return doc, doc.GetXmlFragment("prosemirror")
	}
	key := input.UpdateBlob + "\x00" + string(equalityJSON(t, input.Text))
	if c.doc != nil && c.docKey == key {
		return c.doc, c.doc.GetXmlFragment("prosemirror")
	}
	var update []byte
	if err := json.Unmarshal(c.blob(t, input.UpdateBlob), &update); err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(1))
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatal(err)
	}
	fragment := doc.GetXmlFragment("prosemirror")
	for _, override := range input.Text {
		parent := fragment
		for _, index := range override.Path[:len(override.Path)-1] {
			parent = &parent.Children()[index].(*crdt.YXmlElement).YXmlFragment
		}
		textNode := parent.Children()[override.Path[len(override.Path)-1]].(*crdt.YXmlText)
		var items []*crdt.Item
		for _, value := range override.Strings {
			items = append(items, stringItem(string(value)))
		}
		for index := 1; index < len(items); index++ {
			items[index-1].Right, items[index].Left = items[index], items[index-1]
		}
		var first *crdt.Item
		if len(items) > 0 {
			first = items[0]
		}
		*yTextStartField(textNode) = first
	}
	c.docKey, c.doc = key, doc
	return doc, fragment
}

func (c *equalityReplayCache) rendered(t testing.TB, blobID string, probe blockPrimitives) (*Node, string, []BlockOffset, *Layout) {
	t.Helper()
	key := fmt.Sprintf("%s:%v", blobID, probe.probe.IsValid())
	if c.layout != nil && c.layoutKey == key {
		return c.layoutTree, c.layoutMD, c.layoutOffset, c.layout
	}
	tree := equalityDecodeNode(t, c.blob(t, blobID))
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	if probe.probe.IsValid() {
		measure := headPrimitive[func(string, *Layout, func(int) (*Node, error)) error](t, probe, "MeasureBlocks")
		if err := measure(markdown, layout, func(index int) (*Node, error) { return tree.Children[index], nil }); err != nil {
			t.Fatal(err)
		}
	}
	c.layoutKey, c.layoutTree, c.layoutMD, c.layoutOffset, c.layout = key, tree, markdown, offsets, layout
	return tree, markdown, offsets, layout
}

func replayEquality(t *testing.T) bool {
	t.Helper()
	if !slices.Contains(equalityTests, t.Name()) {
		return false
	}
	path := os.Getenv("PMDOC_EQUALITY_INPUT")
	if path == "" {
		if !editCostProbe(t).probe.IsValid() {
			t.Fatal("the reference tree requires PMDOC_EQUALITY_INPUT and cross-tree comparison; missing capability proves no parity")
		}
		return false
	}
	out := os.Getenv("PMDOC_EQUALITY_OUT")
	if out == "" {
		t.Fatal("PMDOC_EQUALITY_OUT is required with PMDOC_EQUALITY_INPUT")
	}
	source, probe := equalitySource(t), editCostProbe(t)
	implementation := "incremental-production"
	if !probe.probe.IsValid() {
		implementation = "whole-production-reference"
	}
	if t.Name() == "TestBlockReadsEqualTheWholeRead" {
		equalityReaderExpectations(t)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 64*1024), 128*1024*1024)
	cache := &equalityReplayCache{blobs: map[string]json.RawMessage{}}
	seen, shapes, checkedProducer := map[string]bool{}, map[string]bool{}, map[string]bool{}
	count, complete := 0, false
	for lines.Scan() {
		var input equalityInput
		if err := json.Unmarshal(lines.Bytes(), &input); err != nil {
			t.Fatal(err)
		}
		if input.Kind == "blob" {
			if input.BlobID == "" || equalityDigest(input.BlobData) != input.BlobID {
				t.Fatalf("corrupted frozen blob %q", input.BlobID)
			}
			cache.blobs[input.BlobID] = slices.Clone(input.BlobData)
			continue
		}
		if input.Test != t.Name() {
			continue
		}
		if input.Kind == "complete" {
			if complete || input.Count != count || count == 0 {
				t.Fatalf("equality completion: executed %d, recorded %d, repeated %v", count, input.Count, complete)
			}
			complete = true
			continue
		}
		if input.Kind != "case" || input.Case == "" || seen[input.Case] || complete {
			t.Fatalf("invalid or duplicate equality case %q", input.Case)
		}
		seen[input.Case], shapes[input.Shape] = true, true
		if !probe.probe.IsValid() && t.Name() == "TestBlockReadsEqualTheWholeRead" && strings.HasSuffix(input.Shape, ".md") && !checkedProducer[input.Shape] {
			checkedProducer[input.Shape] = true
			equalityProducerRead(t, input, cache)
		}
		actual, decision := executeEquality(t, input, probe, cache)
		if probe.probe.IsValid() {
			whole, _ := executeEquality(t, input, blockPrimitives{}, cache)
			if string(actual) != string(whole) {
				t.Errorf("%s %s: incremental %s; own whole %s", input.Shape, input.Case, actual, whole)
			}
		}
		equalityWrite(t, out, equalityOutput{
			Test:           input.Test,
			Case:           input.Case,
			Shape:          input.Shape,
			Method:         input.Method,
			InputDigest:    equalityDigest(equalityJSON(t, input)),
			Source:         source,
			Implementation: implementation,
			Output:         actual,
			Decision:       decision,
		})
		count++
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if !complete || count == 0 || len(shapes) == 0 {
		t.Fatalf("incomplete equality evidence: cases=%d shapes=%d complete=%v", count, len(shapes), complete)
	}
	t.Logf("EDITCOST-EQUALITY source=%s implementation=%s cases=%d shapes=%d; cross-tree comparison required", source, implementation, count, len(shapes))
	return !probe.probe.IsValid()
}

func equalityRefusal(err error) any {
	if err == nil {
		return nil
	}
	return []any{fmt.Sprintf("%T", err), err.Error(), storedRefusalClass(err), errors.Is(err, ErrSchema), errors.Is(err, ErrTargetNotFound), quoteAnswer(Range{}, err)}
}

func equalityNeedsLayout(method string) bool {
	switch method {
	case "ReadTouchedBlock", "AgreeWithReadBack", "StaleSpreads", "LayoutMeasure", "AgentSplice",
		"ReadBackPadding", "ReadsBack", "MisreadVerdict", "BlockMentions", "BlockQuestionBlocks", "LayoutSince":
		return true
	}
	return false
}

func equalityWholeTouchedBlock(markdown string, layout *Layout, index int) ([]*Node, error) {
	var starts []int
	tree, err := active.Load().parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
	})

	if err != nil {
		return nil, err
	}
	groups := make([][]*Node, len(layout.ends))
	if len(groups) == 0 {
		return nil, fmt.Errorf("block %d of 0 blocks", index)
	}
	for at, child := range tree.Children {
		if starts[at] < 0 {
			continue
		}
		block := 0
		for block < len(layout.ends)-1 && starts[at] > int(layout.ends[block]) {
			block++
		}
		groups[block] = append(groups[block], child)
	}
	if index < 0 || index >= len(groups) {
		return nil, fmt.Errorf("block %d of %d blocks", index, len(groups))
	}
	return groups[index], nil
}

func executeEqualityDocumentBlocks(t testing.TB, doc *crdt.Doc, fragment *crdt.YXmlFragment, probe blockPrimitives) (json.RawMessage, json.RawMessage) {
	t.Helper()
	if !probe.probe.IsValid() {
		whole, wholeErr := ReadUnshared(fragment)
		var txnErr error
		doc.Transact(func(txn *crdt.Transaction) { _, txnErr = ReadInTransaction(txn, fragment) })
		var docNode json.RawMessage
		if wholeErr == nil {
			docNode = equalityNode(t, whole.Node())
		} else {
			docNode = json.RawMessage("null")
		}
		return equalityJSON(t, []any{docNode, txnErr != nil, equalityRefusal(wholeErr)}), json.RawMessage("null")
	}
	readBlock := headPrimitive[func(*crdt.Doc, *crdt.YXmlFragment, int) (*Node, bool, error)](t, probe, "ReadBlockInTransaction")
	count := len(fragment.Children())
	blocks := make([]*Node, 0, count)
	type blockEvidence struct {
		Index   int             `json:"index"`
		Block   json.RawMessage `json:"block"`
		Refused bool            `json:"refused"`
		Err     any             `json:"err"`
	}
	perBlock := make([]blockEvidence, count)
	refusedAny := false
	var firstErr error
	for index := range count {
		block, refused, err := readBlock(doc, fragment, index)
		refusedAny = refusedAny || refused
		perBlock[index] = blockEvidence{Index: index, Block: equalityNode(t, block), Refused: refused, Err: equalityRefusal(err)}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		blocks = append(blocks, block)
	}
	if firstErr != nil {
		return equalityJSON(t, []any{json.RawMessage("null"), refusedAny, equalityRefusal(firstErr)}), equalityJSON(t, perBlock)
	}
	assembled, err := ValidateReadDocument(&Node{Type: "doc", Children: blocks})
	if err != nil {
		return equalityJSON(t, []any{json.RawMessage("null"), refusedAny, equalityRefusal(err)}), equalityJSON(t, perBlock)
	}
	return equalityJSON(t, []any{equalityNode(t, assembled.Node()), refusedAny, nil}), equalityJSON(t, perBlock)
}

func executeEquality(t testing.TB, input equalityInput, probe blockPrimitives, cache *equalityReplayCache) (json.RawMessage, json.RawMessage) {
	t.Helper()
	SetBlockIDGenerator(countingMint("equality-result"))
	defer SetBlockIDGenerator(nil)
	if input.Future {
		restore, err := UseStagedBlockForTest("future", true)
		if err != nil {
			t.Fatal(err)
		}
		defer restore()
	}
	doc, fragment := cache.document(t, input)
	if input.Method == "ReadDocumentBlocks" {
		return executeEqualityDocumentBlocks(t, doc, fragment, probe)
	}
	var layout *Layout
	var layoutTree *Node
	var layoutMD string
	var layoutOffsets []BlockOffset
	if input.LayoutBlob != "" && equalityNeedsLayout(input.Method) {
		layoutTree, layoutMD, layoutOffsets, layout = cache.rendered(t, input.LayoutBlob, probe)
	}
	var next *Node
	if input.NextBlob != "" {
		next = equalityDecodeNode(t, cache.blob(t, input.NextBlob))
	}
	whole := map[string]any{
		"StreamedToken": wholeStreamedToken, "StreamedBlockToken": wholeStreamedBlockToken,
		"BlockIndex": wholeBlockIndex, "RangeBlocks": wholeRangeBlocks, "BlockBounds": wholeBlockBounds,
		"FindQuote": wholeFindQuote, "FindListItem": wholeFindListItem, "FindHeading": wholeFindHeading,
		"AnchorQuotes":          wholeAnchorQuotes,
		"SubstitutedBlockIndex": wholeSubstitutedBlockIndex, "SubstitutedRangeBlocks": wholeSubstitutedRangeBlocks,
		"SubstitutedBlockBounds": wholeSubstitutedBlockBounds, "SubstitutedQuote": wholeSubstitutedQuote,
		"SubstitutedListItem": wholeSubstitutedListItem, "SubstitutedHeading": wholeSubstitutedHeading,
		"MarkTreeRange": wholeMarkTreeRange, "ReadTouchedBlock": wholeReadTouchedBlock,
		"AgreeWithReadBack": wholeAgreeWithReadBack, "StaleSpreads": wholeStaleSpreads,
		"LayoutMeasure": wholeLayoutMeasure, "PathCopySplice": wholePathCopySplice,
		"PathCopyDeleteBlock": wholePathCopyDeleteBlock, "PathCopyDeleteTextblock": wholePathCopyDeleteTextblock,
		"PathCopyInsertTableRows": wholePathCopyInsertTableRows, "PathCopyDeleteTableRow": wholePathCopyDeleteTableRow,
		"PathCopyDeleteTableColumn": wholePathCopyDeleteTableColumn, "PathCopyMoveBlock": wholePathCopyMoveBlock,
		"PathCopyRetypeBlock": wholePathCopyRetypeBlock, "AgentSplice": wholeAgentSplice,
		"ReadBackPadding": wholeReadBackPadding, "ReadsBack": wholeReadsBack, "MisreadVerdict": wholeMisreadVerdict,
		"BlockMentions": wholeBlockMentions, "BlockQuestionBlocks": wholeBlockQuestionBlocks, "LayoutSince": wholeLayoutSince,
	}
	reference, ok := whole[input.Method]
	if !ok {
		t.Fatalf("no real reference for %s", input.Method)
	}
	selected := reflect.ValueOf(reference)
	if probe.probe.IsValid() {
		selected = probe.probe.MethodByName(input.Method)
		if !selected.IsValid() || selected.Type() != reflect.TypeOf(reference) {
			t.Fatalf("wrong incremental method %s", input.Method)
		}
	}
	if input.Method == "AgentSplice" && !probe.probe.IsValid() {
		markdown, offsets, _, err := RenderWithLayout(next)
		return equalityJSON(t, []any{markdown, offsets, equalityRefusal(err)}), json.RawMessage("null")
	}
	if len(input.Args) != selected.Type().NumIn() {
		t.Fatalf("%s has wrong frozen argument count", input.Case)
	}
	args := make([]reflect.Value, len(input.Args))
	var immutableInput *Node
	var immutableBefore string
	for index, raw := range input.Args {
		typ := selected.Type().In(index)
		switch typ {
		case reflect.TypeFor[*crdt.Doc]():
			args[index] = reflect.ValueOf(doc)
		case reflect.TypeFor[*crdt.YXmlFragment]():
			args[index] = reflect.ValueOf(fragment)
		case reflect.TypeFor[*Layout]():
			args[index] = reflect.ValueOf(layout)
		case reflect.TypeFor[*Node]():
			if string(raw) == "null" {
				args[index] = reflect.Zero(typ)
			} else {
				var blobID string
				if err := json.Unmarshal(raw, &blobID); err != nil {
					t.Fatal(err)
				}
				decoded := equalityDecodeNode(t, cache.blob(t, blobID))
				if input.Method == "MarkTreeRange" && index == 0 {
					immutableInput, immutableBefore = decoded, readerDump(decoded)
				}
				args[index] = reflect.ValueOf(decoded)
			}
		case reflect.TypeFor[ValidDocument]():
			var blobID string
			if err := json.Unmarshal(raw, &blobID); err != nil {
				t.Fatal(err)
			}
			decoded := equalityDecodeNode(t, cache.blob(t, blobID))
			if strings.HasPrefix(input.Method, "PathCopy") && index == 0 {
				immutableInput, immutableBefore = decoded, readerDump(decoded)
			}
			args[index] = reflect.ValueOf(ValidDocument{doc: decoded})
		case reflect.TypeFor[[]*Node]():
			var blobIDs []string
			if err := json.Unmarshal(raw, &blobIDs); err != nil {
				t.Fatal(err)
			}
			var nodes []*Node
			for _, blobID := range blobIDs {
				if blobID == "" {
					nodes = append(nodes, nil)
				} else {
					nodes = append(nodes, equalityDecodeNode(t, cache.blob(t, blobID)))
				}
			}
			args[index] = reflect.ValueOf(nodes)
		case reflect.TypeFor[Mark]():
			var mark jsonMark
			if err := json.Unmarshal(raw, &mark); err != nil {
				t.Fatal(err)
			}
			args[index] = reflect.ValueOf(Mark{Type: mark.Type, Attrs: decodeMarkAttrs(mark.Type, mark.Attrs, false)})
		case reflect.TypeFor[text.Origins]():
			var key string
			if err := json.Unmarshal(raw, &key); err != nil {
				t.Fatal(err)
			}
			values := strings.Split(strings.TrimSuffix(key, "\n"), "\n")
			args[index] = reflect.ValueOf(text.NewOrigins(values[0], values[1:]...))
		case reflect.TypeFor[mentions.Resolver]():
			var questions map[string]text.Ref
			if err := json.Unmarshal(raw, &questions); err != nil {
				t.Fatal(err)
			}
			args[index] = reflect.ValueOf(editCostResolver{questions: questions})
		case reflect.TypeFor[func(int) (*Node, error)]():
			args[index] = reflect.ValueOf(func(index int) (*Node, error) { return next.Children[index], nil })
		default:
			value := reflect.New(typ)
			if err := json.Unmarshal(raw, value.Interface()); err != nil {
				t.Fatalf("%s argument %d: %v", input.Case, index, err)
			}
			args[index] = value.Elem()
		}
	}
	if input.Method == "ReadTouchedBlock" {
		markdown, blockIndex := args[0].String(), int(args[2].Int())
		if !probe.probe.IsValid() {
			nodes, err := equalityWholeTouchedBlock(markdown, layout, blockIndex)
			return equalityJSON(t, []any{equalityValue(t, nodes), equalityRefusal(err)}), json.RawMessage("null")
		}
		results := selected.Call(args)
		nodes, stands := results[0].Interface().([]*Node), results[1].Bool()
		var readErr error
		if !results[2].IsNil() {
			readErr = results[2].Interface().(error)
		}
		wholeNodes, wholeErr := equalityWholeTouchedBlock(markdown, layout, blockIndex)
		decision := equalityJSON(t, []any{stands, equalityValue(t, nodes), equalityRefusal(readErr)})
		if !stands || wholeErr != nil {
			stored := headPrimitive[func(*Layout, *Node) string](t, probe, "StoredVerdictCause")
			agentSplice := headPrimitive[func(string, []BlockOffset, *Layout, []BlockRun, func(int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)](t, probe, "AgentSplice")
			if cause := serverWholePath(stored, agentSplice, editCostRendering{markdown: layoutMD, offsets: layoutOffsets, layout: layout}, layoutTree); cause == "" {
				t.Errorf("%s %s: non-standing or refused block took no whole path", input.Shape, input.Case)
			}
			return equalityJSON(t, []any{equalityValue(t, wholeNodes), equalityRefusal(wholeErr)}), decision
		}
		return equalityJSON(t, []any{equalityValue(t, nodes), equalityRefusal(readErr)}), decision
	}
	results := selected.Call(args)
	if immutableInput != nil && readerDump(immutableInput) != immutableBefore {
		t.Errorf("%s %s: %s mutated its input tree", input.Shape, input.Case, input.Method)
	}
	decision := json.RawMessage("null")
	if input.Method == "AgentSplice" {
		spliced, cause := results[3].Bool(), results[4].String()
		markdown, offsets := results[0].String(), results[1].Interface().([]BlockOffset)
		var err error
		if !spliced {
			markdown, offsets, _, err = RenderWithLayout(next)
		}
		return equalityJSON(t, []any{markdown, offsets, equalityRefusal(err)}), equalityJSON(t, []any{spliced, cause, results[5].Interface()})
	}
	if input.Method == "LayoutMeasure" {
		weight, nodes, padding := int(results[0].Int()), int(results[1].Int()), int(results[2].Int())
		size := results[3].Interface().(DocumentSize)
		if !size.Counted {
			return equalityJSON(t, []any{size, size.TooHeavy(), size.TooLong()}), equalityJSON(t, []any{weight, nodes, padding})
		}
		return equalityJSON(t, []any{weight, nodes, padding, size, size.TooHeavy(), size.TooLong()}), decision
	}
	answers := make([]any, len(results))
	for index, result := range results {
		answers[index] = equalityValue(t, result.Interface())
		if questions, ok := result.Interface().([]QuestionBlock); ok {
			decision = equalityJSON(t, map[string]bool{"question_sequence_nil": questions == nil})
		}
	}
	if input.Method == "StreamedToken" || input.Method == "StreamedBlockToken" {
		answers = append(answers, equalityTokenBytes(t, input.Method, fragment, args))
	}
	if input.Method == "BlockIndex" || input.Method == "SubstitutedBlockIndex" {
		if !results[1].Bool() {
			answers[0] = 0
		}
	}
	return equalityJSON(t, answers), decision
}

func equalityValue(t testing.TB, value any) any {
	t.Helper()
	switch value := value.(type) {
	case error:
		return equalityRefusal(value)
	case *Node:
		return equalityNode(t, value)
	case []*Node:
		nodes := make([]json.RawMessage, len(value))
		for index, node := range value {
			nodes[index] = equalityNode(t, node)
		}
		return nodes
	case []QuestionBlock:
		if value == nil {
			return []QuestionBlock{}
		}
		return value
	case map[MarkRef]MarkFound:
		type anchor struct {
			Key   MarkRef        `json:"key"`
			Range Range          `json:"range"`
			Quote string         `json:"quote"`
			Attrs map[string]any `json:"attrs"`
		}
		var anchors []anchor
		for key, found := range value {
			anchors = append(anchors, anchor{key, found.Range, found.Quote, found.Attrs.asMap(key.Type, false)})
		}
		slices.SortFunc(anchors, func(a, b anchor) int {
			return strings.Compare(a.Key.Type+"\x00"+a.Key.ID, b.Key.Type+"\x00"+b.Key.ID)
		})
		return anchors
	default:
		return value
	}
}

func equalityTokenBytes(t testing.TB, method string, fragment *crdt.YXmlFragment, args []reflect.Value) string {
	t.Helper()
	valid, err := ReadUnshared(fragment)
	if err != nil {
		return ""
	}
	if method == "StreamedToken" {
		tree := cloneNode(valid.Node())
		touched, blocks := args[2].Interface().([]int), args[3].Interface().([]*Node)
		for index, at := range touched {
			tree.Children[at] = blocks[index]
		}
		valid, err = ValidateDocument(tree, "token bytes")
		if err != nil {
			return ""
		}
	}
	var spans []TokenSpan
	encoded, err := valid.TokenJSON(&spans)
	if err != nil {
		return ""
	}
	if method == "StreamedBlockToken" {
		for index := len(spans) - 1; index >= 0; index-- {
			if spans[index].ID == args[2].String() {
				return string(encoded[spans[index].Start:spans[index].End])
			}
		}
		return ""
	}
	return string(encoded)
}

func equalityProducerRead(t testing.TB, input equalityInput, cache *equalityReplayCache) {
	t.Helper()
	if input.LayoutBlob == "" {
		t.Fatalf("%s: missing producer fixture", input.Shape)
	}
	fixture := equalityDecodeNode(t, cache.blob(t, input.LayoutBlob))
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, fixture) }); err != nil {
		t.Fatalf("%s: reference producer Update: %v", input.Shape, err)
	}
	actual, err := ReadUnshared(fragment)
	if err != nil {
		t.Fatalf("%s: producer document refused: %v", input.Shape, err)
	}
	expected := equalityReadNormalForm(fixture)
	if !expected.EqualWithBlockIDs(actual.Node()) {
		t.Fatalf("%s: Update/ReadUnshared round trip differs under written defaults, merged runs and sorted marks\nfixture:\n%s\nnormalized:\n%s\nactual:\n%s",
			input.Shape, readerDump(fixture), readerDump(expected), readerDump(actual.Node()))
	}
	var wantSpans, gotSpans []TokenSpan
	want, wantErr := EncodeTokenJSON(expected, &wantSpans)
	got, gotErr := actual.TokenJSON(&gotSpans)
	if !sameRefusal(gotErr, wantErr) || string(got) != string(want) || !slices.Equal(gotSpans, wantSpans) {
		t.Fatalf("%s: producer/read token content differs: %s (%v); %s (%v)", input.Shape, got, gotErr, want, wantErr)
	}
	_, frozenFragment := cache.document(t, input)
	frozen, frozenErr := ReadUnshared(frozenFragment)
	if frozenErr != nil || !actual.Node().EqualWithBlockIDs(frozen.Node()) {
		t.Fatalf("%s: reference-produced document differs from the frozen production update: %v", input.Shape, frozenErr)
	}
}

func equalityReadNormalForm(node *Node) *Node {
	out := cloneNode(node)
	if typ, typed := active.Load().typedBlock(out.Type); typed {
		out.Attrs.Block = active.Load().withWrittenDefaults(typ, out.Attrs.Block)
	}
	switch core := out.Attrs.Core.(type) {
	case CodeBlockAttrs:
		if v, ok := core.Language.Get(); ok && v == "" {
			core.Language = Null[string]()
			out.Attrs.Core = core
		}
	case ImageAttrs:
		if v, ok := core.Title.Get(); ok && v == "" {
			core.Title = Null[string]()
			out.Attrs.Core = core
		}
	case TableCellAttrs:
		if v, ok := core.Alignment.Get(); ok && v == "none" {
			core.Alignment = Null[string]()
			out.Attrs.Core = core
		}
	}
	sortMarks(out.Marks)
	out.Children = nil
	for _, child := range node.Children {
		child := equalityReadNormalForm(child)
		if child.Type == "text" && child.Text == "" {
			continue
		}
		if n := len(out.Children); n > 0 && child.Type == "text" && out.Children[n-1].Type == "text" &&
			sameYTextRunAttrs(marksToAttributes(out.Children[n-1].Marks), marksToAttributes(child.Marks)) {
			out.Children[n-1].Text += child.Text
		} else {
			out.Children = append(out.Children, child)
		}
	}
	return out
}

func equalityReaderExpectations(t testing.TB) {
	t.Helper()
	scripts := map[string][]byte{}
	for _, script := range textScriptCases() {
		scripts[script.name] = script.script
	}
	for _, row := range []struct {
		name   string
		failed bool
	}{
		{"string embeds", false},
		{"empty string embed", false},
		{"map embed", true},
		{"crafted contents a text ignores", false},
	} {
		for _, beside := range []bool{false, true} {
			script, ok := scripts[row.name]
			if !ok {
				t.Fatalf("missing independent script %s", row.name)
			}
			doc := runTextScript(script)
			fragment := doc.GetXmlFragment("prosemirror")
			if beside {
				doc.Transact(func(txn *crdt.Transaction) {
					paragraph := crdt.NewYXmlElement("paragraph")
					fragment.InsertElement(txn, 1, paragraph)
					value := crdt.NewYXmlText()
					paragraph.InsertText(txn, 0, value)
					value.Insert(txn, 0, "Plain.", nil)
				})
			}
			read, err := ReadUnshared(fragment)
			if (err != nil) != row.failed {
				t.Errorf("%s beside=%v: ReadUnshared %v; expected refusal=%v", row.name, beside, err, row.failed)
			}
			var refused error
			doc.Transact(func(txn *crdt.Transaction) { _, refused = ReadInTransaction(txn, fragment) })
			if refused == nil {
				t.Errorf("%s beside=%v: transaction reader accepted the explicit embed/content refusal", row.name, beside)
			}
			if !row.failed && err == nil && beside && (len(read.Node().Children) != 2 || TextContent(read.Node().Children[1]) != "Plain.") {
				t.Errorf("%s: adjacent paragraph was not preserved", row.name)
			}
		}
	}
}
