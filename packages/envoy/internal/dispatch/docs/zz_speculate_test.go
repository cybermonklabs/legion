//go:build testhooks && !race

package docs

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
	"time"
	"unicode"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestZZSpeculate writes the same random change through a copy, as main does it, and inside Speculate on the document
// itself. A twin gets the same changes of the page and no Speculate. After every step the document and its twin must
// encode alike.
func TestZZSpeculate(t *testing.T) {
	random := rand.New(rand.NewSource(7430))
	words := []string{"wolf", "tunnel", "aab", "a", "foxes"}
	documents, steps, typed, otherBytes, moved := 0, 0, 0, 0, 0
	did := map[string]int{}
	began := time.Now()
	for time.Since(began) < 3*time.Minute && steps < 100_000 {
		next := 0
		mint := func() string { next++; return fmt.Sprintf("b-%08d", next) }
		kind := zzKinds[random.Intn(len(zzKinds))]
		tree, err := pmdoc.ParseWithBlockIDs("Before aa.\n\n"+kind.markdown+"\n\nAfter ab.", mint)
		if err != nil {
			t.Fatal(err)
		}
		base, err := encodeDocumentTree(tree)
		if err != nil {
			t.Fatal(err)
		}
		origin, twin := zzForkOf(t, base, 5000), zzForkOf(t, base, 5000)
		documents++
		for range 40 {
			fragment := origin.GetXmlFragment(fragmentName)
			if random.Intn(3) == 0 && len(fragment.Children()) > 0 {
				seed, from, target := random.Int63(), next, random.Intn(len(fragment.Children()))
				name := zzPageChange(rand.New(rand.NewSource(seed)), origin, target, mint)
				next = from
				if other := zzPageChange(rand.New(rand.NewSource(seed)), twin, target, mint); other != name {
					t.Fatalf("the page's change is %q, and on the twin %q", name, other)
				}
				typed++
			}
			read, err := treeOf(origin)
			if err != nil || len(read.Children) == 0 {
				break
			}
			want := read.Clone()
			change := zzTreeChange(random, want, random.Intn(len(want.Children)), mint, words)
			if change == "" || want.Validate() != nil || want.EqualWithBlockIDs(read) {
				continue
			}
			before := crdt.EncodeStateAsUpdateV1(origin, nil)
			client := crdt.ClientID(1000 + random.Intn(1000))
			if random.Intn(2) == 0 {
				client += 8000
			}
			var fork *crdt.Doc
			origin.View(func(view *crdt.ApplyView) { fork = view.Clone(forkOptions(client)...) })
			var copied []byte
			stop := fork.OnUpdate(func(update []byte, _ any) { copied = append([]byte(nil), update...) })
			forked := fork.GetXmlFragment(fragmentName)
			var failed error
			fork.Transact(func(txn *crdt.Transaction) { failed = pmdoc.UpdateHolding(txn, forked, want, read) })
			stop()
			direct, err := origin.Speculate(client, nil, func(txn *crdt.Transaction) error {
				return pmdoc.UpdateHolding(txn, fragment, want, read)
			})
			if (failed == nil) != (err == nil) {
				t.Fatalf("%s %s: through the copy %v, inside Speculate %v", kind.name, change, failed, err)
			}
			steps++
			did[change]++
			if failed == nil && !bytes.Equal(direct, copied) {
				if otherBytes++; otherBytes <= 8 {
					fmt.Printf("SPEC | OTHER BYTES | %s | %s | %d by the copy, %d inside Speculate\n", kind.name, change, len(copied), len(direct))
				}
			}
			after := crdt.EncodeStateAsUpdateV1(origin, nil)
			if !bytes.Equal(before, after) || !bytes.Equal(after, crdt.EncodeStateAsUpdateV1(twin, nil)) || origin.StructCount() != twin.StructCount() {
				if moved++; moved <= 8 {
					fmt.Printf("SPEC | THE DOCUMENT MOVED | %s | %s | as before %t, %d structs, its twin %d\n", kind.name, change, bytes.Equal(before, after), origin.StructCount(), twin.StructCount())
				}
				break
			}
		}
	}
	fmt.Printf("SPEC | %d documents, %d steps, %d changes of the page between them, %s\n", documents, steps, typed, time.Since(began).Round(time.Second))
	fmt.Printf("SPEC | other bytes than through the copy: %d | the document or its count of structs not as before, or not as its twin: %d\n", otherBytes, moved)
	fmt.Printf("SPEC | kinds of changes: %v\n", did)
}

