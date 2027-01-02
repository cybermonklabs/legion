//go:build editorengine

package editorengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const endingCode = `
;{
  const { call } = dispatchEngine;
  const { push } = Array.prototype;
  const endings = {
    "an error": () => { throw new Error("ended in the middle"); },
    "no end": () => { for (;;); },
    "a full memory": () => { const held = []; for (let at = 0; ; at++) held[at] = Array(1000).fill(at); },
  };
  let pushes = 0;
  let last = 0;
  let end;
  Array.prototype.push = function (...items) {
    pushes += 1;
    if (pushes === last) end();
    return push.apply(this, items);
  };
  dispatchEngine.call = (asked) => {
    if (asked === "how many pushes") return pushes + "";
    const [, ending, place, request] = /^(?:([a-z ]+) (\d+)\n)?(.*)$/s.exec(asked);
    end = endings[ending];
    last = Number(place ?? 0);
    pushes = 0;
    return call(request);
  };
}`

const marker = "heron"

const markedText = `# heron

> heron **heron _heron_ heron** <span data-dispatch="ask" data-id="heron-a" data-by="user:heron">heron **heron [heron](https://heron.test) heron** _heron_ heron</span> heron
>
> 1. heron
>
>    - heron _heron_
>
>      :::callout{kind="note" title="heron"}
>      heron **heron**
>      :::
>
> 2. heron

| heron | heron |
| :--- | ---: |
| heron | **heron** |
`

const markedLine = `heron **heron _heron_** <span data-dispatch="ask" data-id="heron-b" data-by="user:heron">heron **heron** heron</span> heron`

var ordinaryTexts = []string{
	`Some *plain* words with <span data-dispatch="ask" data-id="own-a" data-by="user:own">an **ask**</span> in them.

- one
- two

  1. three

     :::callout{kind="note"}
     Inside.
     :::`,
	`> **Bold** words.
>
> - below

| a | b |
| :--- | ---: |
| 1 | *2* |`,
}

var ordinaryLines = []string{
	`Some *plain* words with <span data-dispatch="ask" data-id="own-b" data-by="user:own">an ask</span> in them.`,
	"Other **bold** words and `code`.",
}

const unknownBlock = "> heron\n>\n> - heron\n>\n>   :::nothing{#heron-c}\n>   heron\n>   :::"

type operation struct {
	marked   string
	refused  []string
	ordinary []string
}

func object(t *testing.T, members map[string]any) string {
	t.Helper()
	written, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return string(written)
}

func operationsOf(t *testing.T, ask func(request string) string) map[string]operation {
	t.Helper()
	read := func(markdown string, ids ...string) string {
		return object(t, map[string]any{"op": "read", "markdown": markdown, "ids": ids})
	}
	tree := func(markdown string, ids ...string) (doc json.RawMessage, first json.RawMessage) {
		var answer struct {
			Doc json.RawMessage `json:"doc"`
		}
		var blocks struct {
			Content []json.RawMessage `json:"content"`
		}
		given := ask(read(markdown, ids...))
		if err := errors.Join(json.Unmarshal([]byte(given), &answer), json.Unmarshal(answer.Doc, &blocks)); err != nil || len(blocks.Content) == 0 {
			t.Fatalf("the text %.200q has no tree: %v in %.600s", markdown, err, given)
		}
		return answer.Doc, blocks.Content[0]
	}
	write := func(doc json.RawMessage) string { return object(t, map[string]any{"op": "write", "doc": doc}) }
	upload := func(ids []string, texts ...string) string {
		parts := make([]map[string]any, len(texts))
		for index, text := range texts {
			parts[index] = map[string]any{"markdown": text, "opens": index == 0, "whole": true}
		}
		return object(t, map[string]any{"op": "upload", "ids": ids, "parts": parts})
	}
	change := func(op string, at int, with string, lines ...string) string {
		blocks := make([]map[string]any, len(lines))
		for index, line := range lines {
			_, block := tree(line)
			blocks[index] = map[string]any{"block": block, "markdown": line, "changes": []map[string]any{{"from": at, "to": at, "with": with}}}
		}
		return object(t, map[string]any{"op": op, "blocks": blocks})
	}
	each := func(given []string, request func(string) string) []string {
		requests := make([]string, len(given))
		for index, text := range given {
			requests[index] = request(text)
		}
		return requests
	}
	marked, _ := tree(markedText, "heron-1")
	unnamed := json.RawMessage(strings.ReplaceAll(string(marked), `"blockId":"heron-1"`, `"blockId":null`))
	return map[string]operation{
		"read": {
			marked:   read(markedText, "heron-1"),
			refused:  []string{read(markedText), read(unknownBlock)},
			ordinary: each(ordinaryTexts, func(text string) string { return read(text, "own-1") }),
		},
		"write": {
			marked:  write(marked),
			refused: []string{write(unnamed)},
			ordinary: each(ordinaryTexts, func(text string) string {
				doc, _ := tree(text, "own-1")
				return write(doc)
			}),
		},
		"upload": {
			marked:   upload([]string{"heron-1"}, markedText, markedLine),
			refused:  []string{upload([]string{"heron-1"}, markedText, unknownBlock), upload(nil, markedText)},
			ordinary: each(ordinaryTexts, func(text string) string { return upload([]string{"own-1"}, text) }),
		},
		"edit blocks": {
			marked:   change("edit blocks", 1, "heron *heron* ", markedLine, markedLine),
			refused:  []string{change("edit blocks", 1, "heron\n\n> heron", markedLine)},
			ordinary: each(ordinaryLines, func(line string) string { return change("edit blocks", 1, "more *new* ", line) }),
		},
		"upload blocks": {
			marked:   change("upload blocks", 0, "heron *heron* ", markedLine, markedLine),
			refused:  []string{change("upload blocks", 0, unknownBlock+"\n\n", markedLine)},
			ordinary: each(ordinaryLines, func(line string) string { return change("upload blocks", 0, "more *new* ", line) }),
		},
	}
}

