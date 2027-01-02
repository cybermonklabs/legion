package docs

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	keptPlaceRounds = 4000
	keptPlaceMarks  = 3
)

var keptPlaceWords = []string{"oven", "ovens", "rye", "salt", "dawn", "mill", "loaf", "cat", "dog", "pot", "tea", "jam", "bun", "fire", "clay", "yeast"}

type markedWord struct {
	text   string
	marked bool
}

func markedWordsOf(block *pmdoc.Node, id string) []markedWord {
	var words []markedWord
	open, spaced := false, false
	for _, child := range block.Children {
		if child.Type != "text" {
			open = false
			continue
		}
		marked := slices.ContainsFunc(child.Marks, func(mark pmdoc.Mark) bool { return mark.Attrs.ID().Value() == id })
		for _, char := range child.Text {
			if char == ' ' {
				if spaced {
					words = append(words, markedWord{})
				}
				open, spaced = false, true
				continue
			}
			if !open {
				words, open, spaced = append(words, markedWord{marked: true}), true, false
			}
			last := &words[len(words)-1]
			last.text, last.marked = last.text+string(char), last.marked && marked
		}
	}
	return words
}

func wordPlaces(words []markedWord, quote []string) (all, marked int) {
	for from := 0; from+len(quote) <= len(words); from++ {
		held := words[from : from+len(quote)]
		if !slices.EqualFunc(held, quote, func(word markedWord, want string) bool { return word.text == want }) {
			continue
		}
		all++
		if !slices.ContainsFunc(held, func(word markedWord) bool { return !word.marked }) {
			marked++
		}
	}
	return all, marked
}

func textblocksOf(tree *pmdoc.Node) []*pmdoc.Node {
	var blocks []*pmdoc.Node
	for _, span := range everyTextblock(tree) {
		blocks = append(blocks, span.Node)
	}
	return blocks
}

func drawnWords(random *rand.Rand, least, most int) []string {
	words := make([]string, least+random.IntN(most-least+1))
	for index := range words {
		words[index] = keptPlaceWords[random.IntN(len(keptPlaceWords))]
	}
	return words
}

func drawnReplacement(random *rand.Rand, words []string) string {
	var written []string
	for _, word := range words {
		switch random.IntN(12) {
		case 0:
			written = append(written, keptPlaceWords[random.IntN(len(keptPlaceWords))])
		case 1:
			continue
		case 2:
			written = append(written, word, keptPlaceWords[random.IntN(len(keptPlaceWords))])
		case 3:
			written = append(written, "**"+word+"**")
		default:
			written = append(written, word)
		}
	}
	if random.IntN(6) == 0 {
		random.Shuffle(len(written), func(one, other int) { written[one], written[other] = written[other], written[one] })
	}
	if len(written) == 0 {
		written = []string{"ash"}
	}
	if cut := random.IntN(len(written)); cut > 0 && random.IntN(5) == 0 {
		lead := ""
		if random.IntN(2) == 0 {
			lead = "- "
		}
		return lead + strings.Join(written[:cut], " ") + "\n\n" + lead + strings.Join(written[cut:], " ")
	}
	return strings.Join(written, " ")
}

