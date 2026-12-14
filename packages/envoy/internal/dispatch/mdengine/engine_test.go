//go:build cgo

package mdengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
)

// fixture is testdata/answers.json, which testdata/gen.ts writes: what the bundle answered under
// Bun for each request, with the block schema installed.
type fixture struct {
	Schema json.RawMessage `json:"schema"`
	Calls  []struct {
		Request json.RawMessage `json:"request"`
		Answer  string          `json:"answer"`
	} `json:"calls"`
	CostReads []costShape `json:"costReads"`
}

// costShape is one cost row of the fixture: Head, Unit repeated, then Tail, read under Policy
// (the strict policy where it names none). A numbered shape's unit carries its 1-based repeat
// number in place of each `%d`.
type costShape struct {
	Name     string      `json:"name"`
	Head     string      `json:"head"`
	Unit     string      `json:"unit"`
	Tail     string      `json:"tail"`
	Numbered bool        `json:"numbered"`
	Policy   *ReadPolicy `json:"policy"`
	Syntax   bool        `json:"syntax"`
	Readings []struct {
		Repeats      int    `json:"repeats"`
		Bytes        int    `json:"bytes"`
		AnswerBytes  int    `json:"answerBytes"`
		AnswerSHA256 string `json:"answerSHA256"`
	} `json:"readings"`
}

func (shape costShape) markdown(repeats int) string {
	if !shape.Numbered {
		return shape.Head + strings.Repeat(shape.Unit, repeats) + shape.Tail
	}
	var text strings.Builder
	text.WriteString(shape.Head)
	for repeat := range repeats {
		text.WriteString(strings.ReplaceAll(shape.Unit, "%d", strconv.Itoa(repeat+1)))
	}
	text.WriteString(shape.Tail)
	return text.String()
}

func readFixture(t *testing.T) fixture {
	t.Helper()
	data, err := os.ReadFile("testdata/answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Calls) == 0 {
		t.Fatal("testdata/answers.json holds no calls")
	}
	return f
}

func startEngine(t *testing.T, config Config, schema json.RawMessage) *Engine {
	t.Helper()
	engine, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(schema); err != nil {
		t.Fatal(err)
	}
	return engine
}

// request is a request of the fixture, as the methods take it.
type request struct {
	Op         string             `json:"op"`
	Markdown   string             `json:"markdown"`
	Policy     ReadPolicy         `json:"policy"`
	Syntax     bool               `json:"syntax"`
	Doc        json.RawMessage    `json:"doc"`
	Name       string             `json:"name"`
	Attributes []WrittenAttribute `json:"attributes"`
}

var strictPolicy = ReadPolicy{SoftBreaks: SoftBreaksSpace, RawHTML: RawHTMLRefuse, TypedBlocks: TypedBlocksStrict}

// throughMethods answers the fixture's request through Read or Write, beside what the fixture's
// answer decodes to.
func throughMethods(ctx context.Context, engine *Engine, raw json.RawMessage, want string) (got, expected any, err error) {
	var r request
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, nil, err
	}
	decoded, refused := decodeAnswer(want)
	switch r.Op {
	case "read":
		result, err := engine.Read(ctx, r.Markdown, r.Policy, r.Syntax)
		if refused != nil {
			return err, refused, nil
		}
		if err != nil {
			return nil, nil, err
		}
		return result, ReadResult{Doc: decoded.Doc, Blocks: decoded.Blocks, Syntax: decoded.Syntax, AskBlocks: decoded.AskBlocks, Elements: decoded.Elements, GuardNodes: decoded.GuardNodes}, nil
	case "write":
		result, err := engine.Write(ctx, r.Doc)
		if err != nil || refused != nil {
			return nil, nil, errors.Join(err, refused)
		}
		return result, WriteResult{Markdown: *decoded.Markdown, Blocks: decoded.Blocks}, nil
	case "writeAttributes":
		result, err := engine.WriteAttributes(ctx, r.Name, r.Attributes)
		if err != nil || refused != nil {
			return nil, nil, errors.Join(err, refused)
		}
		return result, *decoded.Attributes, nil
	}
	return nil, nil, fmt.Errorf("unknown op %q", r.Op)
}