func zzWordChar(char rune) bool { return unicode.IsLetter(char) || unicode.IsNumber(char) }

var zzKinds = []struct{ name, markdown string }{
	{"paragraph", "Aa aa red fox walks over aa old bridge aab ab. A second one **stays bold** here, aa aa."},
	{"link", "See [the plan aa](https://example.org/a) and then walk on aa to the aab *end of it* now."},
	{"heading", "## Title aa ab words of it"},
	{"list", "- first aa item here\n- second ab item here\n- third one aa"},
	{"table", "| a aa | b ab | c |\n| --- | --- | --- |\n| one aa bb | two | three |\n| four | five ab cc | six |"},
	{"code", "```go\nfunc aa() {}\nreturn ab aa\n```"},
	{"quote", "> Quoted aa words ab\n>\n> Another aa line"},
	{"tasks", "- [ ] open aa task\n- [x] done ab task"},
}

func zzTextNodes(node *pmdoc.Node) []*pmdoc.Node {
	if node.Type == "text" {
		return []*pmdoc.Node{node}
	}
	var out []*pmdoc.Node
	for _, child := range node.Children {
		out = append(out, zzTextNodes(child)...)
	}
	return out
}

func zzParents(node *pmdoc.Node, kind string) []*pmdoc.Node {
	var out []*pmdoc.Node
	if node.Type == kind {
		out = append(out, node)
	}
	for _, child := range node.Children {
		out = append(out, zzParents(child, kind)...)
	}
	return out
}

func zzWordsOf(text string) [][2]int {
	var words [][2]int
	start := -1
	for index := 0; index <= len(text); index++ {
		letter := index < len(text) && zzWordChar(rune(text[index]))
		if letter && start < 0 {
			start = index
		}
		if !letter && start >= 0 {
			words = append(words, [2]int{start, index})
			start = -1
		}
	}
	return words
}

var zzMarkOf = func(markdown string) []pmdoc.Mark {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		panic(err)
	}
	return zzTextNodes(tree)[0].Marks
}

func zzSplitMark(tree *pmdoc.Node, node *pmdoc.Node, from, to int, marks []pmdoc.Mark) bool {
	var walk func(parent *pmdoc.Node) bool
	walk = func(parent *pmdoc.Node) bool {
		for index, child := range parent.Children {
			if child == node {
				if parent.Type == "code_block" || len(node.Marks) > 0 {
					return false
				}
				var parts []*pmdoc.Node
				if from > 0 {
					parts = append(parts, &pmdoc.Node{Type: "text", Text: node.Text[:from]})
				}
				parts = append(parts, &pmdoc.Node{Type: "text", Text: node.Text[from:to], Marks: marks})
				if to < len(node.Text) {
					parts = append(parts, &pmdoc.Node{Type: "text", Text: node.Text[to:]})
				}
				parent.Children = append(append(append([]*pmdoc.Node{}, parent.Children[:index]...), parts...), parent.Children[index+1:]...)
				return true
			}
			if walk(child) {
				return true
			}
		}
		return false
	}
	return walk(tree)
}

