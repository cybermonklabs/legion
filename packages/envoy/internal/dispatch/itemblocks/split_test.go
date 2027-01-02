package itemblocks

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func splitOf(t testing.TB, body string) []Block {
	t.Helper()
	blocks, err := Split(t.Context(), nil, body)
	if err != nil {
		t.Fatalf("Split(%q): %v", body, err)
	}
	return blocks
}

type typed struct{ Type, Text string }

func typesAndTexts(t *testing.T, body string, blocks []Block) []typed {
	t.Helper()
	out := make([]typed, len(blocks))
	for index, block := range blocks {
		if block.Text != body[block.From:block.To] {
			t.Errorf("block %d text %q, want body[%d:%d] %q", index, block.Text, block.From, block.To, body[block.From:block.To])
		}
		out[index] = typed{block.Type, block.Text}
	}
	return out
}

func assertSplit(t *testing.T, body string, want []typed) {
	t.Helper()
	if got := typesAndTexts(t, body, splitOf(t, body)); !reflect.DeepEqual(got, want) {
		t.Errorf("Split(%q)\n got: %q\nwant: %q", body, got, want)
	}
}

func TestSplitReadsTopLevelBlocks(t *testing.T) {
	assertSplit(t, "# Plan\n\nFirst.\n\n- a\n- b\n\n```\ncode\n```", []typed{
		{"heading", "# Plan"}, {"paragraph", "First."}, {"bullet_list", "- a\n- b"}, {"code_block", "```\ncode\n```"},
	})
	assertSplit(t, "First.\n\n\tcode\n\nLast.\n", []typed{
		{"paragraph", "First."}, {"code_block", "\tcode"}, {"paragraph", "Last."},
	})
}

func TestSplitFallsBackToBlankLines(t *testing.T) {
	body := "<div>\nx\n</div>\n\nNext."
	if _, err := pmdoc.Parse(body); err == nil {
		t.Fatalf("pmdoc.Parse(%q) accepted the body this test needs refused", body)
	}
	assertSplit(t, body, []typed{{"text", "<div>\nx\n</div>"}, {"text", "Next."}})
	assertSplit(t, "\n\n<div>x</div>\n \t\n\n  indented\nline  \n\n", []typed{{"text", "<div>x</div>"}, {"text", "  indented\nline  "}})
}

func TestSplitReadsCRLFBodies(t *testing.T) {
	assertSplit(t, "First.\r\n\r\n- a\r\n- b\r\n\r\nLast.", []typed{
		{"paragraph", "First."}, {"bullet_list", "- a\r\n- b"}, {"paragraph", "Last."},
	})
	assertSplit(t, "<div>\r\nx\r\n</div>\r\n\r\nNext.", []typed{{"text", "<div>\r\nx\r\n</div>"}, {"text", "Next."}})
}

func TestSplitOfAnEmptyBodyIsNoBlocks(t *testing.T) {
	for _, body := range []string{"", " \n\n\t", "\r\n\r\n"} {
		if blocks := splitOf(t, body); blocks != nil {
			t.Errorf("Split(%q) = %+v, want no blocks", body, blocks)
		}
	}
}