func TestEveryCallAnswersAsTheBundleAnswersUnderBun(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1}, f.Schema)
	ctx := context.Background()
	for index, call := range f.Calls {
		answer, err := engine.call(ctx, call.Request)
		if err != nil {
			t.Fatalf("call %d: %v", index, err)
		}
		if answer != call.Answer {
			t.Fatalf("call %d answered\n%.500s\nwant\n%.500s", index, answer, call.Answer)
		}
		got, want, err := throughMethods(ctx, engine, call.Request, call.Answer)
		if err != nil {
			t.Fatalf("call %d through its method: %v", index, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("call %d through its method answered %+v, want %+v", index, got, want)
		}
	}
}

func TestAStrictReadOfALeafDirectiveAnswersARefusalNamingItsLine(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1}, f.Schema)
	_, err := engine.Read(context.Background(), "Words.\n\n::leaf\n", strictPolicy, false)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Read answered %v, want a *Refusal", err)
	}
	if refusal.Line != 3 || !strings.Contains(refusal.Message, "leaf directives") {
		t.Fatalf("Read refused with %+v", refusal)
	}
}

func TestWriteAttributesKeepsRawAttributesAndEscapesThroughTheDirectiveHandler(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1}, f.Schema)
	got, err := engine.WriteAttributes(context.Background(), "ask", []WrittenAttribute{
		{Name: "id", Value: "q1"}, {Name: "title", Value: "a\"b}\nc"}, {Name: "unknown", Value: "kept"},
	})
	if err != nil || got != `#q1 title="a&#x22;b}&#xA;c" unknown="kept"` {
		t.Fatalf("WriteAttributes answered %q (%v)", got, err)
	}
	got, err = engine.WriteAttributes(context.Background(), "ask", []WrittenAttribute{{Name: "id", Value: "q1"}})
	if err != nil || got != "#q1" {
		t.Fatalf("WriteAttributes of an id alone answered %q (%v)", got, err)
	}
}

// mebibyteDocument is the Markdown of the fixture's strict reads that the reader does not refuse,
// joined by a blank line and repeated until it holds 1 MiB.
func mebibyteDocument(t *testing.T, f fixture) string {
	t.Helper()
	var documents []string
	for _, call := range f.Calls {
		var r request
		if err := json.Unmarshal(call.Request, &r); err != nil {
			t.Fatal(err)
		}
		if r.Op == "read" && r.Policy.TypedBlocks == TypedBlocksStrict && !strings.Contains(call.Answer, `"refusal"`) {
			documents = append(documents, r.Markdown)
		}
	}
	var document strings.Builder
	for document.Len() < 1<<20 {
		for _, markdown := range documents {
			document.WriteString(markdown)
			document.WriteString("\n\n")
		}
	}
	return document.String()
}

// expectFirstCall holds engine to the fixture's first call.
func expectFirstCall(t *testing.T, engine *Engine, f fixture) {
	t.Helper()
	answer, err := engine.call(context.Background(), f.Calls[0].Request)
	if err != nil {
		t.Fatalf("the call after: %v", err)
	}
	if answer != f.Calls[0].Answer {
		t.Fatalf("the call after answered %.300s", answer)
	}
}

func TestACallPastItsCPULimitAnswersErrCPULimitAndTheNextAnswers(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1, CPULimit: 200 * time.Millisecond}, f.Schema)
	started := time.Now()
	_, err := engine.Read(context.Background(), mebibyteDocument(t, f), strictPolicy, false)
	if !errors.Is(err, ErrCPULimit) {
		t.Fatalf("Read of 1 MiB under 200ms of CPU time answered %v, want ErrCPULimit", err)
	}
	t.Logf("stopped after %v", time.Since(started))
	expectFirstCall(t, engine, f)
}

func TestACallPastItsHeapLimitAnswersErrMemoryLimitAndTheNextAnswers(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1, HeapLimit: 96 << 20}, f.Schema)
	_, err := engine.Read(context.Background(), strings.Repeat(mebibyteDocument(t, f), 4), strictPolicy, false)
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("Read of 4 MiB under a 96 MiB heap answered %v, want ErrMemoryLimit", err)
	}
	expectFirstCall(t, engine, f)
}