// zzTreeChange makes one change of the kind an agent's edit or a page's command makes. It answers its name, or ""
// where the block takes no such change.
func zzTreeChange(random *rand.Rand, tree *pmdoc.Node, target int, mint func() string, words []string) string {
	block := tree.Children[target]
	texts := zzTextNodes(block)
	pick := func() (*pmdoc.Node, [2]int, bool) {
		if len(texts) == 0 {
			return nil, [2]int{}, false
		}
		node := texts[random.Intn(len(texts))]
		found := zzWordsOf(node.Text)
		if len(found) == 0 {
			return nil, [2]int{}, false
		}
		return node, found[random.Intn(len(found))], true
	}
	word := words[random.Intn(len(words))]
	switch choice := random.Intn(18); choice {
	case 0, 1, 2, 3, 4:
		node, at, ok := pick()
		if !ok {
			return ""
		}
		node.Text = node.Text[:at[0]] + word + node.Text[at[1]:]
		return "word replaced"
	case 5, 6:
		node, at, ok := pick()
		if !ok {
			return ""
		}
		node.Text = node.Text[:at[0]] + word + " " + node.Text[at[0]:]
		return "word added"
	case 7:
		node, at, ok := pick()
		if !ok || at[1] >= len(node.Text) || at[0] == 0 {
			return ""
		}
		node.Text = node.Text[:at[0]] + node.Text[at[1]+1:]
		return "word removed"
	case 8:
		node, at, ok := pick()
		if !ok {
			return ""
		}
		node.Text = node.Text[:at[1]] + "s" + node.Text[at[1]:]
		return "letter added to a word"
	case 9:
		node, at, ok := pick()
		if !ok {
			return ""
		}
		other := zzWordsOf(node.Text)
		last := other[len(other)-1]
		if last[0] <= at[0] {
			return ""
		}
		node.Text = node.Text[:at[0]] + word + node.Text[at[1]:last[0]] + word + node.Text[last[1]:]
		return "two words replaced"
	case 10, 11:
		node, at, ok := pick()
		marks := zzMarkOf("**x**")
		name := "word made bold"
		if choice == 11 {
			marks, name = zzMarkOf("[x](https://example.org/b)"), "word made a link"
		}
		if !ok || !zzSplitMark(tree, node, at[0], at[1], marks) {
			return ""
		}
		return name
	case 12:
		lists := append(zzParents(block, "bullet_list"), zzParents(block, "ordered_list")...)
		if len(lists) == 0 || len(lists[0].Children) < 2 {
			return ""
		}
		list := lists[0]
		at := random.Intn(len(list.Children))
		if random.Intn(2) == 0 {
			list.Children = append(append([]*pmdoc.Node{}, list.Children[:at]...), list.Children[at+1:]...)
			return "list item removed"
		}
		added := list.Children[at].Clone()
		zzFresh(added, mint)
		zzTextNodes(added)[0].Text = word
		list.Children = append(append(append([]*pmdoc.Node{}, list.Children[:at]...), added), list.Children[at:]...)
		return "list item added"
	case 13, 14:
		tables := zzParents(block, "table")
		if len(tables) == 0 {
			return ""
		}
		table := tables[0]
		if choice == 13 {
			at := 1 + random.Intn(len(table.Children)-1)
			if random.Intn(2) == 0 && len(table.Children) > 2 {
				table.Children = append(append([]*pmdoc.Node{}, table.Children[:at]...), table.Children[at+1:]...)
				return "row removed"
			}
			added := table.Children[at].Clone()
			zzFresh(added, mint)
			table.Children = append(append(append([]*pmdoc.Node{}, table.Children[:at]...), added), table.Children[at:]...)
			return "row added"
		}
		at := random.Intn(len(table.Children[0].Children))
		remove := random.Intn(2) == 0
		for _, row := range table.Children {
			if remove {
				row.Children = append(append([]*pmdoc.Node{}, row.Children[:at]...), row.Children[at+1:]...)
				continue
			}
			added := row.Children[at].Clone()
			zzFresh(added, mint)
			row.Children = append(append(append([]*pmdoc.Node{}, row.Children[:at]...), added), row.Children[at:]...)
		}
		if remove {
			return "column removed"
		}
		return "column added"
	case 15:
		if block.Type != "heading" && block.Type != "paragraph" {
			return ""
		}
		other, err := pmdoc.Parse([]string{"# x", "### x", "x"}[random.Intn(3)])
		if err != nil {
			panic(err)
		}
		changed := &pmdoc.Node{Type: other.Children[0].Type, Attrs: other.Children[0].Attrs, Children: block.Children}
		changed.SetID(block.ID())
		tree.Children[target] = changed
		return "kind or level of the block changed"
	case 16:
		tree.Children = append(append([]*pmdoc.Node{}, tree.Children[:target]...), tree.Children[target+1:]...)
		return "block removed"
	default:
		added, err := pmdoc.ParseWithBlockIDs("A new "+word+" paragraph.", mint)
		if err != nil {
			panic(err)
		}
		at := random.Intn(len(tree.Children) + 1)
		tree.Children = append(append(append([]*pmdoc.Node{}, tree.Children[:at]...), added.Children...), tree.Children[at:]...)
		return "block added"
	}
}