func TestAGeneratedEditLeavesEachCommentOnItsOwnWords(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 1))
	seen := map[string]int{}
	for round := range keptPlaceRounds {
		var paragraphs []string
		for range 3 {
			paragraphs = append(paragraphs, strings.Join(drawnWords(random, 4, 14), " "))
		}
		tree, err := parseInput(paragraphs[0] + "\n\n- " + paragraphs[1] + "\n- " + paragraphs[2] + "\n")
		if err != nil {
			t.Fatal(err)
		}
		blocks := textblocksOf(tree)
		quotes, homes := make([][]string, keptPlaceMarks), make([]int, keptPlaceMarks)
		for mark := range keptPlaceMarks {
			home := random.IntN(len(blocks))
			words := strings.Fields(paragraphs[home])
			from := random.IntN(len(words))
			to := min(from+1+random.IntN(4), len(words))
			quotes[mark], homes[mark] = words[from:to], home
			tree = withCommentOn(tree, fmt.Sprint("c", mark), rangeOfWords(tree, blocks[home].ID(), from, to))
			blocks = textblocksOf(tree)
		}
		home := random.IntN(len(blocks))
		words := strings.Fields(paragraphs[home])
		from := random.IntN(len(words))
		to := from + 1 + random.IntN(len(words)-from)
		if random.IntN(2) == 0 {
			from, to = 0, len(words)
		}
		find := strings.Join(words[from:to], " ")
		occurrence := 0
		op := model.EditOp{Op: "replace", Find: find, With: drawnReplacement(random, words[from:to]), Occurrence: &occurrence}
		switch random.IntN(8) {
		case 0:
			op = model.EditOp{Op: "delete", Find: find, Occurrence: &occurrence}
		case 1:
			op.With = find
		}
		start := newBatchTree(tree)
		if _, err := start.validated("the generated edit"); err != nil {
			t.Fatal(err)
		}
		var written *pmdoc.Node
		if op.Op == "delete" {
			_, written, err = deleteOperation(start, op)
		} else {
			written, err = applyOperation(start, op, pmdoc.NewWriteBudget(), newBlockReadBacks(), readBacksOf(t, start))
		}
		if err != nil {
			seen["refused"]++
			continue
		}
		kept := pmdoc.PlaceKeeper{}.KeepPlaces(tree, written)
		say := func(format string, arguments ...any) {
			t.Helper()
			t.Fatalf("round %d, %s %q with %q in %q: %s", round, op.Op, op.Find, op.With, paragraphs, fmt.Sprintf(format, arguments...))
		}
		if !pmdoc.StripAnchorMarks(kept.Clone()).EqualWithBlockIDs(pmdoc.StripAnchorMarks(written.Clone())) {
			say("the document without its comments is not the one that the edit wrote")
		}
		if err := kept.Validate(); err != nil {
			say("the document is not valid: %v", err)
		}
		was := map[string]bool{}
		for _, block := range blocks {
			was[block.ID()] = true
		}
		for mark := range keptPlaceMarks {
			id, commented := fmt.Sprint("c", mark), blocks[homes[mark]]
			before, _ := wordPlaces(markedWordsOf(commented, id), quotes[mark])
			stands, covered, after := 0, 0, 0
			for _, block := range textblocksOf(written) {
				if block.ID() == commented.ID() || !was[block.ID()] {
					all, marked := wordPlaces(markedWordsOf(block, id), quotes[mark])
					stands, covered = stands+all, covered+marked
				}
			}
			var left []string
			same := false
			for _, block := range textblocksOf(kept) {
				if block.ID() == commented.ID() && pmdoc.TextContent(block) == pmdoc.TextContent(commented) {
					same = slices.Equal(markedWordsOf(block, id), markedWordsOf(commented, id))
					seen["in the same text"]++
					if !same {
						say("comment %d on %q is not at its offset in the same text", mark, quotes[mark])
					}
				}
				if block.ID() == commented.ID() || !was[block.ID()] {
					_, marked := wordPlaces(markedWordsOf(block, id), quotes[mark])
					after += marked
				}
				for _, word := range markedWordsOf(block, id) {
					if word.marked {
						left = append(left, word.text)
					}
				}
			}
			_, wrote, marked := pmdoc.FindMark(written, string(MarkComment), id)
			_, now, still := pmdoc.FindMark(kept, string(MarkComment), id)
			switch {
			case same:
				if before > 1 && covered == 0 {
					seen["one of several in the same text"]++
				}
				if !slices.Equal(left, quotes[mark]) {
					say("comment %d on %q stands on %q, want it on its words in the same text alone", mark, quotes[mark], now)
				}
			case covered == 0 && before == 1 && stands == 1:
				seen["kept"]++
				if after != 1 || !slices.Equal(left, quotes[mark]) {
					say("comment %d on %q stands on %q, want it on its words, which stand once", mark, quotes[mark], now)
				}
			default:
				switch {
				case covered > 0:
					seen["untouched"]++
				case stands == 0:
					seen["gone"]++
				default:
					seen["several"]++
				}
				if wrote != now || marked != still {
					say("comment %d on %q stands on %q (found %t), want it as the edit left it, on %q (found %t)", mark, quotes[mark], now, still, wrote, marked)
				}
			}
		}
	}
	t.Logf("rounds by what became of a comment: %v", seen)
	for what, least := range map[string]int{"kept": 600, "untouched": 300, "gone": 800, "several": 50, "one of several in the same text": 20} {
		if seen[what] < least {
			t.Errorf("only %d comments are %s, want at least %d", seen[what], what, least)
		}
	}
	if seen["refused"] > keptPlaceRounds/5 {
		t.Errorf("%d of %d edits were refused, want less than a fifth", seen["refused"], keptPlaceRounds)
	}
}

func withCommentOn(tree *pmdoc.Node, id string, places ...pmdoc.Range) *pmdoc.Node {
	return withMarkOn(tree, MarkSpec{Kind: MarkComment, ID: id, By: model.Actor{Kind: "user", ID: "alice"}}, places...)
}

func withMarkOn(tree *pmdoc.Node, spec MarkSpec, places ...pmdoc.Range) *pmdoc.Node {
	marked := tree.Clone()
	pmdoc.AddMarks(marked, []pmdoc.Mark{spec.pmMark()})
	marked, _ = pmdoc.KeepMarksWithin(marked, map[pmdoc.MarkRef][]pmdoc.Range{{Type: string(spec.Kind), ID: spec.ID}: places})
	return marked
}

func readBacksOf(t *testing.T, tree *batchTree) *pmdoc.WrittenReadBack {
	t.Helper()
	valid, err := tree.validated("the generated edit")
	if err != nil {
		t.Fatal(err)
	}
	return valid.ReadBacksOf(tree.rendered)
}

func rangeOfWords(tree *pmdoc.Node, blockID string, from, to int) pmdoc.Range {
	for _, span := range everyTextblock(tree) {
		if span.Node.ID() == blockID {
			words := strings.Split(pmdoc.TextContent(span.Node), " ")
			start := span.Content.From + len(strings.Join(append(slices.Clone(words[:from]), ""), " "))
			return pmdoc.Range{From: start, To: start + len(strings.Join(words[from:to], " "))}
		}
	}
	return pmdoc.Range{}
}

func commentedWords(tree *pmdoc.Node, id string) []string {
	var held []string
	for _, block := range textblocksOf(tree) {
		var words []string
		for _, word := range markedWordsOf(block, id) {
			if word.marked {
				words = append(words, word.text)
			}
		}
		if len(words) > 0 {
			held = append(held, strings.Join(words, " "))
		}
	}
	return held
}

