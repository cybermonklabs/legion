//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type askEndCase struct {
	name    string
	text    string
	inAsk   []string
	outside []string
}

var askEndCases = []askEndCase{
	{"a plain ask", "Before kittiwake\n:::ask{#q}\nShould the plover nest?\n:::\nAfter guillemot",
		[]string{"plover"}, []string{"kittiwake", "guillemot"}},
	{"a question that quotes a fence in code", "Before kittiwake\n:::ask{#q}\nWrite `:::` to close it, kestrel?\n:::\nAfter guillemot",
		[]string{"kestrel"}, []string{"kittiwake", "guillemot"}},
	{"a question that quotes an opening in code", "Before kittiwake\n:::ask{#q}\nWrite `:::ask{#example}` to ask whether the quillwort holds\n:::\nAfter guillemot",
		[]string{"quillwort"}, []string{"kittiwake", "guillemot"}},
	{"a question that escapes an opening", "Before kittiwake\n:::ask{#q}\nWrite \\:::ask{#example} for the marten\n:::\nAfter guillemot",
		[]string{"marten"}, []string{"kittiwake", "guillemot"}},
	{"a question with colons inside a line", "Before kittiwake\n:::ask{#q}\nIs a ratio of 1::: odd for the heron?\n:::\nAfter guillemot",
		[]string{"heron"}, []string{"kittiwake", "guillemot"}},
	{"an attribute that holds colons", "Before kittiwake\n:::ask{#q urgency=\"high\" answer=\"use ::: for the grebe\"}\nWhich form, egret?\n:::\nAfter guillemot",
		[]string{"grebe", "egret"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a footnote", "Before kittiwake[^n]\n\n[^n]: :::ask{#q}\n    Noted `:::` for the whimbrel?\n    :::\n\nAfter guillemot",
		[]string{"whimbrel"}, []string{"kittiwake", "guillemot"}},
	{"line ends of a lone carriage return", "Before kittiwake\r:::ask{#q}\rLone `:::` for the sandpiper?\r:::\rAfter guillemot",
		[]string{"sandpiper"}, []string{"kittiwake", "guillemot"}},
	{"options and an answer state", "Before kittiwake\n:::ask{#q urgency=\"high\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\"}\nShould we ship the godwit?\n\n- Ship: Release the avocet.\n- Hold: Wait for the curlew.\n:::\nAfter guillemot",
		[]string{"godwit", "avocet", "curlew"}, []string{"kittiwake", "guillemot"}},
	{"two asks", "Before kittiwake\n:::ask{#q}\nOne `:::` for the ibis?\n:::\nBetween puffin\n:::ask{#r}\nTwo for the stilt?\n:::\nAfter guillemot",
		[]string{"ibis", "stilt"}, []string{"kittiwake", "puffin", "guillemot"}},
	{"an ask that opens the text", ":::ask{#q}\nFirst `:::` for the dunlin?\n:::\nAfter guillemot",
		[]string{"dunlin"}, []string{"guillemot"}},
	{"an ask that ends the text", "Before kittiwake\n:::ask{#q}\nLast `:::` for the knot?\n:::",
		[]string{"knot"}, []string{"kittiwake"}},
	{"a longer closing fence", "Before kittiwake\n:::ask{#q}\nA longer close for the ruff?\n:::::\nAfter guillemot",
		[]string{"ruff"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a quote", "Before kittiwake\n\n> :::ask{#q}\n> Quoted `:::` for the turnstone?\n> :::\n\nAfter guillemot",
		[]string{"turnstone"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a list item", "Before kittiwake\n\n- :::ask{#q}\n  Listed `:::` for the phalarope?\n  :::\n\nAfter guillemot",
		[]string{"phalarope"}, []string{"kittiwake", "guillemot"}},
	{"a sentence that quotes an opening", "Write `:::ask{#x}` to open one, says the wren.\nMore of the shrike\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		nil, []string{"wren", "shrike", "rail", "guillemot"}},
	{"an opening in code with no closing line", "Before kittiwake\n\n```\n:::ask{#x}\n```\n\nThe rest of the document about the pipit",
		nil, []string{"kittiwake", "pipit"}},
	{"an opening in code before a block that closes", "Before kittiwake\n\n```\n:::ask{#x}\n```\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		nil, []string{"kittiwake", "rail", "guillemot"}},
	{"a whole ask in code before an ask", "Before kittiwake\n\n~~~\n:::ask{#x}\nAn example for the bunting\n:::\n~~~\n\n:::ask{#q}\nA real `:::` for the linnet?\n:::\n\nAfter guillemot",
		[]string{"linnet"}, []string{"kittiwake", "bunting", "guillemot"}},
	{"a longer fence around a fenced example", "Before kittiwake\n\n````\n```\n:::ask{#x}\n```\n````\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		nil, []string{"kittiwake", "rail", "guillemot"}},
	{"a longer fence that no line closes", "Before kittiwake\n\n````\n```\n:::ask{#x}\nAn example for the bunting\n```\n:::\n\nAfter guillemot",
		nil, []string{"kittiwake", "bunting", "guillemot"}},
	{"a callout after an ask", "Before kittiwake\n:::ask{#q}\nShould the plover nest?\n:::\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		[]string{"plover"}, []string{"kittiwake", "rail", "guillemot"}},
	{"line ends of a carriage return and a line feed", "Before kittiwake\r\n:::ask{#q}\r\nCR `:::` for the redshank?\r\n:::\r\nAfter guillemot",
		[]string{"redshank"}, []string{"kittiwake", "guillemot"}},
	{"a byte order mark", "\uFEFF:::ask{#q}\nMarked `:::` for the greenshank?\n:::\nAfter guillemot",
		[]string{"greenshank"}, []string{"guillemot"}},
}

func askWordsOf(node *pmdoc.Node, inAsk bool, in, out *strings.Builder) {
	if node.Type == "ask" {
		inAsk = true
		for _, value := range node.Attrs.Block {
			fmt.Fprint(in, value, " ")
		}
	}
	into := out
	if inAsk {
		into = in
	}
	into.WriteString(node.Text)
	into.WriteByte(' ')
	for _, child := range node.Children {
		askWordsOf(child, inAsk, in, out)
	}
}

func TestASearchedTextLeavesOutEachAskUpToTheLineThatClosesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, c := range askEndCases {
		doc, err := pmdoc.Parse(strings.ReplaceAll(c.text, "\r\n", "\n"))
		if err != nil {
			t.Fatalf("%s: the parser refuses the text: %v", c.name, err)
		}
		var in, out strings.Builder
		askWordsOf(doc, false, &in, &out)
		for _, word := range c.inAsk {
			if !strings.Contains(in.String(), word) || strings.Contains(out.String(), word) {
				t.Fatalf("%s: the parser does not read %q in an ask alone; in an ask %q, outside %q", c.name, word, in.String(), out.String())
			}
		}
		for _, word := range c.outside {
			if strings.Contains(in.String(), word) || !strings.Contains(out.String(), word) {
				t.Fatalf("%s: the parser does not read %q outside every ask; in an ask %q, outside %q", c.name, word, in.String(), out.String())
			}
		}
		var searched string
		if err := database.Pool.QueryRow(ctx, `select search_document_text($1)`, c.text).Scan(&searched); err != nil {
			t.Fatalf("%s: convert the text: %v", c.name, err)
		}
		for _, word := range c.inAsk {
			if strings.Contains(searched, word) {
				t.Errorf("%s: the searched text keeps %q of an ask: %q", c.name, word, searched)
			}
		}
		for _, word := range c.outside {
			if !strings.Contains(searched, word) {
				t.Errorf("%s: the searched text lost %q, which no ask holds: %q", c.name, word, searched)
			}
		}
	}
}
