package pmdoc

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
)

// One paragraph of twelve different words. The agent changes some of them, a page changes OTHER words of the same
// paragraph at the same time, and Yjs merges both. The merge is right if it reads as if both had written one after
// the other. The agent writes in two ways: as main does it, and with one small change for each changed word.
var zzWords = strings.Fields("red fox walks over the old stone bridge near our quiet harbour")

type zzToken struct {
	word  string
	bold  bool
	added bool
}

type zzText struct {
	tokens []zzToken
	split  string // the page pressed Enter before this word
	kind   string
}

func zzStart() zzText {
	text := zzText{kind: "paragraph"}
	for _, word := range zzWords {
		text.tokens = append(text.tokens, zzToken{word: word})
	}
	return text
}

type zzChange struct {
	kind  string
	words map[string]bool // the words it changes; a new word stands before its word and is no change of it
	gap   string          // a new word, or Enter, stands before this word
	make  func(zzText) zzText
}

func zzEach(text zzText, change func(zzToken) []zzToken) zzText {
	var tokens []zzToken
	for _, token := range text.tokens {
		tokens = append(tokens, change(token)...)
	}
	text.tokens = tokens
	return text
}

func zzReplace(with string, words ...string) func(zzText) zzText {
	return func(text zzText) zzText {
		return zzEach(text, func(token zzToken) []zzToken {
			for _, word := range words {
				if token.word == word {
					token.word = with + word[:1] + "q"
				}
			}
			return []zzToken{token}
		})
	}
}

func zzSet(words ...string) map[string]bool {
	set := map[string]bool{}
	for _, word := range words {
		set[word] = true
	}
	return set
}

func zzAgentChanges() []zzChange {
	var all []zzChange
	for i, word := range zzWords {
		all = append(all, zzChange{kind: "1 one word changed", words: zzSet(word), make: zzReplace("wolf", word)})
		all = append(all, zzChange{kind: "6 one word made bold", words: zzSet(word), make: func(text zzText) zzText {
			return zzEach(text, func(token zzToken) []zzToken { token.bold = token.word == word; return []zzToken{token} })
		}})
		all = append(all, zzChange{kind: "5 one word removed", words: zzSet(word), make: func(text zzText) zzText {
			return zzEach(text, func(token zzToken) []zzToken {
				if token.word == word {
					return nil
				}
				return []zzToken{token}
			})
		}})
		if i > 0 {
			all = append(all, zzChange{kind: "4 one word added", words: zzSet(), gap: word, make: func(text zzText) zzText {
				return zzEach(text, func(token zzToken) []zzToken {
					if token.word == word {
						return []zzToken{{word: "tunnel", added: true}, token}
					}
					return []zzToken{token}
				})
			}})
		}
		for _, other := range zzWords[i+1:] {
			all = append(all, zzChange{kind: "2 two words changed in one edit", words: zzSet(word, other), make: zzReplace("wolf", word, other)})
		}
	}
	for first := 0; first < 3; first++ {
		words := []string{}
		for at := first; at < len(zzWords); at += 3 {
			words = append(words, zzWords[at])
		}
		all = append(all, zzChange{kind: "3 every third word changed", words: zzSet(words...), make: zzReplace("wolf", words...)})
	}
	all = append(all,
		zzChange{kind: "7 retype: paragraph to heading", make: func(text zzText) zzText { text.kind = "heading"; return text }},
		zzChange{kind: "8 the paragraph deleted", make: func(text zzText) zzText { text.tokens = nil; return text }})
	return all
}

func zzPageChanges() []zzChange {
	var all []zzChange
	for i, word := range zzWords {
		all = append(all, zzChange{kind: "a letter typed in another word", words: zzSet(word), make: func(text zzText) zzText {
			return zzEach(text, func(token zzToken) []zzToken {
				if token.word == word {
					token.word = word[:1] + "x" + word[1:]
				}
				return []zzToken{token}
			})
		}})
		all = append(all, zzChange{kind: "another word removed", words: zzSet(word), make: func(text zzText) zzText {
			return zzEach(text, func(token zzToken) []zzToken {
				if token.word == word {
					return nil
				}
				return []zzToken{token}
			})
		}})
		if i == 0 {
			continue
		}
		all = append(all, zzChange{kind: "a word typed between two others", words: zzSet(), gap: word, make: func(text zzText) zzText {
			return zzEach(text, func(token zzToken) []zzToken {
				if token.word == word {
					return []zzToken{{word: "zeta", added: true}, token}
				}
				return []zzToken{token}
			})
		}})
		all = append(all, zzChange{kind: "Enter between two others", words: zzSet(), gap: word, make: func(text zzText) zzText { text.split = word; return text }})
	}
	return all
}