func isRefusal(answer string, err error) bool {
	return err == nil && strings.HasPrefix(answer, `{"error"`)
}

func endsWith(want error) func(string, error) bool {
	return func(_ string, err error) bool { return errors.Is(err, want) }
}

func tracesOfEarlierRequests(t *testing.T, code string) map[string]string {
	t.Helper()
	engine, err := newEngine(Config{Instances: 1}, code+endingCode, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	acquire := func() *instance {
		inst, err := engine.acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return inst
	}
	throughCall := func(request string) (string, error) { return engine.Call(t.Context(), []byte(request)) }
	fresh := func(request string) string {
		engine.replace(acquire(), func() {})
		answer, err := throughCall(request)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	operations := operationsOf(t, func(request string) string {
		answer, err := throughCall(request)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	})
	var ordinary []exchange
	for name, operation := range operations {
		for _, request := range operation.ordinary {
			answer := fresh(request)
			if isRefusal(answer, nil) || strings.Contains(answer, marker) {
				t.Fatalf("%s: the ordinary request %.300s answers %.600s", name, request, answer)
			}
			ordinary = append(ordinary, exchange{Request: request, Answer: answer})
		}
	}
	if len(ordinary) != 10 {
		t.Fatalf("there are %d ordinary requests", len(ordinary))
	}

	traces := map[string]string{}
	for name, operation := range operations {
		look := func(after string, call func(request string) (string, error)) {
			for _, next := range ordinary {
				if answer, err := call(next.Request); traces[name] == "" && (err != nil || answer != next.Answer) {
					traces[name] = fmt.Sprintf("after %s the request %.300s\nanswers %.900s, %v\nand in a new instance %.900s", after, next.Request, answer, err, next.Answer)
				}
			}
		}
		inst := acquire()
		inTheSame := func(request string) (string, error) { return inst.call(t.Context(), DefaultCPULimit, request) }
		takeAStopThatCameTwice := func() { _, _ = inTheSame("how many pushes") }
		if answer, err := inTheSame(operation.marked); err != nil || isRefusal(answer, err) || !strings.Contains(answer, marker) {
			t.Fatalf("%s: the marked request answers %.600s, %v", name, answer, err)
		}
		counted, err := inTheSame("how many pushes")
		var pushes int
		if _, scanned := fmt.Sscan(counted, &pushes); errors.Join(err, scanned) != nil || pushes < 100 {
			t.Fatalf("%s: the marked request makes %q pushes, %v", name, counted, err)
		}
		look("an answer", inTheSame)
		for _, request := range operation.refused {
			if answer, err := inTheSame(request); !isRefusal(answer, err) {
				t.Fatalf("%s: the request %.300s is not refused: %.600s, %v", name, request, answer, err)
			}
			look("a refusal", inTheSame)
		}
		inTheMiddle := func(ending string, part, parts int) string {
			return fmt.Sprintf("%s %d\n%s", ending, pushes*part/(parts+1), operation.marked)
		}
		for _, end := range []struct {
			name, ending string
			parts        int
			limit, abort time.Duration
			ended        func(string, error) bool
		}{
			{"an error", "an error", 24, DefaultCPULimit, time.Minute, isRefusal},
			{"a timeout", "no end", 4, 50 * time.Millisecond, time.Minute, endsWith(ErrCPULimit)},
			{"an abort", "no end", 4, DefaultCPULimit, 50 * time.Millisecond, endsWith(context.DeadlineExceeded)},
		} {
			for part := range end.parts {
				ctx, cancel := context.WithTimeout(t.Context(), end.abort)
				answer, err := inst.call(ctx, end.limit, inTheMiddle(end.ending, part+1, end.parts))
				cancel()
				if !end.ended(answer, err) {
					t.Fatalf("%s: %s in part %d of %d answers %.600s, %v", name, end.name, part+1, end.parts, answer, err)
				}
				if err != nil {
					takeAStopThatCameTwice()
				}
				look(fmt.Sprintf("%s in part %d of %d", end.name, part+1, end.parts), inTheSame)
			}
		}
		engine.put(inst)
		if answer, err := throughCall(inTheMiddle("a full memory", 1, 1)); !errors.Is(err, ErrMemoryLimit) {
			t.Fatalf("%s: a full memory answers %.600s, %v", name, answer, err)
		}
		look("a full memory", throughCall)
	}
	return traces
}

func TestAnAnswerDependsOnItsRequestAlone(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	for name, trace := range tracesOfEarlierRequests(t, bundle.Code) {
		t.Errorf("%s: %s", name, trace)
	}
}

func TestAStateThatOutlivesItsCallShowsInALaterAnswer(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	kept, err := os.ReadFile("kept_state/engine.js")
	if err != nil {
		t.Fatal(err)
	}
	traces := tracesOfEarlierRequests(t, string(kept))
	for _, name := range []string{"read", "write", "upload", "edit blocks", "upload blocks"} {
		if !strings.Contains(traces[name], marker) {
			t.Errorf("%s: with a state that outlives its call, no later answer holds a word of an earlier request: %s", name, traces[name])
		}
	}
}