func zzFresh(node *pmdoc.Node, mint func() string) {
	if node.ID() != "" {
		node.SetID(mint())
	}
	for _, child := range node.Children {
		zzFresh(child, mint)
	}
}

func zzLiveTexts(element crdt.XMLNode) []*crdt.YXmlText {
	switch node := element.(type) {
	case *crdt.YXmlText:
		return []*crdt.YXmlText{node}
	case *crdt.YXmlElement:
		var out []*crdt.YXmlText
		for _, child := range node.Children() {
			out = append(out, zzLiveTexts(child)...)
		}
		return out
	}
	return nil
}

// zzPageChange is what a person does in the page: typing letter by letter, deleting, and undoing a deletion.
func zzPageChange(random *rand.Rand, doc *crdt.Doc, target int, mint func() string) string {
	fragment := doc.GetXmlFragment(fragmentName)
	if random.Intn(3) == 0 {
		tree, err := treeOf(doc)
		if err != nil {
			panic(err)
		}
		want := tree.Clone()
		name := zzTreeChange(random, want, target, mint, []string{"hare", "aab", "a", "grove", "wolf"})
		if name == "" || want.Validate() != nil {
			return ""
		}
		var failed error
		doc.Transact(func(txn *crdt.Transaction) { failed = pmdoc.Update(txn, fragment, want) })
		if failed != nil {
			panic(failed)
		}
		return name
	}
	texts := zzLiveTexts(fragment.Children()[target])
	if len(texts) == 0 {
		return ""
	}
	text := texts[random.Intn(len(texts))]
	length := text.Len()
	if length == 0 {
		return ""
	}
	switch random.Intn(5) {
	case 0, 1, 2:
		at := random.Intn(length + 1)
		typed := []string{"a", "aa", "ab ", " typed", "x", "zz zz", "a a"}[random.Intn(7)]
		for offset, letter := range typed {
			doc.Transact(func(txn *crdt.Transaction) { text.Insert(txn, at+offset, string(letter), nil) })
		}
		return "typed"
	case 3:
		at := random.Intn(length)
		count := min(1+random.Intn(8), length-at)
		doc.Transact(func(txn *crdt.Transaction) { text.Delete(txn, at, count) })
		return "deleted"
	default:
		at := random.Intn(length)
		count := min(1+random.Intn(12), length-at)
		undo := crdt.NewUndoManager(doc, []crdt.SharedType{fragment})
		defer undo.Destroy()
		doc.Transact(func(txn *crdt.Transaction) { text.Delete(txn, at, count) })
		if !undo.Undo() {
			return ""
		}
		return "deleted and undone"
	}
}

func zzForkOf(t *testing.T, state []byte, client crdt.ClientID) *crdt.Doc {
	doc := crdt.New(crdt.WithClientID(client))
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatal(err)
	}
	return doc
}
