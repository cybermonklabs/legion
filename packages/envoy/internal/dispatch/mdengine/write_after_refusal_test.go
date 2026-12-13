//go:build cgo

package mdengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// paragraphJSON is a paragraph holding text, as a document's JSON holds it.
func paragraphJSON(text string) map[string]any {
	return map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}}
}

func documentJSON(blocks ...map[string]any) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"type": "doc", "content": blocks})
}

// refusedDocument is a paragraph holding text, then a callout with no block id, which the writer
// refuses once it has written the paragraph: the callout's opening line has no id to write.
func refusedDocument(text string) (json.RawMessage, error) {
	return documentJSON(paragraphJSON(text), map[string]any{
		"type": "callout", "attrs": map[string]any{"kind": "note"}, "content": []any{paragraphJSON("No id.")},
	})
}

func isMissingBlockID(err error) bool {
	var thrown *ScriptError
	return errors.As(err, &thrown) && thrown.Message == `typed block "callout" is missing blockId`
}

// syntaxText is the characters of every text of node's tree, in document order.
func syntaxText(node *SyntaxNode) string {
	var text strings.Builder
	var visit func(node *SyntaxNode)
	visit = func(node *SyntaxNode) {
		if node.Type == "text" && node.Value != nil {
			text.WriteString(*node.Value)
		}
		for index := range node.Children {
			visit(&node.Children[index])
		}
	}
	if node != nil {
		visit(node)
	}
	return text.String()
}

// A write the writer refuses after it has written a block leaves nothing in its isolate for the
// isolate's next write, which answers its own document's Markdown and not the refused document's
// blocks ahead of it.
func TestAWriteAfterAWriteRefusedPartwayAnswersItsOwnDocument(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1}, f.Schema)
	ctx := context.Background()
	refused, err := refusedDocument("Written before the refusal.")
	if err != nil {
		t.Fatal(err)
	}
	next, err := documentJSON(paragraphJSON("The next write."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Write(ctx, refused); !isMissingBlockID(err) {
		t.Fatalf("the write of a callout with no id answered %v, want the writer's refusal of its missing blockId", err)
	}
	written, err := engine.Write(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if written.Markdown != "The next write.\n" {
		t.Fatalf("the write after the refused write answered %q, want %q", written.Markdown, "The next write.\n")
	}
}

// Calls from eight goroutines on four isolates, each call with a document of its own, among
// writes the writer refuses partway and strict reads the reader refuses, each answer the document
// they sent: a write, a strict read of its Markdown back, and the same read with the syntax tree.
func TestConcurrentCallsAmongRefusalsEachAnswerTheirOwnDocument(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 4}, f.Schema)
	const goroutines, calls = 8, 40
	var wait sync.WaitGroup
	failures := make(chan error, goroutines)
	for goroutine := range goroutines {
		wait.Go(func() {
			for call := range calls {
				text := fmt.Sprintf("Call %d of goroutine %d.", call, goroutine)
				if err := answersItsOwnDocument(engine, text, call%3 == 0); err != nil {
					failures <- fmt.Errorf("%s %w", text, err)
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

// answersItsOwnDocument holds each call of the document holding text alone to that document. With
// refusals it first makes a write of text ahead of a callout with no id, and a strict read of text
// ahead of a leaf directive, each of which the engine refuses partway.
func answersItsOwnDocument(engine *Engine, text string, refusals bool) error {
	ctx := context.Background()
	if refusals {
		refused, err := refusedDocument(text)
		if err != nil {
			return err
		}
		if _, err := engine.Write(ctx, refused); !isMissingBlockID(err) {
			return fmt.Errorf("the write of a callout with no id answered %v", err)
		}
		var refusal *Refusal
		if _, err := engine.Read(ctx, text+"\n\n::leaf\n", strictPolicy, false); !errors.As(err, &refusal) {
			return fmt.Errorf("the strict read of a leaf directive answered %v, want a *Refusal", err)
		}
	}
	doc, err := documentJSON(paragraphJSON(text))
	if err != nil {
		return err
	}
	written, err := engine.Write(ctx, doc)
	if err != nil {
		return fmt.Errorf("the write answered %w", err)
	}
	if written.Markdown != text+"\n" {
		return fmt.Errorf("the write answered %q", written.Markdown)
	}
	want := fmt.Sprintf("doc(paragraph(%q))", text)
	for _, syntax := range []bool{false, true} {
		read, err := engine.Read(ctx, written.Markdown, strictPolicy, syntax)
		if err != nil {
			return fmt.Errorf("the read with syntax %t answered %w", syntax, err)
		}
		var outline docOutline
		if err := json.Unmarshal(read.Doc, &outline); err != nil {
			return err
		}
		if got := outline.String(); got != want {
			return fmt.Errorf("the read with syntax %t answered %.300s", syntax, got)
		}
		if got := syntaxText(read.Syntax); syntax && got != text {
			return fmt.Errorf("the read's syntax tree holds the text %q", got)
		}
	}
	return nil
}
