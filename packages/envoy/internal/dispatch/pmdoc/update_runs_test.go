package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func trialText(doc *crdt.Doc) *crdt.YXmlText {
	return doc.GetXmlFragment("prosemirror").Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
}

// TestUpdateWritesEachRunWithItsMarks holds the form that a rewrite has in a document's history.
// The next rewrite deletes this text, and a compaction can merge the deleted items of one writer
// only where their clocks follow each other as they stand in the text.
func TestUpdateWritesEachRunWithItsMarks(t *testing.T) {
	t.Parallel()
	comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:alice")}}}
	commented := func(markdown, words string) *Node {
		tree := parseTrialText(t, markdown)
		letters := lettersOf(tree.Children[0])
		var plain strings.Builder
		for _, letter := range letters {
			plain.WriteRune(letter.letter)
		}
		from := strings.Index(plain.String(), words)
		for at := from; at < from+len(words); at++ {
			letters[at].marks = append(slices.Clone(letters[at].marks), comment)
		}
		tree.Children[0].Children = runsOf(letters)
		return tree
	}
	was := commented("Plan old words, `code`, [link](https://e.test/a) and **bold kept** end.", "words, code")
	want := commented("Plan **new** text `typed` [there](https://e.test/b) as **b kept** end.", "text typed")

	const server = crdt.ClientID(1000)
	state := crdt.EncodeStateAsUpdateV1(writeTrialTree(t, nil, 7, was), nil)
	page := trialDocument(t, state, 1)
	update := crdt.EncodeStateAsUpdateV1(writeTrialTree(t, state, server, want), page.StateVector())
	if err := crdt.ApplyUpdateV1(page, update, nil); err != nil {
		t.Fatal(err)
	}
	if !readTrialTree(t, page).EqualWithBlockIDs(asStored(t, want)) {
		t.Fatal("a page reads the write as another document")
	}

	var written []*crdt.Item
	ended := false
	for item := yTextStart(trialText(page)); item != nil; item = item.Right {
		if item.ID.Client != server {
			ended = len(written) > 0
			continue
		}
		if ended {
			t.Errorf("%T of the write stands behind an item of the old text that follows the new text's start", item.Content)
		}
		written = append(written, item)
	}
	slices.SortFunc(written, func(a, b *crdt.Item) int { return int(a.ID.Clock) - int(b.ID.Clock) })
	marks := map[string]bool{}
	var runs []string
	for _, item := range written {
		switch content := item.Content.(type) {
		case *crdt.ContentFormat:
			key, _, _ := strings.Cut(content.Key, "--")
			marks[key] = content.Val != nil
		case *crdt.ContentString:
			var on []string
			for key, set := range marks {
				if set {
					on = append(on, key)
				}
			}
			slices.Sort(on)
			runs = append(runs, fmt.Sprintf("%q %v", content.Str, on))
		}
	}
	wantRuns := []string{
		`"new" [strong]`, `" " []`, `"text " [proofComment]`, `"typed" [inlineCode proofComment]`,
		`" " []`, `"there" [link]`, `" as " []`, `"b" [strong]`,
	}
	if !slices.Equal(runs, wantRuns) {
		t.Errorf("the write holds the runs\n  %s\nwant\n  %s", strings.Join(runs, "\n  "), strings.Join(wantRuns, "\n  "))
	}
}