func TestAMarkOverTwoBlocksGoesBackOnAllItsWordsOrOnNone(t *testing.T) {
	t.Parallel()
	const first, second = "The cat sleeps. The dog barks.", "The pot sings. The tea cools."
	whole := []string{"The dog barks.", "The pot sings."}
	for _, test := range []struct {
		name   string
		texts  [2]string
		turned bool
		want   []string
		marked []string
	}{
		{name: "one block is written again with the same text", texts: [2]string{first, ""}, want: whole, marked: whole},
		{name: "both blocks are written again with the same text", texts: [2]string{first, second}, want: whole, marked: whole},
		{name: "one block is written again with the same text, and the other goes on behind its mark", texts: [2]string{first, "+ Yes."}, want: whole, marked: whole[1:]},
		{name: "one block is written again with the same text, and the other with more", texts: [2]string{first, "The pot sings. Yes."}, want: whole},
		{name: "one block is written again", texts: [2]string{"The dog barks. So.", ""}, want: whole, marked: whole[1:]},
		{name: "both blocks are written again", texts: [2]string{"So. The dog barks.", "The pot sings. Yes."}, want: whole},
		{name: "the words of one block are gone, and the other keeps its mark", texts: [2]string{"Nothing of it.", ""}, want: whole[1:], marked: whole[1:]},
		{name: "the words of one block are gone, and the other is written again", texts: [2]string{"Nothing of it.", "The pot sings. Yes."}},
		{name: "the words of one block stand twice", texts: [2]string{"The dog barks. The dog barks.", "The pot sings. Yes."}},
		{name: "the blocks change places", texts: [2]string{"So. The dog barks.", "The pot sings. Yes."}, turned: true},
		{name: "the blocks change places, and one of them keeps its mark", texts: [2]string{"So. The dog barks.", "+ Yes."}, turned: true, want: whole[1:], marked: whole[1:]},
	} {
		for kind, want := range map[MarkKind][]string{MarkComment: test.want, MarkSuggestion: test.marked} {
			t.Run(test.name+", "+anchorKinds[string(kind)], func(t *testing.T) {
				t.Parallel()
				before, err := parseInput(first + "\n\n" + second + "\n")
				if err != nil {
					t.Fatal(err)
				}
				blocks := textblocksOf(before)
				before = withMarkOn(before, MarkSpec{Kind: kind, ID: "c0", By: model.Actor{Kind: "user", ID: "alice"}}, rangeOfWords(before, blocks[0].ID(), 3, 6), rangeOfWords(before, blocks[1].ID(), 0, 3))
				if held := commentedWords(before, "c0"); !slices.Equal(held, whole) {
					t.Fatalf("the mark stands on %q before the edit, want %q", held, whole)
				}
				after := *before
				after.Children = slices.Clone(before.Children)
				for index, text := range test.texts {
					if text != "" {
						block := *before.Children[index]
						more, kept := strings.CutPrefix(text, "+")
						if !kept {
							block.Children = nil
						}
						block.Children = append(slices.Clone(block.Children), &pmdoc.Node{Type: "text", Text: more})
						after.Children[index] = &block
					}
				}
				if test.turned {
					slices.Reverse(after.Children)
				}
				if held := commentedWords(pmdoc.PlaceKeeper{}.KeepPlaces(before, &after), "c0"); !slices.Equal(held, want) {
					t.Errorf("the mark stands on %q, want %q", held, want)
				}
			})
		}
	}
}

func TestAnItemThatAnEditLeftAloneCountsInBothSearches(t *testing.T) {
	t.Parallel()
	const first, second = "The dog barks.", "The pot sings."
	for _, test := range []struct {
		name            string
		second          string
		overBoth, named bool
		turned          bool
		want            []string
	}{
		{name: "it holds the other part of the mark", second: second, overBoth: true, named: true, want: []string{first, second}},
		{name: "it holds the other part of the mark, and the items change places", second: second, overBoth: true, named: true, turned: true, want: []string{second}},
		{name: "it holds the same words in a paragraph without an id, as the changed one is", second: first},
		{name: "it holds other words in a paragraph without an id, as the changed one is", second: second, want: []string{first}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before, err := parseInput("- " + first + "\n- " + test.second + "\n")
			if err != nil {
				t.Fatal(err)
			}
			blocks := textblocksOf(before)
			places := []pmdoc.Range{rangeOfWords(before, blocks[0].ID(), 0, 3)}
			if test.overBoth {
				places = append(places, rangeOfWords(before, blocks[1].ID(), 0, 3))
			}
			before = withCommentOn(before, "c0", places...)
			if !test.named {
				for _, block := range textblocksOf(before) {
					block.Attrs.BlockID = pmdoc.Attrs{}.BlockID
				}
			}
			items := slices.Clone(before.Children[0].Children)
			items[0], _ = pmdoc.KeepMarksWithin(items[0], map[pmdoc.MarkRef][]pmdoc.Range{{Type: string(MarkComment), ID: "c0"}: nil})
			if test.turned {
				slices.Reverse(items)
			}
			list := *before.Children[0]
			list.Children = items
			after := *before
			after.Children = append([]*pmdoc.Node{&list}, before.Children[1:]...)
			for search, keeper := range map[string]pmdoc.PlaceKeeper{"the smaller search": {DistinctIDs: eachHasItsOwn}, "the whole search": {}} {
				if held := commentedWords(keeper.KeepPlaces(before, &after), "c0"); !slices.Equal(held, test.want) {
					t.Errorf("after %s the comment stands on %q, want %q", search, held, test.want)
				}
			}
		})
	}
}

