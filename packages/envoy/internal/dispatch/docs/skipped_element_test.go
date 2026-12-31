package docs

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var elementsWithoutText = []struct{ name, markdown, noun, after string }{
	{name: "an image", markdown: "![Chart](https://a.example/chart.png)", noun: "the image"},
	{name: "a footnote reference", markdown: "[^n]", noun: "the footnote reference", after: "\n[^n]: A note.\n"},
	{name: "inline HTML", markdown: "<br>", noun: "the inline HTML"},
}

func TestAFindThatSkipsAnElementWithoutTextIsRefused(t *testing.T) {
	t.Parallel()
	for _, element := range elementsWithoutText {
		for _, test := range []struct{ name, before, after, find, says string }{
			{name: "between two words", before: "We ship alpha ", after: " beta today.\n", find: "alpha beta"},
			{name: "beside no space", before: "We ship alpha", after: "beta today.\n", find: "alpha beta"},
			{name: "over the whole paragraph", before: "We ship alpha ", after: " beta today.\n\nThe end.\n", find: "We ship alpha beta today."},
			{name: "beside a bold span that the find spells", before: "We ship **alpha** ", after: " beta today.\n", find: "**alpha** beta"},
			{name: "beside a bold span that the find crosses", before: "We ship **alpha** ", after: " beta today.\n", find: "alpha beta"},
			{name: "inside a bold span", before: "**We ship alpha ", after: " beta** today.\n", find: "alpha beta"},
			{name: "at the find's first space", before: "We ship alpha ", after: "beta today.\n", find: "  beta"},
			{name: "in a heading", before: "# We ship alpha ", after: " beta\n", find: "# We ship alpha beta"},
			{name: "in a table cell", before: "| Name |\n| --- |\n| alpha ", after: " beta |\n", find: "alpha beta"},
			{name: "beside another that the find names", before: "We ship **alpha** <hr> and ", after: " beta today.\n", find: "**alpha** <hr> and beta"},
			{name: "where the find names another", before: "We ship **alpha** ", after: " beta today.\n", find: "**alpha** ![Old](https://a.example/old.png) beta"},
		} {
			for _, op := range []model.EditOp{{Op: "replace", Find: test.find, With: "gamma"}, {Op: "delete", Find: test.find}} {
				t.Run(element.name+" "+test.name+", "+op.Op, func(t *testing.T) {
					t.Parallel()
					markdown := test.before + element.markdown + test.after + element.after
					tree := parsedTree(t, markdown)
					_, err := applyOperations(tree, []model.EditOp{op})
					var crossed *ErrFindCrossesSpan
					if !errors.As(err, &crossed) || len(crossed.Skipped) != 1 || crossed.Skipped[0].Markdown != element.markdown {
						t.Fatalf("%s %q in %q = %v, want it refused for %s %s", op.Op, op.Find, markdown, err, element.noun, element.markdown)
					}
					if want := element.noun + " \"" + element.markdown + "\""; !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal %q does not say %s", err, want)
					}
				})
			}
		}
	}
}

func TestARefusalNamesEachSkippedElementInShort(t *testing.T) {
	t.Parallel()
	_, err := applyOperations(parsedTree(t, "a ![A](/"+strings.Repeat("x", 2000)+") b <br> c <hr> d <wbr> e ![E](/e) f\n"), []model.EditOp{{Op: "delete", Find: "a b c d e f"}})
	if err == nil {
		t.Fatal("a delete across five elements was taken")
	}
	refusal := err.Error()
	for _, want := range []string{"the image \"![A](/xxx", "x…\", the inline HTML \"<br>\", the inline HTML \"<hr>\" and 2 more between", "would remove them too"} {
		if !strings.Contains(refusal, want) {
			t.Errorf("the refusal %q does not say %q", refusal, want)
		}
	}
	if len(refusal) > 1000 {
		t.Errorf("the refusal takes %d bytes, want the source of the image cut", len(refusal))
	}
}

