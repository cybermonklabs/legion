//go:build testhooks && !race

package docs

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The rule under test. A unit is one character with the marks it carries. The marks that the server
// itself places (comments, suggestions, questions) are left out.
type zzUnit struct {
	char  rune
	marks string
}

func zzMarks(marks []pmdoc.Mark) string {
	var names []string
	for _, mark := range marks {
		if strings.HasPrefix(mark.Type, "proof") || mark.Type == "dispatchAsk" {
			continue
		}
		names = append(names, fmt.Sprintf("%s%+v", mark.Type, mark.Attrs))
	}
	sort.Strings(names)
	return strings.Join(names, "|")
}

// zzPart is one run of neighbouring texts, which is one Yjs text, or one other child.
type zzPart struct {
	text bool
	unit []zzUnit
	node *pmdoc.Node
}

func zzParts(node *pmdoc.Node) []zzPart {
	var parts []zzPart
	for _, child := range node.Children {
		if child.Type != "text" {
			parts = append(parts, zzPart{node: child})
			continue
		}
		if len(parts) == 0 || !parts[len(parts)-1].text {
			parts = append(parts, zzPart{text: true})
		}
		at := &parts[len(parts)-1]
		marks := zzMarks(child.Marks)
		for _, char := range child.Text {
			at.unit = append(at.unit, zzUnit{char, marks})
		}
	}
	return parts
}

func zzSameUnits(a, b []zzUnit) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func zzWordChar(unit zzUnit) bool {
	return unicode.IsLetter(unit.char) || unicode.IsNumber(unit.char) || unicode.IsMark(unit.char)
}

// zzRange is the part of was that differs in now, widened to whole words. slide takes the widest range that the
// change can have where neighbouring characters are equal.
func zzRange(was, now []zzUnit, slide, words bool) (from, to int) {
	start := 0
	for start < len(was) && start < len(now) && was[start] == now[start] {
		start++
	}
	end := 0
	for end < len(was) && end < len(now) && was[len(was)-1-end] == now[len(now)-1-end] {
		end++
	}
	if slide {
		from, to = min(start, len(was)-end), max(start, len(was)-end)
	} else {
		end = min(end, len(was)-start, len(now)-start)
		from, to = start, len(was)-end
	}
	if !words {
		return from, to
	}
	// A range that begins or ends at a word takes that whole word.
	for from > 0 && zzWordChar(was[from-1]) {
		from--
	}
	for to < len(was) && zzWordChar(was[to]) {
		to++
	}
	return from, to
}

type zzJudge struct {
	words  bool // ranges take whole words
	merged bool // the merged block is compared with the merge that the rule expects
	slide  bool
}

func zzOwnAttrs(node *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: node.Type, Attrs: node.Attrs}
}

// stands judges one block: was at the write's read, agent as the write left it, room as it stands beside the
// write, merged as Yjs merges both.
func (j zzJudge) stands(was, agent, room, merged *pmdoc.Node) (bool, string) {
	same := func(a, b *pmdoc.Node) bool { return a.EqualWithBlockIDs(b) }
	if agent == was || same(was, agent) {
		return !j.merged || same(merged, room), "merge differs from the room's block"
	}
	if same(was, room) {
		return !j.merged || same(merged, agent), "merge differs from the agent's block"
	}
	own := [4]*pmdoc.Node{zzOwnAttrs(was), zzOwnAttrs(agent), zzOwnAttrs(room), zzOwnAttrs(merged)}
	expected := own[1]
	if same(own[0], own[1]) {
		expected = own[2]
	} else if !same(own[0], own[2]) {
		return false, "both changed the block's type or attributes"
	}
	if j.merged && !same(expected, own[3]) {
		return false, "merged attributes differ"
	}
	w, a, r, m := zzParts(was), zzParts(agent), zzParts(room), zzParts(merged)
	if len(w) != len(a) || len(w) != len(r) {
		return false, "a part was added or removed"
	}
	if j.merged && len(w) != len(m) {
		return false, "merged parts differ"
	}
	for index := range w {
		if w[index].text != a[index].text || w[index].text != r[index].text {
			return false, "a part changed its kind"
		}
		if j.merged && w[index].text != m[index].text {
			return false, "a merged part has another kind"
		}
		if !w[index].text {
			into := w[index].node
			if j.merged {
				into = m[index].node
			}
			if ok, why := j.stands(w[index].node, a[index].node, r[index].node, into); !ok {
				return false, why
			}
			continue
		}
		now := r[index].unit
		switch {
		case zzSameUnits(w[index].unit, a[index].unit):
		case zzSameUnits(w[index].unit, r[index].unit):
			now = a[index].unit
		default:
			aFrom, aTo := zzRange(w[index].unit, a[index].unit, true, j.words)
			rFrom, rTo := zzRange(w[index].unit, r[index].unit, j.slide, j.words)
			if aFrom <= rTo && rFrom <= aTo {
				return false, "the same or touching words"
			}
			// Put the agent's exact change into the room's text.
			from, to := zzRange(w[index].unit, a[index].unit, false, false)
			put := a[index].unit[from : len(a[index].unit)-(len(w[index].unit)-to)]
			shift := 0
			if rTo <= aFrom {
				shift = len(r[index].unit) - len(w[index].unit)
			}
			now = append(append(append([]zzUnit{}, r[index].unit[:from+shift]...), put...), r[index].unit[to+shift:]...)
		}
		if j.merged && !zzSameUnits(now, m[index].unit) {
			return false, "the merged text is another"
		}
	}
	return true, ""
}