// quotedCodeDocument is the JSON of a document whose code block of lines one-letter lines stands
// inside depth quotes, one inside another: the writer writes each line behind every quote's `> `.
func quotedCodeDocument(t *testing.T, depth, lines int) json.RawMessage {
	t.Helper()
	var node any = map[string]any{"type": "code_block", "content": []any{
		map[string]any{"type": "text", "text": strings.TrimSuffix(strings.Repeat("x\n", lines), "\n")},
	}}
	for range depth {
		node = map[string]any{"type": "blockquote", "content": []any{node}}
	}
	doc, err := json.Marshal(map[string]any{"type": "doc", "content": []any{node}})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// headerTableDocument is the JSON of a table of rows rows behind a header cell of width letters,
// with `a` in every other row: the writer pads every row to the header.
func headerTableDocument(t *testing.T, rows, width int) json.RawMessage {
	t.Helper()
	cell := func(kind, text string) map[string]any {
		return map[string]any{
			"type":    kind,
			"attrs":   map[string]any{"alignment": nil, "colspan": 1, "colwidth": nil, "rowspan": 1},
			"content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}},
		}
	}
	children := []any{map[string]any{"type": "table_header_row", "content": []any{cell("table_header", strings.Repeat("w", width))}}}
	for len(children) < rows {
		children = append(children, map[string]any{"type": "table_row", "content": []any{cell("table_cell", "a")}})
	}
	doc, err := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "table", "content": children}}})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// A write within a ceiling stops where what its writing has assembled passes the ceiling, so a tree
// whose writing would be about a hundred million units answers RefusalPastCeiling within a 96 MiB
// heap, and the isolate answers the next call: half a million code lines inside a hundred quotes,
// each written behind every quote's marker, and 4,000 table rows each padded to a 25,000-letter
// header, which stops before the padded rows are built. Written with no ceiling, each tree passes
// that heap.
func TestAWriteWithinItsCeilingStopsWithinASmallHeap(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1, HeapLimit: 96 << 20}, f.Schema)
	const ceiling = 9 << 18
	for name, doc := range map[string]json.RawMessage{
		"quoted code":  quotedCodeDocument(t, 100, 500_000),
		"padded table": headerTableDocument(t, 4_000, 25_000),
	} {
		_, err := engine.WriteWithin(context.Background(), doc, WriteLimits{Ceiling: ceiling})
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Kind != RefusalPastCeiling {
			t.Fatalf("%s: the write within %d units answered %v, want a refusal of the kind %q", name, ceiling, err, RefusalPastCeiling)
		}
		inst := <-engine.idle
		heap := inst.iso.GetHeapStatistics()
		engine.idle <- inst
		t.Logf("%s: the write stopped with the isolate's heap at %d MiB total, %d MiB used", name, heap.TotalHeapSize>>20, heap.UsedHeapSize>>20)
		expectFirstCall(t, engine, f)
		if _, err := engine.Write(context.Background(), doc); !errors.Is(err, ErrMemoryLimit) {
			t.Fatalf("%s: the write with no ceiling answered %v, want ErrMemoryLimit: the tree shows no writing past the heap", name, err)
		}
		expectFirstCall(t, engine, f)
	}
}

func TestCallsFromEightGoroutinesAnswerAsTheBundle(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 4}, f.Schema)
	var wait sync.WaitGroup
	failures := make(chan error, 8)
	for range 8 {
		wait.Go(func() {
			for index, call := range f.Calls {
				answer, err := engine.call(context.Background(), call.Request)
				if err != nil {
					failures <- fmt.Errorf("call %d: %w", index, err)
					return
				}
				if answer != call.Answer {
					failures <- fmt.Errorf("call %d answered otherwise", index)
					return
				}
			}
		})
	}
	wait.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
}

// TestTheDefaultLimitsHoldAMebibyteDocument reads and writes 1 MiB under the default limits, and
// logs the CPU time and the heap they took, beside which the defaults (engine.go) are set.
func TestTheDefaultLimitsHoldAMebibyteDocument(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1}, f.Schema)
	document := mebibyteDocument(t, f)
	ctx := context.Background()
	// A first read compiles what the next ones run.
	if _, err := engine.Read(ctx, "Warm.\n", strictPolicy, false); err != nil {
		t.Fatal(err)
	}
	// The call runs on this goroutine's thread, which run holds too, so its clock is the call's.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	spent := threadCPUTime()
	read, err := engine.Read(ctx, document, strictPolicy, false)
	if err != nil {
		t.Fatal(err)
	}
	readTime := spent()
	written, err := engine.Write(ctx, read.Doc)
	if err != nil {
		t.Fatal(err)
	}
	total := spent()
	inst := <-engine.idle
	heap := inst.iso.GetHeapStatistics()
	engine.idle <- inst
	t.Logf("%d bytes: read %v and write %v of CPU time; heap %d MiB total, %d MiB used",
		len(document), readTime, total-readTime, heap.TotalHeapSize>>20, heap.UsedHeapSize>>20)
	if len(read.Blocks) == 0 || len(written.Blocks) == 0 || !strings.Contains(written.Markdown, "| Left") {
		t.Fatalf("the read held %d blocks and the write %d", len(read.Blocks), len(written.Blocks))
	}
}