// TestAWordTypedAtAnEdgeStandsOutsideTheNewText rewrites one place again and again, because each
// rewrite can leave marks there that cover nothing. The next one must go past all of them before it
// writes its first run: the runs otherwise stand on both sides of such a mark, and so does a word
// that a page typed there meanwhile.
// An explicitly marked page insertion can pass the first marker and anchor before the next one,
// even when a page insertion that inherits its marks would stop before both.
func TestAWordTypedAtAnEdgeStandsOutsideTheNewText(t *testing.T) {
	t.Parallel()
	t.Run("typing with one of two marks", func(t *testing.T) {
		t.Parallel()
		const server = crdt.ClientID(1_000_000)
		was := parseTrialText(t, "aa **_old_** zz")
		want := parseTrialText(t, "aa xx**yy** zz")
		emphasis := parseTrialText(t, "_W_").Children[0].Children[0].Marks
		stored := writeTrialTree(t, nil, 7, was)
		state := crdt.EncodeStateAsUpdateV1(stored, nil)
		write := crdt.EncodeStateAsUpdateV1(writeTrialTree(t, state, server, want), stored.StateVector())
		for _, client := range []crdt.ClientID{5, 4_000_000_000} {
			page := trialDocument(t, state, client)
			text := trialText(page)
			page.Transact(func(txn *crdt.Transaction) {
				text.Insert(txn, 3, "W", marksToAttributes(emphasis))
			})
			if err := crdt.ApplyUpdateV1(page, write, nil); err != nil {
				t.Fatal(err)
			}
			if got := TextInTransaction(text); got != "aa Wxxyy zz" {
				t.Errorf("client %d reads %q, want %q", client, got, "aa Wxxyy zz")
				continue
			}
			letters := lettersOf(readTrialTree(t, page).Children[0])
			if !marksEqual(letters[3].marks, emphasis) {
				t.Errorf("client %d reads the typed word with marks %v, want %v", client, letters[3].marks, emphasis)
			}
		}
	})
	fixed := []struct{ old, next string }{
		{"aa **old** zz", "aa xx**yy** zz"},
		{"aa **old** zz", "aa **yy**xx zz"},
		{"aa old**mm** zz", "aa xx**yymm** zz"},
		{"aa **mm**old zz", "aa **mmyy**xx zz"},
		{"**old**", "xx**yy**"},
		{"aa **old**", "aa xx**yy**"},
		{"aa **mm** zz", "aa xx**yymm** zz"},
		{"aa **mm** zz", "aa **mmyy**xx zz"},
		{"**mm** zz", "xx**yymm** zz"},
		{"aa **mm**", "aa **mmyy**xx"},
		{"aa mm", "aa mmxx**yy**"},
		{"**old** zz", "xx**yy** zz"},
		{"aa **old _it_** zz", "aa xx**yy _it_** zz"},
		{"aa ol**d mm** zz", "aa xx**yymm** zz"},
		{
			"aa [cc](https://e.test/b)[dd](https://e.test/a) zz",
			"aa [cc](https://e.test/b)[y](https://e.test/a)`xx`[y](https://e.test/b)[dd](https://e.test/a) zz",
		},
	}
	var forms [][]Mark
	for _, form := range []string{"a", "**a**", "_a_", "`a`", "[a](https://e.test/a)", "[a](https://e.test/b)", "**_a_**"} {
		forms = append(forms, parseTrialText(t, form).Children[0].Children[0].Marks)
	}
	for _, rewrites := range []int{1, 2, 3, 5, 10} {
		t.Run(fmt.Sprint(rewrites, " rewrites"), func(t *testing.T) {
			t.Parallel()
			var failed []string
			for number := range len(fixed) * 28 {
				texts := fixed[number%len(fixed)]
				steps := []*Node{parseTrialText(t, texts.old)}
				if number < len(fixed) {
					steps[0] = parseTrialText(t, []string{texts.next, texts.old}[rewrites%2])
				}
				random := rand.New(rand.NewPCG(uint64(number), uint64(rewrites)))
				for step := 1; step <= rewrites; step++ {
					if number < len(fixed) {
						steps = append(steps, parseTrialText(t, []string{texts.next, texts.old}[(rewrites-step)%2]))
						continue
					}
					steps = append(steps, rewrittenPlace(t, random, texts.old, forms, 'b'+rune(2*(rewrites-step))))
				}
				if inside := wordsInside(t, steps, number%2 == 0); inside != "" {
					failed = append(failed, fmt.Sprintf("chain %d: %s", number, inside))
				}
			}
			if len(failed) > 0 {
				t.Errorf("a typed word stands inside the new text in %d of %d chains, first in %s", len(failed), len(fixed)*28, failed[0])
			}
		})
	}
}

func rewrittenPlace(t *testing.T, random *rand.Rand, old string, forms [][]Mark, letter rune) *Node {
	t.Helper()
	var letters []trialLetter
	add := func(text string, marks []Mark) {
		for _, letter := range text {
			letters = append(letters, trialLetter{letter, marks})
		}
	}
	if !strings.HasPrefix(old, "**") {
		add("aa ", nil)
	}
	for run := range 1 + random.IntN(3) {
		if run > 0 && random.IntN(2) == 0 {
			add(" ", nil)
		}
		add(string([]rune{letter + random.Int32N(2), letter + random.Int32N(2)}), forms[random.IntN(len(forms))])
	}
	if strings.HasSuffix(old, "zz") {
		add(" zz", nil)
	}
	tree := parseTrialText(t, old)
	tree.Children[0].Children = runsOf(letters)
	return tree
}

func wordsInside(t *testing.T, steps []*Node, merged bool) string {
	t.Helper()
	const server = crdt.ClientID(1_000_000)
	state := crdt.EncodeStateAsUpdateV1(writeTrialTree(t, nil, 7, steps[0]), nil)
	last := len(steps) - 1
	for index, step := range steps[1:last] {
		doc := trialDocument(t, crdt.EncodeStateAsUpdateV1(writeTrialTree(t, state, crdt.ClientID(2000+index), step), nil), 8)
		if merged {
			crdt.RunGC(doc)
		}
		state = crdt.EncodeStateAsUpdateV1(doc, nil)
	}
	stored := trialDocument(t, state, 1)
	write := crdt.EncodeStateAsUpdateV1(writeTrialTree(t, state, server, steps[last]), stored.StateVector())
	for _, client := range []crdt.ClientID{5, 4_000_000_000} {
		page := trialDocument(t, state, client)
		text := trialText(page)
		page.Transact(func(txn *crdt.Transaction) {
			for at := text.Len(); at >= 0; at-- {
				text.Insert(txn, at, "W", nil)
			}
		})
		if err := crdt.ApplyUpdateV1(page, write, nil); err != nil {
			t.Fatal(err)
		}
		started, typed := false, false
		for item := yTextStart(text); item != nil; item = item.Right {
			if _, letters := item.Content.(*crdt.ContentString); item.Deleted || !letters {
				continue
			}
			switch item.ID.Client {
			case client:
				typed = typed || started
			case server:
				if typed {
					return fmt.Sprintf("a page with client id %d typed W at each place of %q, and after the write it reads %q",
						client, TextInTransaction(trialText(stored)), TextInTransaction(text))
				}
				started = true
			}
		}
	}
	return ""
}
