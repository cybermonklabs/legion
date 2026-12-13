package refs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// twoBuildTexts are documents as the earlier build and this one store them: each spelling pair
// of the stored-compatibility rows, alone, in a quote, in a list item, in a check and in a
// decision, and the documents of this package's tests of another writer's spelling.
func twoBuildTexts() map[string]string {
	pairs := [][2]string{
		{"See [**RFC** [7231]](https://x.test) for details.\n", "See [**RFC** \\[7231\\]](https://x.test) for details.\n"},
		{"Plain &#126;a&#126;&#126; text.\n", "Plain \\~a\\~\\~ text.\n"},
		{"| header |\n| --- |\n| cell |\n", "| header |\n| ------ |\n| cell   |\n"},
		{"- a\n- b\n", "* a\n* b\n"},
		{"first\n\n---\n", "first\n\n***\n"},
		{"x[^f1]\n\n[^f1]: > ```\n    > \n    > ```\n", "x[^f1]\n\n[^f1]: > ```\n    > ```\n"},
		{":::callout{#c kind=\"note\" title=\"\"}\ntext\n:::\n", ":::callout{#c kind=\"note\" title}\ntext\n:::\n"},
		{"Write to [a@b.test](mailto:a@b.test).\n", "Write to <a@b.test>.\n"},
		{"see https://example.com/docs\n", "see <https://example.com/docs>\n"},
		{"> ```\n> a\n> \n> b\n> ```\n", "> ```\n> a\n>\n> b\n> ```\n"},
		{"* [x] P\n\n  more\n  * [x] C\n  * [ ] D\n* [ ] S\n", "* [x] P\n\n  more\n\n  * [x] C\n  * [ ] D\n* [ ] S\n"},
		{"see [https://x.y/a\\<b](https://x.y/a<b)\n", "see [https://x.y/a\\<b](https://x.y/a\\<b)\n"},
	}
	texts := map[string]string{
		"other marker":           otherMarkerDocument,
		"respelled, this build":  "See [**RFC** \\[7231\\]](https://x.test) for details.\n\n| header |\n| ------ |\n| cell   |\n\n* a\n* b\n\nfirst\n\n***\n\nClosing paragraph.\n",
		"respelled, earlier":     "See [**RFC** [7231]](https://x.test) for details.\n\n| header |\n| --- |\n| cell |\n\n- a\n- b\n\nfirst\n\n---\n\nClosing paragraph, reworded.\n",
		"repeated in containers": "- a\n * b\n * c\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n* b\n * c\n:::\n",
	}
	for index, pair := range pairs {
		for spelling, text := range pair {
			body := strings.TrimSuffix(text, "\n")
			name := strings.Join([]string{"compat", string(rune('a' + index)), []string{"earlier", "this"}[spelling]}, " ")
			texts[name] = text + "\nZz qq.\n"
			texts[name+" quoted"] = "> " + strings.ReplaceAll(body, "\n", "\n> ") + "\n"
			texts[name+" listed"] = "- " + strings.ReplaceAll(body, "\n", "\n  ") + "\n"
			texts[name+" checked"] = "::::check{#compat-check surface=\"api\" run=\"compatibility\"}\n" + text +
				"::::\n\n:::check{#sibling surface=\"api\" run=\"compatibility\"}\nSibling before change.\n:::\n"
			texts[name+" decided"] = "::::::::decision{#compat-decision}\n" + text +
				"\nKept content before change.[^keep]\n::::::::\n\n[^keep]: Note.\n\nAn unrelated paragraph.\n"
		}
	}
	return texts
}