// Each item ends three tokenizers whose contexts survive through the events. The small stream
// buffers they retain must not make a caller's mebibyte fail the engine's default heap limit.
func TestTheDefaultLimitsHoldAMebibytePlainList(t *testing.T) {
	f := readFixture(t)
	const items = (1 << 20) / len("- x\n")
	document := strings.Repeat("- x\n", items)
	for _, syntax := range []bool{false, true} {
		t.Run(fmt.Sprintf("syntax=%t", syntax), func(t *testing.T) {
			engine := startEngine(t, Config{Instances: 1}, f.Schema)
			ctx := context.Background()
			if _, err := engine.Read(ctx, "Warm.\n", strictPolicy, false); err != nil {
				t.Fatal(err)
			}
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			spent := threadCPUTime()
			read, err := engine.Read(ctx, document, strictPolicy, syntax)
			if err != nil {
				t.Fatal(err)
			}
			cpu := spent()
			if got := bytes.Count(read.Doc, []byte(`"text":"x"`)); got != items {
				t.Fatalf("read %d item texts, want %d", got, items)
			}
			if got := len(read.Blocks); got != 2*items+1 {
				t.Fatalf("read %d block places, want %d", got, 2*items+1)
			}
			if syntax {
				if read.Syntax == nil || len(read.Syntax.Children) != 1 {
					t.Fatal("read no single-list syntax tree")
				}
				children := read.Syntax.Children[0].Children
				if len(children) != items {
					t.Fatalf("read %d syntax items, want %d", len(children), items)
				}
				last := children[items-1]
				if last.From != len(document)-4 || last.To != len(document)-1 {
					t.Fatalf("last item stands at [%d,%d), want [%d,%d)", last.From, last.To, len(document)-4, len(document)-1)
				}
			}
			inst := <-engine.idle
			heap := inst.iso.GetHeapStatistics()
			engine.idle <- inst
			t.Logf("%d bytes, syntax %t: read %v CPU; heap %d MiB total, %d MiB used", len(document), syntax, cpu, heap.TotalHeapSize>>20, heap.UsedHeapSize>>20)
			if heap.UsedHeapSize > DefaultHeapLimit {
				t.Fatalf("used %d bytes of heap, want at most %d", heap.UsedHeapSize, DefaultHeapLimit)
			}
		})
	}
}

// costRequest is gen.ts's request for a cost-row read, which mints no id.
type costRequest struct {
	Op       string     `json:"op"`
	Markdown string     `json:"markdown"`
	Policy   ReadPolicy `json:"policy"`
	Syntax   bool       `json:"syntax"`
}

// docOutline is a ProseMirror document as a cost row compares its tree: each node's type and its
// children, a text's characters, and the address of each link that marks it.
type docOutline struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Marks []struct {
		Type  string `json:"type"`
		Attrs struct {
			Href string `json:"href"`
		} `json:"attrs"`
	} `json:"marks"`
	Content []docOutline `json:"content"`
}

func (node docOutline) String() string {
	if node.Type == "text" {
		text := fmt.Sprintf("%q", node.Text)
		for _, mark := range node.Marks {
			text += " " + mark.Type + " " + mark.Attrs.Href
		}
		return text
	}
	children := make([]string, len(node.Content))
	for index, child := range node.Content {
		children[index] = child.String()
	}
	return node.Type + "(" + strings.Join(children, ", ") + ")"
}

// treesBeforeTheRepair is the tree a cost shape reads as at each number of repeats, by the shape's
// name, as the parser read it before the patch that made it cheap: the text of every resource
// title that no `)` closes, the link after them, and the words after that, in one paragraph.
var treesBeforeTheRepair = map[string]func(repeats int) string{
	"resource titles": func(repeats int) string {
		return fmt.Sprintf(`doc(paragraph(%q, "@Alice" link dispatch://agent/x, " now."))`,
			strings.Repeat("[a](x (", repeats)+" ")
	},
}