// zzApart says whether the page's change neither changes a word of the agent's nor stands directly beside one.
func zzApart(agent, page zzChange) bool {
	for word := range page.words {
		if agent.words[word] {
			return false
		}
	}
	beside := func(gap string, words map[string]bool) bool {
		for i, word := range zzWords {
			if i > 0 && word == gap && (words[word] || words[zzWords[i-1]]) {
				return true
			}
		}
		return false
	}
	if page.gap != "" && (beside(page.gap, agent.words) || page.gap == agent.gap) {
		return false
	}
	return agent.gap == "" || !beside(agent.gap, page.words)
}

func (text zzText) tree(t *testing.T, mint func() string, ids []string) *Node {
	t.Helper()
	paragraphs := [][]zzToken{nil}
	for _, token := range text.tokens {
		if text.split != "" && token.word == text.split {
			paragraphs = append(paragraphs, nil)
		}
		paragraphs[len(paragraphs)-1] = append(paragraphs[len(paragraphs)-1], token)
	}
	blocks := []string{"Before it."}
	for _, tokens := range paragraphs {
		var words []string
		for _, token := range tokens {
			if token.bold {
				words = append(words, "**"+token.word+"**")
				continue
			}
			words = append(words, token.word)
		}
		if len(words) == 0 {
			continue
		}
		block := strings.Join(words, " ")
		if text.kind == "heading" {
			block = "## " + block
		}
		blocks = append(blocks, block)
	}
	blocks = append(blocks, "After it.")
	tree, err := ParseWithBlockIDs(strings.Join(blocks, "\n\n"), mint)
	if err != nil {
		t.Fatal(err)
	}
	if ids != nil {
		tree.Children[0].SetID(ids[0])
		tree.Children[len(tree.Children)-1].SetID(ids[2])
		if len(tree.Children) > 2 {
			tree.Children[1].SetID(ids[1])
		}
	}
	return tree
}

func zzReads(t *testing.T, tree *Node) string {
	t.Helper()
	var out strings.Builder
	for _, block := range tree.Children {
		out.WriteString(block.Type + ":")
		for _, child := range block.Children {
			for _, mark := range child.Marks {
				out.WriteString("<" + mark.Type + ">")
			}
			out.WriteString(child.Text)
			if len(child.Marks) > 0 {
				out.WriteString("</>")
			}
		}
		out.WriteString("\n")
	}
	return out.String()
}

// zzWordByWord writes now over was with one insertion and one deletion for each changed run of words.
func zzWordByWord(txn *crdt.Transaction, text *crdt.YXmlText, was, now string) {
	cut := func(s string) []string {
		var parts []string
		for at, word := range strings.Split(s, " ") {
			if at > 0 {
				parts = append(parts, " ")
			}
			parts = append(parts, word)
		}
		return parts
	}
	a, b := cut(was), cut(now)
	same := make([][]int, len(a)+1)
	for i := range same {
		same[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			same[i][j] = max(same[i+1][j], same[i][j+1])
			if a[i] == b[j] {
				same[i][j] = max(same[i][j], same[i+1][j+1]+1)
			}
		}
	}
	at, i, j := 0, 0, 0
	for i < len(a) || j < len(b) {
		if i < len(a) && j < len(b) && a[i] == b[j] {
			at += len(a[i])
			i, j = i+1, j+1
			continue
		}
		gone, put := "", ""
		for i < len(a) || j < len(b) {
			if i < len(a) && j < len(b) && a[i] == b[j] {
				break
			}
			if j >= len(b) || i < len(a) && same[i+1][j] >= same[i][j+1] {
				gone += a[i]
				i++
				continue
			}
			put += b[j]
			j++
		}
		if put != "" {
			text.Insert(txn, at, put, nil)
		}
		if gone != "" {
			text.Delete(txn, at+len(put), len(gone))
		}
		at += len(put)
	}
}