func TestAMarkOverTwoBlocksOfOneBlockComesBackWholeAfterTheEdit(t *testing.T) {
	t.Parallel()
	const first, second = "The dog barks.", "The pot sings."
	const firstBlock, secondBlock = "So. " + first, "Yes. " + second
	for name, markdown := range map[string]string{
		"two paragraphs":          firstBlock + "\n\n" + secondBlock + "\n",
		"two items of a list":     "- " + firstBlock + "\n- " + secondBlock + "\n",
		"two cells of a row":      "| a | b |\n| --- | --- |\n| " + firstBlock + " | " + secondBlock + " |\n",
		"two rows of a table":     "| a | b |\n| --- | --- |\n| One. | " + firstBlock + " |\n| " + secondBlock + " | Two. |\n",
		"two parts of a callout":  ":::callout{#note kind=\"note\"}\n" + firstBlock + "\n\n" + secondBlock + "\n:::\n",
		"a heading and its words": "# " + firstBlock + "\n\n" + secondBlock + "\n",
	} {
		for at, words := range []string{firstBlock, secondBlock} {
			t.Run(fmt.Sprintf("%s, part %d", name, at+1), func(t *testing.T) {
				t.Parallel()
				tree, err := parseInput(markdown)
				if err != nil {
					t.Fatal(err)
				}
				var places []pmdoc.Range
				for _, block := range everyTextblock(tree) {
					switch pmdoc.TextContent(block.Node) {
					case firstBlock:
						places = append(places, pmdoc.Range{From: block.Content.To - len(first), To: block.Content.To})
					case secondBlock:
						places = append(places, pmdoc.Range{From: block.Content.To - len(second), To: block.Content.To})
					}
				}
				tree = withCommentOn(tree, "c0", places...)
				whole := []string{first, second}
				if held := commentedWords(tree, "c0"); !slices.Equal(held, whole) {
					t.Fatalf("the comment stands on %q before the edit, want %q", held, whole)
				}
				valid, err := pmdoc.ValidateDocument(tree, "test")
				if err != nil {
					t.Fatal(err)
				}
				start, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
				if err != nil {
					t.Fatal(err)
				}
				batch, err := runBatch(start, []model.EditOp{
					{Op: "replace", Find: words, With: "Nothing of it."}, {Op: "replace", Find: "Nothing of it.", With: words + " Yes."},
				}, nil, newBlockReadBacks(), notInTransaction)
				if err != nil {
					t.Fatal(err)
				}
				if held := commentedWords(batch.tree, "c0"); !slices.Equal(held, whole) {
					t.Errorf("the comment stands on %q, want %q", held, whole)
				}
			})
		}
	}
}

func eachHasItsOwn() bool { return true }

func numberedBlocks(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	blocks := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		blocks++
		return fmt.Sprint("b", blocks)
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func withSuggestionOn(t *testing.T, tree *pmdoc.Node, quote string) *pmdoc.Node {
	t.Helper()
	places, err := pmdoc.NewQuoteFinder(tree).EachPlainIn(quote, everyTextblock(tree)[0].Content)
	if err != nil || len(places) == 0 {
		t.Fatalf("no place of %q: %v", quote, err)
	}
	return withMarkOn(tree, MarkSpec{Kind: MarkSuggestion, ID: "s0", By: model.Actor{Kind: "user", ID: "alice"}}, places[0])
}

func TestASuggestionGoesBackOnlyWhereItsWholeBlockReadsAsBefore(t *testing.T) {
	t.Parallel()
	const notes = "\n\n[^a]: One.\n\n[^b]: Two."
	for _, test := range []struct {
		name, markdown, quote string
		written               []string
		kept                  bool
	}{
		{name: "the same text", markdown: "You must register. Now.", written: []string{"You must register. Now."}, kept: true},
		{name: "the same text, which holds the words twice", markdown: "You must. They must.", written: []string{"You must. They must."}, kept: true},
		{name: "the same text with a link, an image, a footnote and words struck out", markdown: "You must [sign](/a) ![here](a.png) ~~now~~.[^a]" + notes, written: []string{"You must [sign](/a) ![here](a.png) ~~now~~.[^a]" + notes}, kept: true},
		{name: "the same text in code", markdown: "```\nmust = register()\n```", written: []string{"```\nmust = register()\n```"}, kept: true},
		{name: "a letter of two bytes before the words", markdown: "Später you must 🥐 register.", quote: "must 🥐", written: []string{"Später you must 🥐 register."}, kept: true},
		{name: "another sentence has the same words beside them", markdown: "The system must be fast.", written: []string{"The system should be fast. The old system must be removed."}},
		{name: "a sentence before its own", markdown: "Doctors must sign.", written: []string{"Nobody reads this rule any more. Doctors must sign."}},
		{name: "a sentence behind its own", markdown: "Doctors must sign.", written: []string{"Doctors must sign. This ended in May."}},
		{name: "another word before a point inside its sentence", markdown: "Ship order No. 5 today. The truck waits.", quote: "5", written: []string{"Cancel order No. 5 today. The truck waits."}},
		{name: "another address of a link", markdown: "Approve [this request](/a).", quote: "Approve", written: []string{"Approve [this request](/b)."}},
		{name: "another image", markdown: "Pay ![Alice](a.png) 5 dollars.", quote: "5", written: []string{"Pay ![Bob](b.png) 5 dollars."}},
		{name: "an image behind the text", markdown: "You must register.", written: []string{"You must register.![not](a.png)"}},
		{name: "a no-break space in place of a space", markdown: "You must register. Now.", written: []string{"You must\u00a0register. Now."}},
		{name: "two spaces in place of one", markdown: "You must register. Now.", written: []string{"You must  register. Now."}},
		{name: "words struck out", markdown: "You must not register.", written: []string{"You must ~~not~~ register."}},
		{name: "words in bold", markdown: "You must not register.", written: []string{"You must **not** register."}},
		{name: "another footnote", markdown: "You must register.[^a]" + notes, written: []string{"You must register.[^b]" + notes}},
		{name: "another level of a heading", markdown: "## You must register", written: []string{"# You must register"}},
		{name: "a comma behind the word", markdown: "You must register.", written: []string{"You must, register."}},
		{name: "two operations, and the same text in the end", markdown: "You must register.", written: []string{"Nothing of it.", "You must register."}, kept: true},
		{name: "two operations, and the same text between them", markdown: "You must register.", written: []string{"You must register.", "You must register. Now."}},
		{name: "two operations, and its sentence beside another in the end", markdown: "You must register.", written: []string{"Nothing of it.", "Welcome. You must register."}},
		{name: "two operations, and the words in another sentence in the end", markdown: "You must register.", written: []string{"Nothing of it.", "Guests must leave."}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			quote := cmp.Or(test.quote, "must")
			before := withSuggestionOn(t, numberedBlocks(t, test.markdown+"\n"), quote)
			if _, marked, _ := pmdoc.FindMark(before, string(MarkSuggestion), "s0"); marked != quote {
				t.Fatalf("the mark stands on %q before the edit, want %q", marked, quote)
			}
			for _, keeper := range []pmdoc.PlaceKeeper{{}, {DistinctIDs: eachHasItsOwn}} {
				latest := before
				for _, written := range test.written {
					latest = keeper.KeepPlaces(latest, numberedBlocks(t, written+"\n"))
				}
				got, want := drawnTree(keeper.KeepLostPlaces(before, latest)), drawnTree(numberedBlocks(t, test.written[len(test.written)-1]+"\n"))
				if test.kept {
					want = drawnTree(before)
				}
				if got != want {
					t.Errorf("the edit leaves\n%s\nwant\n%s", got, want)
				}
			}
		})
	}
}