type zzState struct {
	ids    []crdt.ID
	blocks map[crdt.ID]*pmdoc.Node
}

func zzStateOf(t *testing.T, doc *crdt.Doc) (zzState, error) {
	tree, err := treeOf(doc)
	if err != nil {
		return zzState{}, err
	}
	state := zzState{blocks: map[crdt.ID]*pmdoc.Node{}}
	doc.GetXmlFragment(fragmentName).EachChildItem(func(id crdt.ID, _ uint64, deleted bool) bool {
		if !deleted {
			state.ids = append(state.ids, id)
		}
		return true
	})
	if len(state.ids) != len(tree.Children) {
		return zzState{}, fmt.Errorf("%d items, %d blocks", len(state.ids), len(tree.Children))
	}
	for index, id := range state.ids {
		state.blocks[id] = tree.Children[index]
	}
	return state, nil
}

func zzSameIDs(a, b []crdt.ID) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func (j zzJudge) document(was, agent, room, merged zzState) (bool, string) {
	if !zzSameIDs(was.ids, agent.ids) && !zzSameIDs(was.ids, room.ids) {
		return false, "both changed the list of blocks"
	}
	for _, id := range was.ids {
		before, wrote, stood, now := was.blocks[id], agent.blocks[id], room.blocks[id], merged.blocks[id]
		if wrote != nil && wrote.EqualWithBlockIDs(before) {
			continue
		}
		if wrote == nil {
			if stood != nil && !stood.EqualWithBlockIDs(before) {
				return false, "the agent removed a block that the room changed"
			}
			continue
		}
		if stood == nil {
			return false, "the room removed a block that the agent changed"
		}
		if now == nil {
			if j.merged {
				return false, "the merge lost the block"
			}
			now = wrote
		}
		if ok, why := j.stands(before, wrote, stood, now); !ok {
			return false, why
		}
	}
	return true, ""
}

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
		letter := index < len(text) && zzWordChar(zzUnit{char: rune(text[index])})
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

func zzAllWords(state zzState) map[string]bool {
	words := map[string]bool{}
	for _, block := range state.blocks {
		for _, parent := range zzTextHolders(block) {
			for _, part := range zzParts(parent) {
				if !part.text {
					continue
				}
				var text strings.Builder
				for _, unit := range part.unit {
					text.WriteRune(unit.char)
				}
				for _, at := range zzWordsOf(text.String()) {
					words[text.String()[at[0]:at[1]]] = true
				}
			}
		}
	}
	return words
}

func zzTextHolders(node *pmdoc.Node) []*pmdoc.Node {
	var out []*pmdoc.Node
	for _, child := range node.Children {
		if child.Type == "text" {
			out = append(out, node)
			break
		}
	}
	for _, child := range node.Children {
		if child.Type != "text" {
			out = append(out, zzTextHolders(child)...)
		}
	}
	return out
}