// A plan reads a top-level block alone in place of the whole version only where the block starts
// its line and readsAloneAsInPlace admits its text. For every top-level block of every corpus text
// and every two-build text so admitted, the block read alone reads as its slice of the whole
// text's parse, under the same policy: the same nodes with the same fields, each at the same place
// past the block's start. The controls are blocks the rule keeps out, each of which reads
// otherwise alone.
func TestATopLevelBlockReadAloneReadsAsInItsDocument(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no corpus under ../pmdoc/testdata/corpus")
	}
	inputs := twoBuildTexts()
	for _, path := range paths {
		bytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		inputs[filepath.Base(path)] = string(bytes)
	}
	var texts, refused, blocks, indented, unadmitted, admitted int
	for name, markdown := range inputs {
		_, whole, err := pmdoc.ParseRenderingWithSyntax(markdown)
		if err != nil {
			if pmdoc.EngineFailed(err) {
				t.Fatal(err)
			}
			refused++
			continue
		}
		texts++
		for index := range whole.Children {
			top := &whole.Children[index]
			if top.From < 0 || top.To <= top.From {
				continue
			}
			blocks++
			if !startsLine(markdown, top.From) {
				indented++
				continue
			}
			read, err := readAlone(markdown[top.From:top.To])
			if err != nil {
				t.Fatal(err)
			}
			if !read.safe {
				unadmitted++
				continue
			}
			admitted++
			alone, inPlace := spanningNode(read.tree, 0, top.To-top.From), spanningNode(whole, top.From, top.To)
			if alone == nil || inPlace == nil || !sameAt(alone, inPlace, top.From) {
				t.Errorf("%s: %q reads alone as %s, in its text as %s", name, markdown[top.From:top.To], syntaxJSON(alone), syntaxJSON(inPlace))
			}
		}
	}
	t.Logf("texts=%d refused=%d top-level blocks=%d not at a line start=%d not admitted=%d admitted=%d",
		texts, refused, blocks, indented, unadmitted, admitted)
	if admitted == 0 {
		t.Fatal("no block was admitted, so nothing was compared")
	}

	for _, control := range []struct {
		name, markdown string
		indented       bool
	}{
		{name: "an indented list", markdown: "  - a\n  - b\n\nAfter.\n", indented: true},
		{name: "a reference link", markdown: "[a] b\n\n[a]: https://x.test\n"},
		{name: "a footnote call", markdown: "Calls[^1].\n\n[^1]: The note.\n"},
	} {
		_, whole, err := pmdoc.ParseRenderingWithSyntax(control.markdown)
		if err != nil {
			t.Fatalf("%s: %v", control.name, err)
		}
		top := &whole.Children[0]
		read, err := readAlone(control.markdown[top.From:top.To])
		if err != nil {
			t.Fatal(err)
		}
		if admittedHere := startsLine(control.markdown, top.From) && read.safe; admittedHere {
			t.Errorf("%s: %q is admitted to be read alone", control.name, control.markdown[top.From:top.To])
		}
		if startsLine(control.markdown, top.From) == control.indented {
			t.Errorf("%s: %q starts its line: %t", control.name, control.markdown, !control.indented)
		}
		alone, inPlace := spanningNode(read.tree, 0, top.To-top.From), spanningNode(whole, top.From, top.To)
		if alone != nil && inPlace != nil && sameAt(alone, inPlace, top.From) {
			t.Errorf("%s: %q reads alone as in its text, so the rule keeps out nothing that differs", control.name, control.markdown)
		}
	}
}

// sameAt reports whether alone, a node of a block read alone, reads as inPlace, its node in the
// whole text, the block starting at shift there: the same fields and children, each node at its
// place in alone moved by shift.
func sameAt(alone, inPlace *pmdoc.SyntaxNode, shift int) bool {
	at := func(a, b int) bool { return a < 0 && b < 0 || a >= 0 && a+shift == b }
	if !at(alone.From, inPlace.From) || !at(alone.To, inPlace.To) || len(alone.Children) != len(inPlace.Children) {
		return false
	}
	x, y := *alone, *inPlace
	x.From, x.To, x.Data, x.Children = 0, 0, nil, nil
	y.From, y.To, y.Data, y.Children = 0, 0, nil, nil
	if !reflect.DeepEqual(x, y) {
		return false
	}
	for index := range alone.Children {
		if !sameAt(&alone.Children[index], &inPlace.Children[index], shift) {
			return false
		}
	}
	return true
}

func syntaxJSON(node *pmdoc.SyntaxNode) string {
	encoded, err := json.Marshal(node)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}