func TestACommentKeepsItsOffsetWhereAnImageComesOrGoesBehindTheText(t *testing.T) {
	t.Parallel()
	const plain, image = "cat cat\n\n", "cat cat![A cat](cat.png)\n\n"
	for name, texts := range map[string][2]string{"the image comes": {plain, image}, "the image goes": {image, plain}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before, after := numberedBlocks(t, texts[0]+"One.\n"), numberedBlocks(t, texts[1]+"Two.\n")
			place := everyTextblock(before)[0].Content
			place.From += len("cat ")
			place.To = place.From + len("cat")
			before = withCommentOn(before, "c0", place)
			for _, keeper := range []pmdoc.PlaceKeeper{{}, {DistinctIDs: eachHasItsOwn}} {
				want := []string{"b1" + fmt.Sprintf(" %d %q", place.From-1, "cat")}
				if held := wordsOfEachBlock(keeper.KeepPlaces(before, after), "c0"); !slices.Equal(held, want) {
					t.Errorf("the comment stands on %q, want %q", held, want)
				}
			}
		})
	}
}

func TestASuggestionThatAnOperationLeavesStaysInABlockThatReadsOtherwise(t *testing.T) {
	t.Parallel()
	before := withSuggestionOn(t, numberedBlocks(t, "You must register.\n"), "must")
	for name, keep := range map[string]func(before, after *pmdoc.Node) *pmdoc.Node{
		"after an operation": pmdoc.PlaceKeeper{}.KeepPlaces, "after the edit": pmdoc.PlaceKeeper{}.KeepLostPlaces,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			after := before.Clone()
			block := after.Children[0]
			block.Children = append(block.Children, &pmdoc.Node{Type: "text", Text: " Nobody reads this rule any more."})
			if got, want := drawnTree(keep(before, after)), drawnTree(after); got != want {
				t.Errorf("the edit leaves\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestAnAcceptAfterAGeneratedEditChangesOnlyTheBlockOfTheWordsItQuotes(t *testing.T) {
	t.Parallel()
	const suggestions = 4
	seen := map[string]int{}
	for seed := range uint64(1500) {
		g := &batchGen{Rand: rand.New(rand.NewPCG(7430, seed))}
		tree, err := pmdoc.ParseWithBlockIDs("alpha one\n\n"+g.largeBlock()+"\n"+g.blocks(3)+"\nbeta. two\n", g.id)
		if err != nil {
			t.Fatal(err)
		}
		rows := make([]pmdoc.PlaceRow, suggestions)
		for index := range rows {
			spans := slices.DeleteFunc(everyTextblock(tree), func(block pmdoc.BlockSpan) bool { return strings.TrimSpace(pmdoc.TextContent(block.Node)) == "" })
			span := spans[g.IntN(len(spans))]
			from := span.Content.From + g.IntN(span.Content.To-span.Content.From)
			at := pmdoc.Range{From: from, To: from + 1 + g.IntN(span.Content.To-from)}
			spec := MarkSpec{Kind: MarkSuggestion, ID: fmt.Sprint("s", index), By: model.Actor{Kind: "user", ID: "alice"}}
			tree = withMarkOn(tree, spec, at)
			_, quote, _ := pmdoc.FindMark(tree, string(MarkSuggestion), spec.ID)
			rows[index] = pmdoc.PlaceRow{Mark: pmdoc.MarkRef{Type: string(MarkSuggestion), ID: spec.ID}, Quote: quote, BlockID: span.Node.ID()}
		}
		current, ops := newBatchTree(tree), []model.EditOp(nil)
		if _, err := current.validated("test"); err != nil {
			t.Fatalf("seed %d: the generated document is not valid: %v", seed, err)
		}
		fail := func(format string, arguments ...any) {
			t.Helper()
			t.Fatalf("seed %d, %+v in %q: %s", seed, ops, drawnTextblocks(tree), fmt.Sprintf(format, arguments...))
		}
		putBack := func(before, written, kept *pmdoc.Node) {
			t.Helper()
			for _, row := range rows {
				id := row.Mark.ID
				if slices.Equal(wordsOfEachBlock(written, id), wordsOfEachBlock(kept, id)) {
					continue
				}
				seen["put back"]++
				was, now := blockOfID(before, row.BlockID), blockOfID(kept, row.BlockID)
				if was == nil || now == nil || !was.RendersAs(now) {
					fail("the suggestion %s goes back on a block that does not read as before, in %q", id, drawnTextblocks(kept))
				}
				if held := wordsOfEachBlock(kept, id); !slices.Equal(held, wordsOfEachBlock(before, id)) {
					fail("the suggestion %s stands on %q", id, held)
				}
			}
		}
		for range 1 + g.IntN(3) {
			op := g.rewriting(current.node)
			start, end, _ := strings.Cut(op.Find, " ")
			op.With = g.one(op.Find, op.Find, op.Find, "up. "+op.Find, op.Find+" up", "**"+start+"** "+end, "~~"+start+"~~ "+end, start+"\u00a0"+end, g.words())
			if g.IntN(4) == 0 {
				op = g.operation(current.node)
			}
			var written *pmdoc.Node
			if op.Op == "delete" {
				_, written, err = deleteOperation(current, op)
			} else {
				written, err = applyOperation(current, op, pmdoc.NewWriteBudget(), newBlockReadBacks(), readBacksOf(t, current))
			}
			if err != nil {
				continue
			}
			ops = append(ops, op)
			kept := pmdoc.PlaceKeeper{}.KeepPlaces(current.node, written)
			putBack(current.node, written, kept)
			current = current.next(kept, nil)
			if _, err := current.validated("test"); err != nil {
				fail("the edit leaves a document that is not valid: %v", err)
			}
		}
		edited := pmdoc.PlaceKeeper{}.KeepLostPlaces(tree, current.node)
		putBack(tree, current.node, edited)
		valid, err := pmdoc.ValidateDocument(edited, "test")
		if err != nil {
			fail("the edit leaves a document that is not valid: %v", err)
		}
		for _, row := range rows {
			place, found, err := pmdoc.NewPlaceFinder(valid.QuoteFinder(), []pmdoc.PlaceRow{row}).Find(row)
			if err != nil || !found || len(place.Beside) > 0 || place.Torn {
				seen["without a place"]++
				continue
			}
			if at, _ := pmdoc.ContainingTextblock(edited, place.Range.From); at.Node.ID() != row.BlockID {
				seen["on a block that an operation made of its words"]++
				continue
			}
			next, err := acceptedSuggestionTree(valid, place.Range, row.Mark.ID, "omega")
			if err != nil {
				seen["refused"]++
				continue
			}
			seen["accepted"]++
			held := textblocksOf(edited)
			after := slices.DeleteFunc(textblocksOf(next), func(block *pmdoc.Node) bool {
				return len(block.Children) == 0 && !slices.ContainsFunc(held, func(before *pmdoc.Node) bool { return before.ID() == block.ID() })
			})
			if !slices.EqualFunc(held, after, func(before, after *pmdoc.Node) bool { return before.ID() == row.BlockID || before.RendersAs(after) }) {
				fail("the accept of %s on %q, whose words stood in block %s, leaves %q of %q", row.Mark.ID, row.Quote, row.BlockID, drawnTextblocks(next), drawnTextblocks(edited))
			}
			if home := blockOfID(tree, row.BlockID); !strings.Contains(pmdoc.TextContent(home), row.Quote) {
				fail("the accept of %s changes a block that did not hold %q", row.Mark.ID, row.Quote)
			}
		}
	}
	t.Logf("suggestions: %v", seen)
	for what, least := range map[string]int{"put back": 300, "accepted": 2000} {
		if seen[what] < least {
			t.Errorf("only %d suggestions are %s, want at least %d", seen[what], what, least)
		}
	}
}

func blockOfID(tree *pmdoc.Node, id string) *pmdoc.Node {
	blocks := textblocksOf(tree)
	if at := slices.IndexFunc(blocks, func(block *pmdoc.Node) bool { return block.ID() == id }); at >= 0 {
		return blocks[at]
	}
	return nil
}

func drawnTextblocks(tree *pmdoc.Node) []string {
	var drawn []string
	for _, block := range textblocksOf(tree) {
		drawn = append(drawn, block.ID()+" "+pmdoc.TextContent(block))
	}
	return drawn
}

func wordsOfEachBlock(tree *pmdoc.Node, id string) []string {
	var held []string
	for _, block := range textblocksOf(tree) {
		at, marked := 0, ""
		for _, child := range block.Children {
			if slices.ContainsFunc(child.Marks, func(mark pmdoc.Mark) bool { return mark.Attrs.ID().Value() == id }) {
				marked += fmt.Sprintf(" %d %q", at, child.Text)
			}
			at += max(1, len(child.Text))
		}
		if marked != "" {
			held = append(held, block.ID()+marked)
		}
	}
	return held
}

func TestASuggestionGoesToNoOtherBlock(t *testing.T) {
	t.Parallel()
	for name, markdowns := range map[string][2]string{
		"a cell of a row that is written again": {"| a | b |\n| --- | --- |\n| Yes | No |\n", "| a | b |\n| --- | --- |\n| No | Yes |\n"},
		"the same sentence in another block":    {"Yes\n\nNo\n", "# Yes\n"},
	} {
		for kind, want := range map[MarkKind][]string{MarkSuggestion: nil, MarkComment: {"Yes"}} {
			t.Run(name+", "+anchorKinds[string(kind)], func(t *testing.T) {
				t.Parallel()
				var trees [2]*pmdoc.Node
				for index, markdown := range markdowns {
					tree, err := parseInput(markdown)
					if err != nil {
						t.Fatal(err)
					}
					trees[index] = tree
				}
				for _, block := range everyTextblock(trees[0]) {
					if pmdoc.TextContent(block.Node) == "Yes" {
						trees[0] = withMarkOn(trees[0], MarkSpec{Kind: kind, ID: "s0", By: model.Actor{Kind: "user", ID: "alice"}}, block.Content)
					}
				}
				if marked := commentedWords(pmdoc.PlaceKeeper{}.KeepPlaces(trees[0], trees[1]), "s0"); !slices.Equal(marked, want) {
					t.Errorf("the mark stands on %q, want %q", marked, want)
				}
			})
		}
	}
}

func TestAGeneratedEditOfTwoReplacesKeepsACommentOnAllItsWordsWhereTheyStandOnceInItsBlock(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 2))
	kept, broughtBack := 0, 0
	for round := range keptPlaceRounds {
		words := drawnWords(random, 4, 14)
		tree, err := parseInput("Before.\n\n" + strings.Join(words, " ") + "\n\nAfter.\n")
		if err != nil {
			t.Fatal(err)
		}
		commented := textblocksOf(tree)[1].ID()
		from := random.IntN(len(words))
		to := min(from+1+random.IntN(4), len(words))
		quote := words[from:to]
		tree = withCommentOn(tree, "c0", rangeOfWords(tree, commented, from, to))
		start := newBatchTree(tree)
		if _, err := start.validated("the generated edit"); err != nil {
			t.Fatal(err)
		}
		var ops []model.EditOp
		raw := start
		for range 2 {
			held := strings.Fields(pmdoc.TextContent(textblocksOf(raw.node)[1]))
			cut := random.IntN(len(held))
			end := cut + 1 + random.IntN(len(held)-cut)
			occurrence := 0
			op := model.EditOp{Op: "replace", Find: strings.Join(held[cut:end], " "), With: drawnReplacement(random, held[cut:end]), Occurrence: &occurrence}
			next, err := applyOperation(raw, op, pmdoc.NewWriteBudget(), newBlockReadBacks(), readBacksOf(t, raw))
			if err != nil {
				break
			}
			ops, raw = append(ops, op), raw.next(next, nil)
			if _, err := raw.validated("the generated edit"); err != nil {
				t.Fatal(err)
			}
		}
		if len(ops) < 2 {
			continue
		}
		batch, err := runBatch(newBatchTree(tree), ops, nil, newBlockReadBacks(), notInTransaction)
		if err != nil {
			t.Fatalf("round %d, %+v in %q: %v", round, ops, words, err)
		}
		if !pmdoc.StripAnchorMarks(batch.tree.Clone()).Equal(pmdoc.StripAnchorMarks(raw.node.Clone())) {
			t.Fatalf("round %d, %+v in %q: the document without its comment is not the one that the operations wrote", round, ops, words)
		}
		before, _ := wordPlaces(markedWordsOf(textblocksOf(tree)[1], "c0"), quote)
		own, elsewhere := 0, 0
		for _, block := range textblocksOf(batch.tree) {
			all, _ := wordPlaces(markedWordsOf(block, "c0"), quote)
			if block.ID() == commented {
				own += all
			} else {
				elsewhere += all
			}
		}
		said := strings.Join(quote, " ")
		part, err := runBatch(newBatchTree(tree), ops[:1], nil, newBlockReadBacks(), notInTransaction)
		if err != nil {
			t.Fatal(err)
		}
		first := strings.Join(commentedWords(part.tree, "c0"), "|")
		inside := func(op model.EditOp) bool { return strings.Contains(" "+said+" ", " "+op.Find+" ") }
		if before != 1 || own != 1 || elsewhere != 0 || first != "" && first != said || slices.ContainsFunc(ops, inside) {
			continue
		}
		kept++
		if held := strings.Join(commentedWords(batch.tree, "c0"), "|"); held != said {
			t.Fatalf("round %d, %+v in %q: the comment on %q stands on %q, want all its words, which stand once in its block, and no other", round, ops, words, quote, held)
		}
		if _, _, left := pmdoc.FindMark(raw.node, string(MarkComment), "c0"); !left {
			broughtBack++
		}
	}
	t.Logf("%d comments whose words stand once, %d of them lost by the operations alone", kept, broughtBack)
	if kept < 600 || broughtBack < 300 {
		t.Errorf("%d comments whose words stand once and %d lost by the operations alone, want at least 600 and 300", kept, broughtBack)
	}
}

func TestTheRowsAndChildrenThatDifferAnswerAsTheirWholeBlocks(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	for seed := range uint64(1000) {
		requireKeepersAnswerTheSame(t, seed, seen)
	}
	t.Logf("compared: %v", seen)
	for what, least := range map[string]int{
		"operations": 1500, "a mark put back": 30, "a mark over several blocks put back": 50, "a mark left alone": 1000,
		"a lost mark put back after the edit": 8, "the lost part of a mark put back after the edit": 12, "beside a block without an id": 5,
	} {
		if seen[what] < least {
			t.Errorf("%s: %d, want at least %d to compare", what, seen[what], least)
		}
	}
}

func requireKeepersAnswerTheSame(t *testing.T, seed uint64, seen map[string]int) {
	t.Helper()
	g := &batchGen{Rand: rand.New(rand.NewPCG(7430, seed))}
	tree, err := pmdoc.ParseWithBlockIDs("alpha one\n\n"+g.largeBlock()+"\n"+g.largeBlock()+"\nbeta two\n", g.id)
	if err != nil {
		t.Fatal(err)
	}
	tree = g.withMarks(tree)
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatalf("seed %d: the generated document is not valid: %v", seed, err)
	}
	current, err := editTree(valid, func() (*pmdoc.Node, error) { return tree, nil })
	if err != nil || !current.distinctIDs {
		t.Fatalf("seed %d: the blocks of the generated document have no id of their own each: %v", seed, err)
	}
	valid, err = current.validated("test")
	if err != nil {
		t.Fatal(err)
	}
	narrow, unread, whole := pmdoc.PlaceKeeper{Reads: valid.NodeReads(), DistinctIDs: eachHasItsOwn}, pmdoc.PlaceKeeper{DistinctIDs: eachHasItsOwn}, pmdoc.PlaceKeeper{}
	var ops []model.EditOp
	same := func(what string, before, written, got, want *pmdoc.Node) {
		t.Helper()
		if drawn, wanted := drawnTree(got), drawnTree(want); drawn != wanted {
			t.Fatalf("seed %d: %s of %+v: the rows and children that differ answer\n%s\nwant, as the whole blocks,\n%s\nbefore\n%s\nwritten\n%s", seed, what, ops, drawn, wanted, drawnTree(before), drawnTree(written))
		}
	}
	backs := newBlockReadBacks()
	for range 1 + g.IntN(6) {
		op := g.operation(current.node)
		if g.IntN(4) > 0 {
			op = g.rewriting(current.node)
		}
		var written *pmdoc.Node
		if op.Op == "delete" {
			_, written, err = deleteOperation(current, op)
		} else {
			written, err = applyOperation(current, op, pmdoc.NewWriteBudget(), backs, readBacksOf(t, current))
		}
		if err != nil {
			continue
		}
		ops = append(ops, op)
		got, want := narrow.KeepPlaces(current.node, written), whole.KeepPlaces(current.node, written)
		same("the last operation", current.node, written, got, want)
		same("the last operation, where nothing read is kept,", current.node, written, unread.KeepPlaces(current.node, written), want)
		seen["operations"]++
		held, left, kept := marksByBlock(current.node), marksByBlock(written), marksByBlock(want)
		for mark, blocks := range held {
			switch {
			case left[mark] == kept[mark]:
				seen["a mark left alone"]++
			case strings.Count(blocks, "|") > 1:
				seen["a mark over several blocks put back"]++
			default:
				seen["a mark put back"]++
			}
		}
		if slices.ContainsFunc(textblocksOf(current.node), func(block *pmdoc.Node) bool { return block.ID() == "" }) {
			seen["beside a block without an id"]++
		}
		if seed%2 == 1 {
			got = written
		}
		current = current.next(got, nil)
		if _, err := current.validated("test"); err != nil {
			t.Fatalf("seed %d: %+v leaves a document that is not valid: %v", seed, ops, err)
		}
	}
	want := whole.KeepLostPlaces(tree, current.node)
	same("the edit", tree, current.node, narrow.KeepLostPlaces(tree, current.node), want)
	held, left, kept := marksByBlock(tree), marksByBlock(current.node), marksByBlock(want)
	for mark := range held {
		switch {
		case left[mark] == kept[mark]:
		case left[mark] == "":
			seen["a lost mark put back after the edit"]++
		default:
			seen["the lost part of a mark put back after the edit"]++
		}
	}
}