func zzForkOf(t *testing.T, state []byte, client crdt.ClientID) *crdt.Doc {
	doc := crdt.New(crdt.WithClientID(client))
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestZZWords(t *testing.T) {
	random := rand.New(rand.NewSource(7430))
	next := 0
	mint := func() string { next++; return fmt.Sprintf("b-%08d", next) }
	judges := []struct {
		name string
		zzJudge
	}{
		{"ranges", zzJudge{slide: true}},
		{"ranges of whole words", zzJudge{slide: true, words: true}},
		{"whole words, true place only", zzJudge{words: true}},
		{"whole words and the merge compared", zzJudge{slide: true, words: true, merged: true}},
	}
	type count struct{ accepted, otherMerge, newWord int }
	counts := make([]count, len(judges))
	refusedWell, refusedAll, pairs, same, differ, skipped := 0, 0, 0, 0, 0, 0
	reasons, caught, shown := map[string]int{}, map[string]int{}, map[string]int{}
	strict := judges[3]
	began := time.Now()
	told := began
	for pairs < 60_000 && time.Since(began) < 4*time.Minute {
		if time.Since(told) > 20*time.Second {
			told = time.Now()
			fmt.Printf("WORDS | so far %d pairs, %d skipped, accepted %+v\n", pairs, skipped, counts)
		}
		kind := zzKinds[random.Intn(len(zzKinds))]
		tree, err := pmdoc.ParseWithBlockIDs("Before aa.\n\n"+kind.markdown+"\n\nAfter ab.", mint)
		if err != nil {
			t.Fatal(err)
		}
		base, err := encodeDocumentTree(tree)
		if err != nil {
			t.Fatal(err)
		}
		agentClient, pageClient := crdt.ClientID(1000+random.Intn(1000)), crdt.ClientID(1000+random.Intn(1000))
		if agentClient == pageClient {
			continue
		}
		origin := zzForkOf(t, base, 5)
		vector := origin.StateVector()
		was, err := zzStateOf(t, origin)
		if err != nil {
			t.Fatal(err)
		}
		read, err := treeOf(origin)
		if err != nil {
			t.Fatal(err)
		}
		want := read.Clone()
		did := zzTreeChange(random, want, 1, mint, []string{"wolf", "tunnel", "aab", "a", "foxes"})
		if did != "" && random.Intn(5) == 0 {
			if more := zzTreeChange(random, want, min(1, len(want.Children)-1), mint, []string{"wolf", "aa"}); more != "" {
				did += " + " + more
			}
		}
		if did == "" || want.Validate() != nil || want.EqualWithBlockIDs(read) {
			skipped++
			continue
		}
		// The write through a copy, as main does it, and the same write inside Speculate on the document itself.
		fork := zzForkOf(t, base, agentClient)
		var failed error
		forked, original := fork.GetXmlFragment(fragmentName), origin.GetXmlFragment(fragmentName)
		fork.Transact(func(txn *crdt.Transaction) {
			failed = pmdoc.UpdateHolding(txn, forked, want, read)
		})
		if failed != nil {
			skipped++
			continue
		}
		update := crdt.EncodeStateAsUpdateV1(fork, vector)
		before := crdt.EncodeStateAsUpdateV1(origin, nil)
		direct, err := origin.Speculate(agentClient, nil, func(txn *crdt.Transaction) error {
			return pmdoc.UpdateHolding(txn, original, want, read)
		})
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(direct, update) && bytes.Equal(before, crdt.EncodeStateAsUpdateV1(origin, nil)) {
			same++
		} else {
			differ++
			if differ <= 5 {
				fmt.Printf("WORDS | SPECULATE DIFFERS | %s | %s\n", kind.name, did)
			}
		}
		agent, err := zzStateOf(t, fork)
		if err != nil {
			t.Fatal(err)
		}
		room := zzForkOf(t, base, pageClient)
		person := zzPageChange(random, room, 1, mint)
		if person != "" && random.Intn(5) == 0 && len(room.GetXmlFragment(fragmentName).Children()) > 1 {
			if more := zzPageChange(random, room, 1, mint); more != "" {
				person += " + " + more
			}
		}
		if person == "" {
			skipped++
			continue
		}
		stood, err := zzStateOf(t, room)
		if err != nil {
			skipped++
			continue
		}
		if err := crdt.ApplyUpdateV1(room, update, nil); err != nil {
			t.Fatal(err)
		}
		merged, err := zzStateOf(t, room)
		if err != nil {
			skipped++
			continue
		}
		pairs++
		known := zzAllWords(agent)
		for word := range zzAllWords(stood) {
			known[word] = true
		}
		newWord := ""
		for word := range zzAllWords(merged) {
			if !known[word] {
				newWord = word
			}
		}
		exact, why := strict.document(was, agent, stood, merged)
		for index, judge := range judges {
			ok, _ := judge.document(was, agent, stood, merged)
			if !ok {
				continue
			}
			counts[index].accepted++
			if newWord != "" {
				counts[index].newWord++
				key := judge.name + " | " + person
				if shown[key] < 2 {
					shown[key]++
					fmt.Printf("WORDS | NEW WORD %q | %s | %s | agent: %s | page: %s\n", newWord, judge.name, kind.name, did, person)
				}
			}
			if !exact {
				counts[index].otherMerge++
				if index == 1 {
					caught[why+" | "+person]++
				}
			}
		}
		if !exact {
			refusedAll++
			reasons[why]++
			if newWord == "" {
				refusedWell++
			}
		}
	}
	fmt.Printf("WORDS | pairs %d, skipped %d, %s\n", pairs, skipped, time.Since(began).Round(time.Second))
	fmt.Printf("WORDS | the write inside Speculate: %d the same bytes and the document unchanged, %d not\n", same, differ)
	for index, judge := range judges {
		fmt.Printf("WORDS | judge %-36s | accepts %d | of these the merge is another than expected %d | of these a word that nobody wrote %d\n", judge.name, counts[index].accepted, counts[index].otherMerge, counts[index].newWord)
	}
	fmt.Printf("WORDS | the last judge refuses %d, of which %d hold no word that nobody wrote\n", refusedAll, refusedWell)
	for _, one := range []struct {
		name  string
		table map[string]int
	}{{"refused because", reasons}, {"only the comparison of the merge catches", caught}} {
		var keys []string
		for key := range one.table {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Printf("WORDS | %s | %s | %d\n", one.name, key, one.table[key])
		}
	}
}

// TestZZCommitTime measures the time that no check covers: from the last check before the COMMIT to the moment when
// the edit stands in the open document.
func TestZZCommitTime(t *testing.T) {
	for _, size := range []int{100 << 10, 1 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			service, _, _, id := newPreloadService(t, proseMarkdown(t, size))
			service.srv.RoomIdleTimeout = heldRoomIdleTimeout
			_ = newRoomPeer(t, service, id, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
			live := service.srv.GetDoc(id)
			if live == nil {
				t.Fatal("the document is closed")
			}
			for n := 1; n <= 8; n++ {
				loaded, err := loadEdit(context.Background(), service, id)
				if err != nil {
					t.Fatal(err)
				}
				began := time.Now()
				var read, versioned, checked, committed, shown time.Time
				service.afterForkRead = func(string) {
					if read.IsZero() {
						read = time.Now()
					}
				}
				service.beforePublish = func(*liveWrite) { committed = time.Now() }
				stop := live.OnUpdate(func([]byte, any) {
					if shown.IsZero() {
						shown = time.Now()
					}
				})
				tx, err := service.store.Pool.Begin(loaded)
				if err != nil {
					t.Fatal(err)
				}
				joined, ledger := service.Join(loaded, tx)
				phrase := fmt.Sprintf("Paragraph %d holds", 5+n*17)
				if _, err := service.ApplyOps(joined, id, []model.EditOp{{Op: "replace", Find: phrase, With: phrase + " again"}}, preloadedAgent, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := service.SnapshotVersion(joined, id, preloadedAgent); err != nil {
					t.Fatal(err)
				}
				versioned = time.Now()
				if err := ledger.Commit(store.WithCommitCheck(loaded, func() error { checked = time.Now(); return nil })); err != nil {
					t.Fatal(err)
				}
				stop()
				ledger.Discard()
				_ = tx.Rollback(context.Background())
				service.afterForkRead, service.beforePublish = nil, nil
				ms := func(from, to time.Time) float64 { return float64(to.Sub(from).Microseconds()) / 1000 }
				fmt.Printf("TIME | %7d bytes | #%d | begin to read %.2f ms | read to version %.2f | version to last check %.2f | last check to committed %.2f | committed to shown %.2f\n",
					size, n, ms(began, read), ms(read, versioned), ms(versioned, checked), ms(checked, committed), ms(committed, shown))
			}
		})
	}
}
