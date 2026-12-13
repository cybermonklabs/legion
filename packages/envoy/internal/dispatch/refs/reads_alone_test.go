package refs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// twoBuildTexts are documents as the earlier build and this one store them: each spelling pair
// of the stored-compatibility rows, and an empty attribute quoted and bare, as a browser before
// the one engine wrote it, each alone, in a quote, in a list item, in a check and in a decision,
// and the documents of this package's tests of another writer's spelling.
func twoBuildTexts() map[string]string {
	pairs := [][2]string{
		{"See [**RFC** [7231]](https://x.test) for details.\n", "See [**RFC** \\[7231\\]](https://x.test) for details.\n"},
		{"Plain &#126;a&#126;&#126; text.\n", "Plain \\~a\\~\\~ text.\n"},
		{"| header |\n| --- |\n| cell |\n", "| header |\n| ------ |\n| cell   |\n"},
		{"- a\n- b\n", "- a\n- b\n"},
		{"first\n\n---\n", "first\n\n***\n"},
		{"x[^f1]\n\n[^f1]: > ```\n    > \n    > ```\n", "x[^f1]\n\n[^f1]: > ```\n    > ```\n"},
		{":::callout{#c kind=\"note\" title=\"\"}\ntext\n:::\n", ":::callout{#c kind=\"note\" title}\ntext\n:::\n"},
		{"Write to [a@b.test](mailto:a@b.test).\n", "Write to <a@b.test>.\n"},
		{"see https://example.com/docs\n", "see <https://example.com/docs>\n"},
		{"> ```\n> a\n> \n> b\n> ```\n", "> ```\n> a\n>\n> b\n> ```\n"},
		{"* [x] P\n\n  more\n  * [x] C\n  * [ ] D\n* [ ] S\n", "- [x] P\n\n  more\n\n  - [x] C\n  - [ ] D\n- [ ] S\n"},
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

// A plan reads a top-level block alone in place of the whole version only where the block stands
// alone (standsAlone) and readsAloneAsInPlace admits its text. For every top-level block of every
// corpus text and every two-build text so admitted, the block read alone reads as its slice of the
// whole text's parse, under the same policy: the same nodes with the same fields (sameReading, the
// plan's comparison). One whose read alone spans no node is counted: the plan answers it unknown.
// So is one whose nodes read the same but end elsewhere, which the plan places by its own offsets.
// The controls are blocks the rule keeps out, each of which reads otherwise alone.
func TestATopLevelBlockReadAloneReadsAsInItsDocument(t *testing.T) {
	t.Parallel()
	inputs := narrowReadInputs(t)
	var texts, refused, blocks, notAlone, unadmitted, admitted, unplaced, elsewhere int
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
			if !standsAlone(markdown, top.From) {
				notAlone++
				continue
			}
			read, err := readAlone(markdown[top.From:top.To], strings.Contains(markdown, "]:"))
			if err != nil {
				t.Fatal(err)
			}
			if !read.safe {
				unadmitted++
				continue
			}
			admitted++
			alone, inPlace := spanningNode(read.tree, 1, top.To-top.From+1), spanningNode(whole, top.From, top.To)
			switch {
			case alone == nil:
				unplaced++
			case inPlace == nil || !sameReading(alone, inPlace):
				t.Errorf("%s: %q reads alone as %s, in its text as %s", name, markdown[top.From:top.To], syntaxJSON(alone), syntaxJSON(inPlace))
			case !sameAt(alone, inPlace, top.From-1):
				elsewhere++
			}
		}
	}
	t.Logf("texts=%d refused=%d top-level blocks=%d not standing alone=%d not admitted=%d admitted=%d of which spanning no node=%d, ending elsewhere=%d",
		texts, refused, blocks, notAlone, unadmitted, admitted, unplaced, elsewhere)
	if admitted == 0 {
		t.Fatal("no block was admitted, so nothing was compared")
	}

	for _, control := range []struct {
		name, markdown, block string
		alone                 bool
	}{
		{name: "an indented list", markdown: "  - a\n  - b\n\nAfter.\n", block: "- a"},
		{name: "a list from 2 after indented code and a blank line", markdown: "Text.\n\n    code\n\n2. b\n\nText.\n", block: "2. b"},
		{name: "a document opening a front-matter fence", markdown: "---\n- a\n- b\n", block: "- a"},
		{name: "a footnote call", markdown: "Calls[^1].\n\n[^1]: The note.\n", block: "Calls", alone: true},
	} {
		_, whole, err := pmdoc.ParseRenderingWithSyntax(control.markdown)
		if err != nil {
			t.Fatalf("%s: %v", control.name, err)
		}
		from := strings.Index(control.markdown, control.block)
		var top *pmdoc.SyntaxNode
		for index := range whole.Children {
			if whole.Children[index].From == from {
				top = &whole.Children[index]
			}
		}
		if top == nil {
			t.Fatalf("%s: no top-level block of %q starts at %q: %s", control.name, control.markdown, control.block, syntaxJSON(whole))
		}
		text := control.markdown[top.From:top.To]
		read, err := readAlone(text, strings.Contains(control.markdown, "]:"))
		if err != nil {
			t.Fatal(err)
		}
		if standsAlone(control.markdown, top.From) != control.alone {
			t.Errorf("%s: %q stands alone in %q: %t", control.name, text, control.markdown, !control.alone)
		}
		if standsAlone(control.markdown, top.From) && read.safe {
			t.Errorf("%s: %q is admitted to be read alone", control.name, text)
		}
		alone, inPlace := spanningNode(read.tree, 1, len(text)+1), spanningNode(whole, top.From, top.To)
		if alone != nil && inPlace != nil && sameReading(alone, inPlace) {
			t.Errorf("%s: %q reads alone as in its text, so the rule keeps out nothing that differs", control.name, text)
		}
	}
}