// costGrowth is the most CPU time a cost read may take at four times a number of repeats, as a
// multiple of its CPU time at that number: about 4 for work in proportion to the input, and 16 for
// work for each pair of repeats. The verdict spans two doublings because one doubling of a parse
// whose collector copies the paragraph's live events reads 2.1 to 2.4 times, which is inside the
// spread of a single reading; over two doublings the collector's phase evens out.
const costGrowth = 7.6

// TestCostlyInlineReadsStayLinear holds the shared parser's cost repairs
// (packages/proof-editor/docs/upstream.md) to the bundle's complete answers under Bun, with the
// real adapter's default limits, and a shape whose tree before the repair is known
// (treesBeforeTheRepair) to that tree. Each number of repeats may use at most costGrowth times the
// CPU time of a quarter of it, and a call past the limit (ErrCPULimit) fails. A window spans enough
// clock steps to measure even the smallest read; the least of three windows leaves collection and
// compilation noise out. A control reads the first shape's input once for each smallest number of
// repeats it holds, work that grows with the square of the input, which the same verdict must fail.
func TestCostlyInlineReadsStayLinear(t *testing.T) {
	f := readFixture(t)
	if len(f.CostReads) == 0 {
		t.Fatal("testdata/answers.json holds no cost reads")
	}
	for _, shape := range f.CostReads {
		t.Run(shape.Name, func(t *testing.T) {
			for _, failure := range costReadSeries(t, f.Schema, shape, false) {
				t.Error(failure)
			}
		})
	}
	t.Run("a quadratic control repeating the whole input", func(t *testing.T) {
		shape := f.CostReads[0]
		failures := costReadSeries(t, f.Schema, shape, true)
		if len(failures) == 0 {
			t.Fatalf("%s on its whole input once for each smallest number of repeats it holds: the CPU verdict passed work that grows with the square of the input", shape.Name)
		}
		t.Logf("the verdict caught the quadratic control: %s", failures[0])
	})
}

// costReadSeries reads shape at each of its readings on a fresh engine, the least CPU time of
// three windows each, checks every answer against Bun's, and answers each number of repeats that
// cost more than costGrowth times a quarter of it. A control reads the input repeats/smallest
// times in each window, at the readings that are a whole multiple of the smallest, and stops at
// its first failure.
func costReadSeries(t *testing.T, schema json.RawMessage, shape costShape, control bool) []string {
	t.Helper()
	if len(shape.Readings) < 4 {
		t.Fatalf("fixture holds %d sizes, want at least four", len(shape.Readings))
	}
	engine := startEngine(t, Config{}, schema)
	ctx := context.Background()
	if _, err := engine.Read(ctx, "Warm.\n", strictPolicy, false); err != nil {
		t.Fatal(err)
	}
	policy := strictPolicy
	if shape.Policy != nil {
		policy = *shape.Policy
	}
	smallest := shape.Readings[0].Repeats
	leasts := map[int]time.Duration{}
	var failures []string
	largest, largestFrom := 0.0, 0
	for _, reading := range shape.Readings {
		calls := 1
		if control {
			if reading.Repeats%smallest != 0 {
				continue
			}
			calls = reading.Repeats / smallest
		}
		markdown := shape.markdown(reading.Repeats)
		if len(markdown) != reading.Bytes {
			t.Fatalf("%s/%d has %d bytes, want %d", shape.Name, reading.Repeats, len(markdown), reading.Bytes)
		}
		request, err := json.Marshal(costRequest{Op: "read", Markdown: markdown, Policy: policy, Syntax: shape.Syntax})
		if err != nil {
			t.Fatal(err)
		}
		var least time.Duration
		for sample := range 3 {
			var answer string
			var elapsed time.Duration
			cpu := cputest.MeasureThread(func(runs int) func() {
				return func() {
					started := time.Now()
					for range runs * calls {
						answer, err = engine.call(ctx, request)
						if err != nil {
							t.Fatalf("%d bytes: the call answered %v (ErrCPULimit=%t)", len(markdown), err, errors.Is(err, ErrCPULimit))
						}
					}
					elapsed = time.Since(started) / time.Duration(runs)
				}
			})
			t.Logf("%d bytes, sample %d: CPU %v, elapsed %v", len(markdown), sample+1, cpu, elapsed)
			if least == 0 || cpu < least {
				least = cpu
			}
			decoded, err := decodeAnswer(answer)
			if err != nil {
				t.Fatalf("%d bytes: answered %v", len(markdown), err)
			}
			if before, ok := treesBeforeTheRepair[shape.Name]; ok && sample == 0 {
				var doc docOutline
				if err := json.Unmarshal(decoded.Doc, &doc); err != nil {
					t.Fatal(err)
				}
				if got, want := doc.String(), before(reading.Repeats); got != want {
					t.Fatalf("%d bytes: read as %.300s, want the tree before the repair, %.300s", len(markdown), got, want)
				}
			}
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte(answer)))
			if len(answer) != reading.AnswerBytes || digest != reading.AnswerSHA256 {
				t.Fatalf("%d bytes: answer has %d bytes, SHA-256 %s; Bun answered %d bytes, SHA-256 %s",
					len(markdown), len(answer), digest, reading.AnswerBytes, reading.AnswerSHA256)
			}
		}
		t.Logf("%d bytes, %d calls: least CPU %v of the %v limit", len(markdown), calls, least, DefaultCPULimit)
		leasts[reading.Repeats] = least
		quarter, ok := leasts[reading.Repeats/4]
		if reading.Repeats%4 != 0 || !ok {
			continue
		}
		ratio := float64(least) / float64(quarter)
		t.Logf("%d -> %d repetitions: %.2fx the CPU time", reading.Repeats/4, reading.Repeats, ratio)
		if ratio > largest {
			largest, largestFrom = ratio, reading.Repeats/4
		}
		if ratio > costGrowth {
			failures = append(failures, fmt.Sprintf("%d -> %d repetitions: CPU %v -> %v (%.2fx, at most %.1fx)",
				reading.Repeats/4, reading.Repeats, quarter, least, ratio, costGrowth))
			if control {
				return failures
			}
		}
	}
	if largestFrom == 0 {
		t.Fatalf("%s: no reading holds four times the repeats of another, so the series judged no two doublings", shape.Name)
	}
	t.Logf("the largest growth over two doublings was %.2fx, from %d repetitions", largest, largestFrom)
	return failures
}

