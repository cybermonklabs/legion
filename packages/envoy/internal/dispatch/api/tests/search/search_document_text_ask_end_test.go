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
	{"a question that quotes a line of colons", "Before kittiwake\n:::ask{#q}\nWhat about this example?\n> :::\nDoes the quillwort hold?\n:::\nAfter guillemot",
		[]string{"quillwort"}, []string{"kittiwake", "guillemot"}},
	{"an ask of four colons around a reading", "Before kittiwake\n::::ask{#q}\nShould the quillwort ship?\n\n:::reading{#g1}\nThe agent reads the sandwort as a yes.\n:::\n::::\nAfter guillemot",
		[]string{"quillwort", "sandwort"}, []string{"kittiwake", "guillemot"}},
	{"an ask of five colons around a reading of four", "Before kittiwake\n:::::ask{#q}\nFive for the teal?\n\n::::reading{#g1}\nThe agent reads the pintail as a no.\n::::\n:::::\nAfter guillemot",
		[]string{"teal", "pintail"}, []string{"kittiwake", "guillemot"}},
	{"an ask of four colons closed by five", "Before kittiwake\n::::ask{#q}\nA longer close for the smew?\n:::::\nAfter guillemot",
		[]string{"smew"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a list item in a quote", "Before kittiwake\n\n> - :::ask{#q}\n>   Listed `:::` for the stint?\n>   :::\n\nAfter guillemot",
		[]string{"stint"}, []string{"kittiwake", "guillemot"}},
	{"a quoted ask before a callout", "Before kittiwake\n\n> :::ask{#q}\n> Quoted for the wigeon?\n> :::\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		[]string{"wigeon"}, []string{"kittiwake", "rail", "guillemot"}},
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

// TestATextCutShortLeavesOutTheAskThatTheCutLeavesOpen: search_document_cut ends a text longer than
// its bound with lines that close any ask the cut leaves open, so search_document_text takes out all
// of it, in a quote or not, whatever its colons and line ends, and code stays code. A text within
// the bound is its own cut.
func TestATextCutShortLeavesOutTheAskThatTheCutLeavesOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	question := "Does the quillwort hold " + strings.Repeat("quillwort ", 40)
	cases := []struct{ name, text, keeps, leaves string }{
		{"an ask", "Before kittiwake\n:::ask{#q urgency=\"med\"}\n" + question, "kittiwake", "quillwort"},
		{"an ask of four colons", "Before kittiwake\n::::ask{#q urgency=\"med\"}\nWhat?\n:::\n" + question, "kittiwake", "quillwort"},
		{"an ask of six colons", "Before kittiwake\n::::::ask{#q urgency=\"med\"}\nWhat?\n::::\n" + question, "kittiwake", "quillwort"},
		{"an ask in a quote", "Before kittiwake\n\n> :::ask{#q urgency=\"med\"}\n> " + question, "kittiwake", "quillwort"},
		{"an ask in a list item in a quote", "Before kittiwake\n\n> - :::ask{#q urgency=\"med\"}\n>   " + question, "kittiwake", "quillwort"},
		{"an ask in a list item", "Before kittiwake\n\n- :::ask{#q urgency=\"med\"}\n  " + question, "kittiwake", "quillwort"},
		{"an ask in a footnote", "Before kittiwake[^n]\n\n[^n]: :::ask{#q urgency=\"med\"}\n    " + question, "kittiwake", "quillwort"},
		{"an opening cut in its attributes", "Before kittiwake\n:::ask{#q urgency=\"med\" note=\"" + question, "kittiwake", "quillwort"},
		{"line ends of a carriage return and a line feed", "Before kittiwake\r\n:::ask{#q urgency=\"med\"}\r\n" + question + "\r", "kittiwake", "quillwort"},
		{"line ends of a lone carriage return", "Before kittiwake\r:::ask{#q urgency=\"med\"}\r" + question, "kittiwake", "quillwort"},
		{"a byte order mark", "\uFEFF:::ask{#q urgency=\"med\"}\n" + question, "", "quillwort"},
		{"an ask after one that closes", "Before kittiwake\n:::ask{#a}\nFirst for the plover?\n:::\nBetween guillemot\n:::ask{#q urgency=\"med\"}\n" + question, "guillemot", "quillwort"},
		{"an opening in code", "Before kittiwake\n\n```\n:::ask{#x}\n" + question, "quillwort", ""},
	}
	for _, c := range cases {
		chars := len(c.text) - 20
		var cut, open, whole string
		if err := database.Pool.QueryRow(ctx, `select search_document_text(search_document_cut($1, $2)), search_document_text(left($1, $2)), search_document_cut($1, $3)`,
			c.text, chars, len(c.text)).Scan(&cut, &open, &whole); err != nil {
			t.Fatalf("%s: cut the text: %v", c.name, err)
		}
		if !strings.Contains(cut, c.keeps) || c.leaves != "" && (strings.Contains(cut, c.leaves) || strings.Contains(cut, "urgency")) {
			t.Errorf("%s: the cut text reads %q, want %q and nothing of the ask", c.name, cut, c.keeps)
		}
		if c.leaves != "" && !strings.Contains(open, c.leaves) {
			t.Errorf("%s: the text cut with no closing lines reads %q, so the ask shows no need of them", c.name, open)
		}
		if whole != c.text {
			t.Errorf("%s: a bound of the text's length cuts it to %q", c.name, whole)
		}
	}
}