func TestSplitCutsTheBodysByteOrderMarkIntoItsFirstBlock(t *testing.T) {
	refused := "\ufeff<div>\nx\n</div>\n\nNext."
	if _, err := pmdoc.Parse(refused); err == nil {
		t.Fatalf("pmdoc.Parse(%q) accepted the body this test needs refused", refused)
	}
	for _, test := range []struct {
		body string
		want []Block
	}{
		{"\ufeff# Heading\ntext", []Block{
			{Type: "heading", Text: "\ufeff# Heading", From: 0, To: 12},
			{Type: "paragraph", Text: "text", From: 13, To: 17},
		}},
		{"\ufeff# Heading\n\nWords.\n", []Block{
			{Type: "heading", Text: "\ufeff# Heading", From: 0, To: 12},
			{Type: "paragraph", Text: "Words.", From: 14, To: 20},
		}},
		{"\ufeff- a\n- b", []Block{{Type: "bullet_list", Text: "\ufeff- a\n- b", From: 0, To: 10}}},
		{"\ufeff---\ntitle: x\n---\nBody.", []Block{
			{Type: "frontmatter", Text: "\ufeff---\ntitle: x\n---", From: 0, To: 19},
			{Type: "paragraph", Text: "Body.", From: 20, To: 25},
		}},
		{"\ufeff\ufeff# H", []Block{{Type: "paragraph", Text: "\ufeff\ufeff# H", From: 0, To: 9}}},
		{"\ufeff \n\n", []Block{{Type: "text", Text: "\ufeff ", From: 0, To: 4}}},
		{refused, []Block{
			{Type: "text", Text: "\ufeff<div>\nx\n</div>", From: 0, To: 17},
			{Type: "text", Text: "Next.", From: 19, To: 24},
		}},
		{"Intro\n\n\ufeff# x\n", []Block{
			{Type: "paragraph", Text: "Intro", From: 0, To: 5},
			{Type: "paragraph", Text: "\ufeff# x", From: 7, To: 13},
		}},
		{"\n\n\ufeffx", []Block{{Type: "paragraph", Text: "\ufeffx", From: 2, To: 6}}},
	} {
		for index := range test.want {
			test.want[index].Hash = Hash(test.want[index].Text)
		}
		if got := splitOf(t, test.body); !reflect.DeepEqual(got, test.want) {
			t.Errorf("Split(%q)\n got: %+v\nwant: %+v", test.body, got, test.want)
		}
	}
}

func TestSplitKeepsTheTextAsWritten(t *testing.T) {
	table := "| a | b |\n|---|---|\n| 1 |"
	list := "- x\n  2. y"
	body := table + "\n\n" + list
	doc, err := pmdoc.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := pmdoc.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered, table) || strings.Contains(rendered, list) {
		t.Fatalf("pmdoc.Render(%q) = %q, which no longer rewrites the table and the list this test needs", body, rendered)
	}
	assertSplit(t, body, []typed{{"table", table}, {"bullet_list", list}})
}

func TestABodyThatNothingReadsIsNeitherDividedNorPassed(t *testing.T) {
	texts := doctext.NewTexts(doctexttest.Failing(doctext.ErrLimit))
	if blocks, err := Split(t.Context(), texts, "Words."); blocks != nil || !errors.Is(err, doctext.ErrNoAnswer) {
		t.Errorf("Split = %+v, %v; want ErrNoAnswer and no blocks", blocks, err)
	}
	if err := Check(t.Context(), texts, "body", "Words."); !errors.Is(err, doctext.ErrNoAnswer) {
		t.Errorf("Check = %v, want ErrNoAnswer", err)
	}
	if err := CheckDecisionBlocks(t.Context(), texts, "body", theAsk); !errors.Is(err, doctext.ErrNoAnswer) {
		t.Errorf("CheckDecisionBlocks = %v, want ErrNoAnswer", err)
	}
}

func TestHashReadsCRLFAsLF(t *testing.T) {
	if Hash("- a\r\n- b") != Hash("- a\n- b") {
		t.Error("a CR LF block hashes apart from its LF twin")
	}
	if Hash("a\rb") == Hash("a\nb") {
		t.Error("a lone carriage return hashes as a line feed")
	}
	if got, want := Hash(""), "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"; got != want {
		t.Errorf("Hash(\"\") = %s, want the SHA-256 of nothing, %s", got, want)
	}
}

func FuzzSplit(f *testing.F) {
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil {
		f.Fatal(err)
	}
	if len(paths) == 0 {
		f.Fatal("no corpus under ../pmdoc/testdata/corpus")
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(string(body))
		f.Add(strings.ReplaceAll(string(body), "\n", "\r\n"))
	}
	f.Add("")
	f.Add("<div>\n\n</div>\r\n \t\r\n x")
	f.Fuzz(func(t *testing.T, body string) {
		to := 0
		for index, block := range splitOf(t, body) {
			if block.From < to || block.To <= block.From || block.To > len(body) {
				t.Fatalf("block %d spans [%d, %d) after %d in a body of %d bytes", index, block.From, block.To, to, len(body))
			}
			if block.Text != body[block.From:block.To] {
				t.Fatalf("block %d text %q, want body[%d:%d] %q", index, block.Text, block.From, block.To, body[block.From:block.To])
			}
			to = block.To
		}
	})
}