func TestZZKinds(t *testing.T) {
	began := time.Now()
	next := 0
	mint := func() string { next++; return fmt.Sprintf("b-%08d", next) }
	ids := []string{"b-90000001", "b-90000002", "b-90000003"}
	base := crdt.New(crdt.WithClientID(5))
	start := zzStart().tree(t, mint, ids)
	var failed error
	empty := base.GetXmlFragment("f")
	base.Transact(func(txn *crdt.Transaction) { failed = Update(txn, empty, start) })
	if failed != nil {
		t.Fatal(failed)
	}
	state := crdt.EncodeStateAsUpdateV1(base, nil)
	vector := base.StateVector()
	fork := func(client crdt.ClientID) *crdt.Doc {
		doc := crdt.New(crdt.WithClientID(client))
		if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	textOf := func(doc *crdt.Doc) *crdt.YXmlText {
		return doc.GetXmlFragment("f").Children()[1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	}
	write := func(doc *crdt.Doc, want *Node) {
		fragment := doc.GetXmlFragment("f")
		read, err := Read(fragment)
		if err != nil {
			t.Fatal(err)
		}
		doc.Transact(func(txn *crdt.Transaction) { failed = UpdateHolding(txn, fragment, want, read) })
		if failed != nil {
			t.Fatal(failed)
		}
	}
	plain := func(text zzText) string {
		var words []string
		for _, token := range text.tokens {
			words = append(words, token.word)
		}
		return strings.Join(words, " ")
	}
	type count struct{ pairs, right, gone, mixed int }
	counts, shown := map[string]*count{}, map[string]bool{}
	for _, order := range [][2]crdt.ClientID{{100, 900}, {900, 100}} {
		for _, agent := range zzAgentChanges() {
			for _, way := range []string{"as main writes it", "word by word"} {
				agentText := agent.make(zzStart())
				doc := fork(order[0])
				if way == "as main writes it" {
					write(doc, agentText.tree(t, mint, ids))
				} else {
					if agent.words == nil || strings.Contains(agent.kind, "bold") {
						continue // a change of the block or of a mark has no word to write
					}
					text := textOf(doc)
					doc.Transact(func(txn *crdt.Transaction) { zzWordByWord(txn, text, plain(zzStart()), plain(agentText)) })
				}
				alone, err := Read(doc.GetXmlFragment("f"))
				if err != nil {
					t.Fatal(err)
				}
				if got, want := zzReads(t, alone), zzReads(t, agentText.tree(t, mint, ids)); got != want {
					t.Fatalf("%s %s wrote %q, want %q", agent.kind, way, got, want)
				}
				update := crdt.EncodeStateAsUpdateV1(doc, vector)
				for _, page := range zzPageChanges() {
					if !zzApart(agent, page) {
						continue
					}
					room := fork(order[1])
					pageText := page.make(zzStart())
					before, now := plain(zzStart()), plain(pageText)
					switch {
					case pageText.split != "":
						write(room, pageText.tree(t, mint, ids))
					case len(now) > len(before): // letter by letter
						at := 0
						for at < len(before) && before[at] == now[at] {
							at++
						}
						text := textOf(room)
						for offset, letter := range now[at : at+len(now)-len(before)] {
							room.Transact(func(txn *crdt.Transaction) { text.Insert(txn, at+offset, string(letter), nil) })
						}
					default:
						at := 0
						for at < len(now) && before[at] == now[at] {
							at++
						}
						text := textOf(room)
						room.Transact(func(txn *crdt.Transaction) { text.Delete(txn, at, len(before)-len(now)) })
					}
					if err := crdt.ApplyUpdateV1(room, update, nil); err != nil {
						t.Fatal(err)
					}
					merged, err := Read(room.GetXmlFragment("f"))
					if err != nil {
						t.Fatal(err)
					}
					got := zzReads(t, merged)
					want := zzReads(t, page.make(agentText).tree(t, mint, ids))
					for _, key := range []string{agent.kind + " | " + way + " | all", agent.kind + " | " + way + " | " + page.kind} {
						one := counts[key]
						if one == nil {
							one = &count{}
							counts[key] = one
						}
						one.pairs++
						lost := got == zzReads(t, alone)
						switch {
						case lost:
							one.gone++
						case got == want:
							one.right++
						default:
							one.mixed++
						}
						if (lost || got != want) && !strings.HasSuffix(key, "| all") && !shown[key] {
							shown[key] = true
							fmt.Printf("KIND EXAMPLE | %s | %q | right: %q\n", key, got, want)
						}
					}
				}
			}
		}
	}
	var keys []string
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		one := counts[key]
		fmt.Printf("KIND | %s | pairs %d | right %d | the person's change gone %d | misplaced or mixed %d | wrong %.0f%%\n",
			key, one.pairs, one.right, one.gone, one.mixed, 100*float64(one.pairs-one.right)/float64(one.pairs))
	}
	fmt.Printf("KIND took %s\n", time.Since(began).Round(time.Millisecond))
}