func TestContentRunsFindEveryLogicalStart(t *testing.T) {
	runs := ContentRuns{{2, 4, 3, 6}, {20, 2, 2, 0}, {22, 1, 0, 4}}
	starts, columns := []int{2, 5, 8, 11, 20, 22, 22}, []int{6, 6, 6, 6, 0, 0, 4}
	for query := -1; query <= 25; query++ {
		first := -1
		for index, start := range starts {
			if start >= query && first < 0 {
				first = index
			}
		}
		start, column, found := runs.AtOrAfter(query)
		if found != (first >= 0) || found && (start != starts[first] || column != columns[first]) {
			t.Fatalf("AtOrAfter(%d) = %d/%d/%t, dense index %d", query, start, column, found, first)
		}
	}
	if _, _, found := (ContentRuns(nil)).AtOrAfter(0); found {
		t.Fatal("empty runs answered a start")
	}
}

func TestContentRunsMoveEveryLogicalPlace(t *testing.T) {
	for name, move := range map[string]func(int) int{
		"nonlinear": func(at int) int { return at*at + 7 },
		"interior": func(at int) int {
			if at == 5 {
				return 6
			}
			return at
		},
		"reverse": func(at int) int { return 24 - at },
	} {
		t.Run(name, func(t *testing.T) {
			result := ReadResult{Syntax: &SyntaxNode{From: 0, To: 24, Data: &SyntaxFacts{
				ContentRuns: ContentRuns{{2, 4, 3, 6}, {20, 2, 2, 0}},
			}}}
			result.MovePlaces(move)
			var starts, columns []int
			for _, run := range result.Syntax.Data.ContentRuns {
				for index := range run[1] {
					starts = append(starts, run[0]+index*run[2])
					columns = append(columns, run[3])
				}
			}
			want := []int{move(2), move(5), move(8), move(11), move(20), move(22)}
			if !reflect.DeepEqual(starts, want) || !reflect.DeepEqual(columns, []int{6, 6, 6, 6, 0, 0}) {
				t.Fatalf("mapped starts/columns = %v/%v, want %v/[6 6 6 6 0 0]", starts, columns, want)
			}
			if result.Syntax.From != move(0) || result.Syntax.To != move(24) {
				t.Fatalf("node span = %d:%d", result.Syntax.From, result.Syntax.To)
			}
		})
	}
}
