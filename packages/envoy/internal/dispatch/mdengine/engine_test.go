//go:build cgo

package mdengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fixture is testdata/answers.json, which testdata/gen.ts writes: what the bundle answered under
// Bun for each request, with the block schema installed.
type fixture struct {
	Schema json.RawMessage `json:"schema"`
	Calls  []struct {
		Request json.RawMessage `json:"request"`
		Answer  string          `json:"answer"`
	} `json:"calls"`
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
		return result, ReadResult{Doc: decoded.Doc, Blocks: decoded.Blocks, Syntax: decoded.Syntax, AskBlocks: decoded.AskBlocks, Elements: decoded.Elements}, nil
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
