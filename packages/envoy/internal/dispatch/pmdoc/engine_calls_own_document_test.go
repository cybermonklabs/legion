package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// Writes and reads from many goroutines through the process's engine, each of a document of its
// own, among renders the writer refuses partway, each answer the document its caller gave: a
// render, a parse (twice, the second answered by sharedReads), a write's parse with the read-back
// of its rendering (ParseWritten, which reads with the syntax tree), and a read-back (ReadBack).
// A refused render that left its blocks for the next render of its isolate made a write store
// another caller's text.
func TestConcurrentEngineCallsAmongRefusedRendersEachAnswerTheirOwnDocument(t *testing.T) {
	t.Parallel()
	const goroutines, calls = 8, 30
	var wait sync.WaitGroup
	failures := make(chan error, goroutines)
	for goroutine := range goroutines {
		wait.Go(func() {
			for call := range calls {
				text := fmt.Sprintf("Call %d of goroutine %d.", call, goroutine)
				if err := callsAnswerTheirOwnDocument(text, call%3 == 0); err != nil {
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

// callsAnswerTheirOwnDocument holds each call of the document holding text alone to that
// document. With refused it first renders text ahead of a callout with no block id, which the
// writer refuses once it has written the paragraph.
func callsAnswerTheirOwnDocument(text string, refused bool) error {
	if refused {
		doc := &Node{Type: "doc", Children: []*Node{
			paragraph(text),
			{Type: "callout", Attrs: Attrs{Block: BlockValues{"kind": "note"}}, Children: []*Node{paragraph("No id.")}},
		}}
		if _, err := Render(doc); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `typed block "callout" is missing blockId`) {
			return fmt.Errorf("the render of a callout with no id answered %v", err)
		}
	}
	doc := &Node{Type: "doc", Children: []*Node{paragraph(text)}}
	markdown, err := Render(doc)
	if err != nil {
		return fmt.Errorf("the render answered %w", err)
	}
	if markdown != text+"\n" {
		return fmt.Errorf("the render answered %q", markdown)
	}
	for _, read := range []struct {
		name string
		read func() (*Node, error)
	}{
		{"the parse", func() (*Node, error) { return Parse(markdown) }},
		{"the second parse", func() (*Node, error) { return Parse(markdown) }},
		{"the write's parse", func() (*Node, error) {
			parsed, back, err := ParseWritten(markdown, nil)
			if err == nil && back.Markdown != markdown {
				err = fmt.Errorf("its read-back rendered %q", back.Markdown)
			}
			return parsed, err
		}},
		{"the read-back", func() (*Node, error) { return ReadBack(doc) }},
	} {
		got, err := read.read()
		if err != nil {
			return fmt.Errorf("%s answered %w", read.name, err)
		}
		if held := soleText(got); held != text {
			return fmt.Errorf("%s holds %s", read.name, held)
		}
	}
	return nil
}

// soleText is the text of doc where doc holds one paragraph of one text, and doc's JSON otherwise.
func soleText(doc *Node) string {
	if len(doc.Children) == 1 && doc.Children[0].Type == "paragraph" && len(doc.Children[0].Children) == 1 {
		return doc.Children[0].Children[0].Text
	}
	encoded, err := doc.JSON()
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}