func (g *batchGen) withMarks(tree *pmdoc.Node) *pmdoc.Node {
	alice := model.Actor{Kind: "user", ID: "alice"}
	for mark := range 8 {
		blocks := slices.DeleteFunc(everyTextblock(tree), func(block pmdoc.BlockSpan) bool { return block.Content.From == block.Content.To })
		first := g.IntN(len(blocks))
		last := min(first+max(0, g.IntN(6)-2), len(blocks)-1)
		kind := MarkComment
		switch {
		case g.IntN(3) == 0:
			kind = MarkSuggestion
		case g.IntN(3) == 0 && !slices.ContainsFunc(blocks[first:last+1], func(block pmdoc.BlockSpan) bool { return block.Node.Type == "code_block" }):
			kind = MarkAsk
		}
		at := pmdoc.Range{From: blocks[first].Content.From, To: blocks[last].Content.To}
		if g.IntN(2) == 0 {
			at.From += g.IntN(blocks[first].Content.To - at.From)
			at.To -= g.IntN(at.To - max(at.From, blocks[last].Content.From))
		}
		tree = withMarkOn(tree, MarkSpec{Kind: kind, ID: fmt.Sprint("m", mark), By: alice}, at)
	}
	return tree
}

func (g *batchGen) rewriting(tree *pmdoc.Node) model.EditOp {
	blocks := slices.DeleteFunc(textblocksOf(tree), func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == "" })
	find := pmdoc.TextContent(blocks[g.IntN(len(blocks))])
	start, end, _ := strings.Cut(find, " ")
	places := 0
	for _, block := range blocks {
		places += strings.Count(pmdoc.TextContent(block), find)
	}
	return model.EditOp{
		Op: "replace", Find: find, Occurrence: new(g.IntN(places)),
		With: g.one(find, find+" up", "up "+find, end+" "+start, "up "+start+" up", find+"\n\nup", "up\n\n"+find, start+" up\n\nup "+end, find+" "+find, g.words()),
	}
}

func marksByBlock(tree *pmdoc.Node) map[pmdoc.MarkRef]string {
	marks := map[pmdoc.MarkRef]string{}
	for _, block := range textblocksOf(tree) {
		here := map[pmdoc.MarkRef]string{}
		for _, child := range block.Children {
			for _, mark := range child.Marks {
				if id := mark.Attrs.ID().Value(); id != "" {
					here[pmdoc.MarkRef{Type: mark.Type, ID: id}] += child.Text
				}
			}
		}
		for mark, text := range here {
			marks[mark] += text + "|"
		}
	}
	return marks
}

func drawnTree(tree *pmdoc.Node) string {
	var out strings.Builder
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		fmt.Fprintf(&out, "%s %+v %q %+v holds %d\n", node.Type, node.Attrs, node.Text, node.Marks, len(node.Children))
		return true
	})
	return out.String()
}