func TestAFindThatNamesTheElementInItIsTaken(t *testing.T) {
	t.Parallel()
	for _, element := range elementsWithoutText {
		if element.after != "" {
			continue
		}
		for _, find := range []string{"**alpha** " + element.markdown + " beta", "alpha&#32;" + element.markdown + " beta"} {
			markdown := "We ship alpha " + element.markdown + " beta today.\n"
			if strings.HasPrefix(find, "**") {
				markdown = "We ship **alpha** " + element.markdown + " beta today.\n"
			}
			for _, test := range []struct {
				op   model.EditOp
				want string
			}{
				{model.EditOp{Op: "replace", Find: find, With: "gamma"}, "We ship gamma today.\n"},
				{model.EditOp{Op: "delete", Find: find}, "We ship  today.\n"},
			} {
				requireEdited(t, parsedTree(t, markdown), []model.EditOp{test.op}, test.want)
			}
		}
	}
}

func TestADeleteOfAWholeBlockTakesTheElementsInIt(t *testing.T) {
	t.Parallel()
	for _, element := range elementsWithoutText {
		text := "alpha " + element.markdown + " beta"
		tree := parsedTree(t, "First.\n\n"+text+"\n"+element.after)
		requireEdited(t, tree, []model.EditOp{{Op: "delete", Block: tree.Children[1].ID()}}, "First.\n"+element.after)
		requireEdited(t, parsedTree(t, "- First\n- "+text+"\n"+element.after), []model.EditOp{{Op: "delete", Find: "- alpha beta"}}, "- First\n"+element.after)
	}
}

func TestEachWayThatARefusalOfASkippedElementNamesIsTaken(t *testing.T) {
	t.Parallel()
	named := regexp.MustCompile(`block "([^"]+)"`)
	for _, element := range elementsWithoutText {
		for _, place := range []struct {
			name, before, after, rewrite string
			row                          bool
		}{
			{name: "a paragraph", before: "First.\n\n", rewrite: "gamma"},
			{name: "a heading", before: "# ", rewrite: "# gamma"},
			{name: "a list item", before: "- First\n- ", rewrite: "gamma"},
			{name: "a callout", before: ":::callout{#c1 kind=\"note\" title=\"\"}\n", after: "\n:::", rewrite: "gamma"},
			{name: "a table cell", before: "| Name | Size |\n| --- | --- |\n| First | 1 |\n| ", after: " | 2 |", rewrite: "| gamma | 2 |", row: true},
			{name: "a table's header", before: "| ", after: " | Size |\n| --- | --- |\n| First | 1 |", rewrite: "| gamma | Size |\n| --- | --- |\n| First | 1 |"},
		} {
			t.Run(element.name+" in "+place.name, func(t *testing.T) {
				t.Parallel()
				read := func(text string) string { return place.before + text + place.after + "\n" + element.after }
				tree := parsedTree(t, read("alpha "+element.markdown+" beta"))
				_, err := applyOperations(tree, []model.EditOp{{Op: "replace", Find: "alpha beta", With: "gamma"}})
				if err == nil {
					t.Fatal("a replace across the element was taken")
				}
				requireEdited(t, tree, []model.EditOp{{Op: "replace", Find: "alpha", With: "gamma"}, {Op: "replace", Find: "beta", With: "delta"}},
					read("gamma "+element.markdown+" delta"))
				block := named.FindStringSubmatch(err.Error())
				if block == nil {
					t.Fatalf("the refusal %q names no block", err)
				}
				rewrite := []model.EditOp{{Op: "insert", After: "block:" + block[1], Markdown: place.rewrite}, {Op: "delete", Block: block[1]}}
				if place.row {
					if !strings.Contains(err.Error(), "delete_row") {
						t.Fatalf("the refusal %q names no delete_row", err)
					}
					rewrite = []model.EditOp{{Op: "insert", After: "beta", Markdown: place.rewrite}, {Op: "delete_row", Block: block[1], Index: json.RawMessage("1")}}
				}
				requireEdited(t, tree, rewrite, read("gamma"))
			})
		}
	}
}

func parsedTree(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return tree
}

func requireEdited(t *testing.T, tree *pmdoc.Node, ops []model.EditOp, want string) {
	t.Helper()
	batch, err := applyOperations(tree, ops)
	if err != nil {
		t.Fatalf("%+v: %v, want it taken", ops, err)
	}
	if read, err := renderTree(batch.tree); err != nil || read != want {
		t.Fatalf("%+v: the document reads %q (%v), want %q", ops, read, err, want)
	}
}