// narrowReadInputs is every corpus text of pmdoc beside every two-build text, by name.
func narrowReadInputs(t *testing.T) map[string]string {
	t.Helper()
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
	return inputs
}

// A plan places each block of a version the way the write path hands them to it: this build's
// rendering of each corpus and two-build text, with its writer's block offsets. Read narrowly, by
// its top-level block's text alone (readNow, and placeEarlier down its row's parents), every block
// the narrow read places at all reads as the whole rendering's parse places it, and a block it
// cannot place is counted, never guessed.
func TestANarrowReadPlacesEachBlockAsTheWholeReadDoes(t *testing.T) {
	t.Parallel()
	var texts, blocks, placedNow, unknownNow, placedEarlier, unknownEarlier int
	for name, input := range narrowReadInputs(t) {
		tree, err := pmdoc.ParseRendering(input)
		if err != nil {
			if pmdoc.EngineFailed(err) {
				t.Fatal(err)
			}
			continue
		}
		pmdoc.EnsureBlockIDs(tree)
		markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
		if err != nil {
			continue
		}
		_, whole, err := pmdoc.ParseRenderingWithSyntax(markdown)
		if err != nil {
			t.Fatalf("%s: this build's rendering %q does not read back: %v", name, markdown, err)
		}
		texts++
		nodes := make([]model.ArtifactBlock, len(offsets))
		for at, offset := range offsets {
			nodes[at] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
		}
		parents := blockParents(nodes)
		rows := make(map[string]storedBlock, len(nodes))
		for at, block := range nodes {
			parent := ""
			if parents[at] >= 0 {
				parent = nodes[parents[at]].ID
			}
			rows[block.ID] = storedBlock{sum: BlockTextSum(markdown[block.From:block.To]), node: "node", parent: parent}
		}
		narrow := newIndexedSource(1, markdown, nil)
		held := newIndexedSource(1, markdown, &SourceSyntax{Markdown: markdown, Tree: whole})
		earlier := map[string]aloneRead{}
		for at, block := range nodes {
			if text := markdown[block.From:block.To]; parents[at] < 0 && standsAloneWherever(markdown, text) {
				read, err := readAlone(text, narrow.definitions)
				if err != nil {
					t.Fatal(err)
				}
				earlier[block.ID] = read
			}
		}
		for at, block := range nodes {
			blocks++
			inPlace := spanningNode(whole, block.From, block.To)
			now, err := readNow(narrow, nodes, parents, at)
			if err != nil {
				t.Fatal(err)
			}
			if now == nil {
				unknownNow++
			} else if placedNow++; inPlace == nil || !sameReading(now, inPlace) {
				t.Errorf("%s: block %d, a %s written %q, reads narrowly as %s, in its rendering as %s",
					name, at, block.Type, markdown[block.From:block.To], syntaxJSON(now), syntaxJSON(inPlace))
			}
			chain, ok := rowChain(rows, block.ID)
			if !ok {
				t.Fatalf("%s: block %d has no chain of parents", name, at)
			}
			placed, _ := placeEarlier(held, nil, rows, chain)
			then, _ := placeEarlier(nil, earlier, rows, chain)
			if then == nil {
				unknownEarlier++
			} else if placedEarlier++; placed == nil || !sameReading(then, placed) {
				t.Errorf("%s: block %d, a %s written %q, is placed narrowly as %s, in the whole parse as %s",
					name, at, block.Type, markdown[block.From:block.To], syntaxJSON(then), syntaxJSON(placed))
			}
		}
	}
	t.Logf("texts=%d blocks=%d now: placed=%d unknown=%d earlier: placed=%d unknown=%d",
		texts, blocks, placedNow, unknownNow, placedEarlier, unknownEarlier)
	if placedNow == 0 || placedEarlier == 0 {
		t.Fatal("the narrow read placed no block, so nothing was compared")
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
