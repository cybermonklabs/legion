package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// The display tree a response carries is ReadForDisplay's own tree as the wire encoding writes
// it, encoded once and kept by the text it was read from, so two readers of one comment are
// served the same bytes. The read mints no block id, so a second read of one text is the same
// bytes without a generator being held still for it.
func TestDisplayJSONIsTheDisplayReadsTreeAndIsKept(t *testing.T) {
	t.Parallel()
	const markdown = "A **bold** line nothing else in this package reads.\n"
	tree := DisplayJSON(markdown, DisplayLatest)
	want, err := json.Marshal(ReadForDisplay(markdown, DisplayLatest).toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display read: %v", err)
	}
	if !bytes.Equal(tree, want) {
		t.Errorf("DisplayJSON =\n\t%s\nwant ReadForDisplay's\n\t%s", tree, want)
	}
	if again := DisplayJSON(markdown, DisplayLatest); &again[0] != &tree[0] {
		t.Errorf("a second read of the same text built the tree again")
	}
	if DisplayJSON("", DisplayLatest) != nil {
		t.Errorf("an empty text was read as a tree")
	}
}

// The cache the display trees are kept in holds at most what it is given room for, and the least
// recently read entry is the one that leaves. The cache itself is shared (bytelru), which has its
// own tests; this one holds the trees to the bound DisplayCacheBytes promises, under the key this
// package builds. What each tree is charged against that bound, its array, its key and its entry
// (displayCacheEntrySize), is TestTheDisplayCacheHoldsNoMoreLiveHeapThanItsBound's.
func TestTheDisplayCacheHoldsItsBound(t *testing.T) {
	t.Parallel()
	const limit int64 = 64
	cache := bytelru.New[displayCacheKey, json.RawMessage](limit)
	first := displayCacheKey{sum: [32]byte{1}}
	second := displayCacheKey{sum: [32]byte{2}}
	third := displayCacheKey{sum: [32]byte{3}}
	cache.Put(first, make(json.RawMessage, 32))
	cache.Put(second, make(json.RawMessage, 32))
	if _, held := cache.Get(first); !held {
		t.Fatalf("the first tree left while the cache still had room")
	}
	// Reading the first put the second at the back, so the third evicts it.
	cache.Put(third, make(json.RawMessage, 32))
	if _, held := cache.Get(second); held {
		t.Errorf("the least recently read tree stayed")
	}
	if _, held := cache.Get(first); !held {
		t.Errorf("the most recently read tree left")
	}
	if cache.Held() > limit {
		t.Errorf("the cache holds %d bytes, over its %d bound", cache.Held(), limit)
	}
	cache.Put(displayCacheKey{sum: [32]byte{4}}, make(json.RawMessage, 65))
	if _, held := cache.Get(displayCacheKey{sum: [32]byte{4}}); held {
		t.Errorf("a tree larger than the whole cache was kept")
	}
}

func TestDisplayTreeLongestKeptFillsTheCacheInForce(t *testing.T) {
	// Not parallel: useEmptyDisplayCache replaces the process's display cache.
	for _, bound := range []int64{1024, 2048} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			useEmptyDisplayCache(t, bound)
			first := TextSum("A tree to evict.")
			PutStoredDisplayTree(first, DisplayLatest, json.RawMessage(`{}`))
			sum := TextSum("A tree that fills the cache.")
			tree := make(json.RawMessage, DisplayTreeLongestKept())
			PutStoredDisplayTree(sum, DisplayLatest, tree)
			if _, held := DisplayGrammarNow().HeldDisplayTree(first, DisplayLatest); held {
				t.Error("a tree stayed beside an entry that should fill the cache")
			}
			if kept, held := DisplayGrammarNow().HeldDisplayTree(sum, DisplayLatest); !held || len(kept) != len(tree) || displayCache().Held() != bound {
				t.Fatalf("the longest kept tree: held=%t length=%d charge=%d, want length=%d charge=%d",
					held, len(kept), displayCache().Held(), len(tree), bound)
			}
			larger := TextSum("One byte too large.")
			PutStoredDisplayTree(larger, DisplayLatest, make(json.RawMessage, len(tree)+1))
			if _, held := DisplayGrammarNow().HeldDisplayTree(larger, DisplayLatest); held {
				t.Error("a tree one byte past the longest kept tree was kept")
			}
		})
	}
}

func TestTheDisplayCacheReadsTheMemoryLimitOnFirstUse(t *testing.T) {
	// Not parallel: the child changes the process's Go memory limit.
	const child = "PMDOC_DISPLAY_CACHE_LIMIT_CHILD"
	if os.Getenv(child) != "1" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTheDisplayCacheReadsTheMemoryLimitOnFirstUse$")
		command.Env = append(os.Environ(), child+"=1", "GOMEMLIMIT=4GiB")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("first-use memory limit: %v\n%s", err, output)
		}
		return
	}

	defer debug.SetMemoryLimit(debug.SetMemoryLimit(2 << 30))
	const markdown = "Only this child reads this display tree."
	tree := DisplayJSON(markdown, DisplayLatest)
	if len(tree) == 0 {
		t.Fatal("the first display read returned no tree")
	}
	if got := displayCacheBound(); got != 128<<20 {
		t.Fatalf("display cache bound = %d, want %d after setting the Go limit before first use", got, 128<<20)
	}
	debug.SetMemoryLimit(8 << 30)
	if got := displayCacheBound(); got != 128<<20 {
		t.Errorf("display cache bound changed after first use: %d, want %d", got, 128<<20)
	}
	if held, ok := DisplayGrammarNow().HeldDisplayTree(TextSum(markdown), DisplayLatest); !ok || !bytes.Equal(held, tree) {
		t.Error("the first display tree was not kept")
	}
}

// A search snippet's tree is the snippet read for display with the match marked: the sentinels
// are gone from the text and the words between them carry DisplayHighlightMark.
func TestDisplaySnippetJSONMarksWhatTheQueryMatched(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	tree := DisplaySnippetJSON("Keep the "+start+"astrolabe"+stop+" here", start, stop, DisplayLatest, DisplayGrammarNow())
	var root struct {
		Content []struct {
			Content []struct {
				Text  string `json:"text"`
				Marks []struct {
					Type string `json:"type"`
				} `json:"marks"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	if len(root.Content) != 1 {
		t.Fatalf("the snippet read as %d blocks, want one paragraph: %s", len(root.Content), tree)
	}
	var text, highlighted strings.Builder
	for _, piece := range root.Content[0].Content {
		text.WriteString(piece.Text)
		for _, mark := range piece.Marks {
			if mark.Type == DisplayHighlightMark {
				highlighted.WriteString(piece.Text)
			}
		}
	}
	if text.String() != "Keep the astrolabe here" {
		t.Errorf("the snippet's text is %q, want it without the sentinels", text.String())
	}
	if highlighted.String() != "astrolabe" {
		t.Errorf("the snippet highlights %q, want the matched word", highlighted.String())
	}
}

// A search hit's snippet is cut (SearchSnippet) and drawn (DisplaySnippetJSON) in the grammar of
// the text it is cut from: a version stamped for the math grammar draws `$x$` as a formula, and
// one stamped for the base grammar draws it as text, as text with no stamp is drawn on a build
// that does not create math (DisplayGrammarNow). The match is marked in each.
func TestASearchSnippetIsDrawnInTheGrammarOfTheTextItIsCutFrom(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	const source = "The astrolabe costs $x$ here."
	headline := "The " + start + "astrolabe" + stop + " costs $x$ here."
	for _, row := range []struct {
		name    string
		grammar DisplayGrammar
		formula bool
	}{
		{"a version stamped for the math grammar", DisplayRenderingGrammar(true), true},
		{"a version stamped for the base grammar", DisplayRenderingGrammar(false), false},
		{"a text with no stamp", DisplayGrammarNow(), createsMath()},
	} {
		t.Run(row.name, func(t *testing.T) {
			snippet := SearchSnippet(headline, source, start, stop, DisplayLatest, row.grammar).Markdown
			tree := DisplaySnippetJSON(snippet, start, stop, DisplayLatest, row.grammar)
			var text, highlighted strings.Builder
			var formulas []string
			for _, run := range snippetRuns(t, tree) {
				if run.node == "math_inline" {
					formulas = append(formulas, run.text)
					continue
				}
				text.WriteString(run.text)
				if run.highlighted {
					highlighted.WriteString(run.text)
				}
			}
			if highlighted.String() != "astrolabe" {
				t.Errorf("the snippet highlights %q, want the matched word: %s", highlighted.String(), tree)
			}
			if row.formula {
				if !slices.Equal(formulas, []string{"x"}) || strings.Contains(text.String(), "$") {
					t.Errorf("the snippet draws the formulas %q and the text %q, want the formula x and no dollar: %s", formulas, text.String(), tree)
				}
			} else if len(formulas) != 0 || !strings.Contains(text.String(), "costs $x$ here.") {
				t.Errorf("the snippet draws the formulas %q and the text %q, want $x$ as text: %s", formulas, text.String(), tree)
			}
		})
	}
}

// An empty sentinel is none: it cuts nothing, so a snippet read with one comes back with its text
// whole and the other sentinel taken out. An empty start opens no highlight, and an empty stop
// closes none.
func TestDisplaySnippetJSONReadsAnEmptySentinelAsNone(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	for _, test := range []struct {
		name, markdown, start, stop string
		highlighted                 []string
	}{
		{name: "an empty start", markdown: "Keep the " + stop + "astrolabe here", stop: stop},
		{
			name:        "an empty stop",
			markdown:    "Keep the " + start + "astrolabe here",
			start:       start,
			highlighted: []string{"astrolabe here"},
		},
		{name: "both empty", markdown: "Keep the astrolabe here"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := DisplaySnippetJSON(test.markdown, test.start, test.stop, DisplayLatest, DisplayGrammarNow())
			text, highlighted := readHTMLSnippet(t, tree)
			if text != "Keep the astrolabe here" {
				t.Errorf("the snippet %q reads %q, want its text without the sentinel: %s", test.markdown, text, tree)
			}
			if !slices.Equal(highlighted, test.highlighted) {
				t.Errorf("the snippet %q highlights %q, want %q: %s", test.markdown, highlighted, test.highlighted, tree)
			}
		})
	}
}

// A headline the window cut is balanced by SearchSnippet before DisplaySnippetJSON reads it, so
// the palette is shown no delimiter the parser would have paired across the cut. The headline is
// ts_headline's for this source (fragment_test.go, "a long body cut in the middle of prose").
func TestDisplaySnippetJSONReadsTheBalancedSnippet(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	source := "Some words open the comment before the bold part. **one two three four five six seven eight nine " +
		"ten eleven twelve thirteen fourteen fifteen sixteen the new anchor build today** and then more words " +
		"after it for the rest of the week until friday comes around again"
	headline := "eight nine ten eleven twelve thirteen fourteen fifteen sixteen the new " + start + "anchor" + stop +
		" build today** and then more words after it for the rest"
	tree := DisplaySnippetJSON(SearchSnippet(headline, source, start, stop, DisplayLatest, DisplayGrammarNow()).Markdown, start, stop, DisplayLatest, DisplayGrammarNow())
	if bytes.Contains(tree, []byte("**")) {
		t.Errorf("the cut's unmatched delimiter reached the tree: %s", tree)
	}
	if bytes.Contains(tree, []byte("strong")) {
		t.Errorf("the cut's unmatched delimiter opened a mark: %s", tree)
	}
}

// snippetRun is one inline node of a snippet tree's first paragraph: its type, its text (for a
// node that holds text nodes, as a formula holds its source, theirs), the href of its link mark
// where it has one, and whether it carries DisplayHighlightMark.
type snippetRun struct {
	node        string
	text        string
	href        string
	highlighted bool
}

// snippetRuns decodes a one-paragraph snippet tree into its runs.
func snippetRuns(t *testing.T, tree []byte) []snippetRun {
	t.Helper()
	var root struct {
		Content []struct {
			Content []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				Marks []struct {
					Type  string `json:"type"`
					Attrs struct {
						Href string `json:"href"`
					} `json:"attrs"`
				} `json:"marks"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	if len(root.Content) != 1 {
		t.Fatalf("the snippet read as %d blocks, want one paragraph: %s", len(root.Content), tree)
	}
	var runs []snippetRun
	for _, piece := range root.Content[0].Content {
		run := snippetRun{node: piece.Type, text: piece.Text}
		for _, child := range piece.Content {
			run.text += child.Text
		}
		for _, mark := range piece.Marks {
			switch mark.Type {
			case "link":
				run.href = mark.Attrs.Href
			case DisplayHighlightMark:
				run.highlighted = true
			}
		}
		runs = append(runs, run)
	}
	return runs
}

// A search that matched a link's address marks that address in the link's href as well as in its
// words: ts_headline reads `[dispatch://CORE-1](dispatch://CORE-1)`, which is how a document
// stores the autolink `<dispatch://CORE-1>`, as words like any other. The headlines below are
// PostgreSQL 18's own for these sources searched for CORE with headlineOptions (measured
// 2026-11-14). Only the words carry the highlight: the href is the address itself, so
// the browser still reads it as a reference, and the sentinels in it start and stop nothing, so
// the words after the link stay plain.
func TestASnippetMarksALinksWordsAndNeverItsAddress(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	marked := start + "CORE" + stop
	for _, test := range []struct {
		name, source, headline, text, highlighted string
	}{
		{
			name:        "an autolink",
			source:      "See [dispatch://CORE-1](dispatch://CORE-1) since Monday.",
			headline:    marked + "-1](dispatch://" + marked + "-1) since Monday",
			text:        "See dispatch://CORE-1 since Monday.",
			highlighted: "CORE",
		},
		{
			name:     "a worded link",
			source:   "See [the design](dispatch://CORE-1) since Monday.",
			headline: "design](dispatch://" + marked + "-1) since Monday",
			text:     "See the design since Monday.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			snippet := SearchSnippet(test.headline, test.source, start, stop, DisplayLatest, DisplayGrammarNow()).Markdown
			tree := DisplaySnippetJSON(snippet, start, stop, DisplayLatest, DisplayGrammarNow())
			var text, highlighted strings.Builder
			linked := false
			for _, run := range snippetRuns(t, tree) {
				text.WriteString(run.text)
				if run.highlighted {
					highlighted.WriteString(run.text)
				}
				if run.href == "" {
					continue
				}
				linked = true
				if run.href != "dispatch://CORE-1" {
					t.Errorf("the link over %q points at %q, want dispatch://CORE-1", run.text, run.href)
				}
			}
			if !linked {
				t.Errorf("the snippet lost its link: %s", tree)
			}
			if text.String() != test.text {
				t.Errorf("the snippet reads %q, want %q", text.String(), test.text)
			}
			if highlighted.String() != test.highlighted {
				t.Errorf("the snippet highlights %q, want %q: %s", highlighted.String(), test.highlighted, tree)
			}
		})
	}
}

// No sentinel survives into a snippet's tree, wherever in the markdown the query matched: every
// attribute a reading fills from the text - an address, a caption, a title, a code block's
// language, a footnote's label - is shown the reader as something other than marked words, so the
// highlight is taken out of it rather than drawn. An html node's value, inline HTML's included, is
// cut around the marked word instead, since the web draws an html node as its text
// (TestASnippetMarksAMatchInsideHTML), and no sentinel reaches it either.
func TestNoSentinelReachesASnippetsAttributes(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	marked := start + "CORE" + stop
	for _, markdown := range []string{
		"See [dispatch://" + marked + "-1](dispatch://" + marked + "-1 \"" + marked + "\") now.",
		"See <https://example.com/" + marked + "> now.",
		"See https://example.com/" + marked + " now.",
		"![shot " + marked + "](dispatch://" + marked + "-1/artifact/shot-png@v1 \"a " + marked + "\")",
		"```" + start + "go" + stop + "\nx := 1\n```\n",
		"A <span title=\"" + marked + "\">x</span> here",
		"A note[^" + marked + "].\n\n[^" + marked + "]: The " + marked + " note.\n",
	} {
		tree := DisplaySnippetJSON(markdown, start, stop, DisplayLatest, DisplayGrammarNow())
		if bytes.Contains(tree, []byte(start)) || bytes.Contains(tree, []byte(stop)) {
			t.Errorf("a sentinel of %q reached the tree: %s", markdown, tree)
		}
	}
}

// A match inside HTML is marked in the snippet's tree as it is in the HTML snippet. The display
// read draws a block of HTML as an html node holding the HTML in its value, which the web draws
// as its text, so the walk cuts that value around the marked word. Each headline below is what
// PostgreSQL 18.7 answers for zqai in its body with headlineOptions, ts_headline writing each tag
// as a space, so a headline never holds a tag. For the <details> body the headline holds those
// spaces, and SearchSnippet sets the tags back. For `<p>Use the zqai rig</p>` the headline is the
// marked zqai alone: a short body whose headline stands in it as it is, which SearchSnippet
// answers whole with zqai marked and no tag to set back. Either way the snippet is the whole body,
// one block of HTML. The reader sees, html values and text together, the source without the
// sentinels, and the matched word alone marked.
func TestASnippetMarksAMatchInsideHTML(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	const details = "<details>\n<summary>Notes</summary>\nThe <b>zqai</b> rig\n</details>"
	for _, test := range []struct{ name, snippet, text string }{
		{
			name:    "a block of HTML set back into its headline",
			snippet: SearchSnippet("Notes \nThe  "+start+"zqai"+stop, details, start, stop, DisplayLatest, DisplayGrammarNow()).Markdown,
			text:    details,
		},
		{
			name:    "a short body whose headline stands in it as it is",
			snippet: SearchSnippet(start+"zqai"+stop, "<p>Use the zqai rig</p>", start, stop, DisplayLatest, DisplayGrammarNow()).Markdown,
			text:    "<p>Use the zqai rig</p>",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := DisplaySnippetJSON(test.snippet, start, stop, DisplayLatest, DisplayGrammarNow())
			if bytes.Contains(tree, []byte(start)) || bytes.Contains(tree, []byte(stop)) {
				t.Errorf("a sentinel of %q reached the tree: %s", test.snippet, tree)
			}
			text, highlighted := readHTMLSnippet(t, tree)
			if text != test.text {
				t.Errorf("the snippet %q reads %q, want %q: %s", test.snippet, text, test.text, tree)
			}
			if want := []string{"zqai"}; !slices.Equal(highlighted, want) {
				t.Errorf("the snippet %q highlights %q, want %q: %s", test.snippet, highlighted, want, tree)
			}
		})
	}
}

// readHTMLSnippet is what a reader sees in a snippet tree: every text node's text and every html
// node's value in document order, and the text of each node carrying DisplayHighlightMark.
func readHTMLSnippet(t *testing.T, tree []byte) (string, []string) {
	t.Helper()
	type node struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Attrs struct {
			Value string `json:"value"`
		} `json:"attrs"`
		Marks []struct {
			Type string `json:"type"`
		} `json:"marks"`
		Content []node `json:"content"`
	}
	var root node
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	var text strings.Builder
	var highlighted []string
	var walk func(node)
	walk = func(current node) {
		switch current.Type {
		case "html":
			text.WriteString(current.Attrs.Value)
		case "text":
			text.WriteString(current.Text)
		}
		for _, mark := range current.Marks {
			if mark.Type == DisplayHighlightMark {
				highlighted = append(highlighted, current.Text)
			}
		}
		for _, child := range current.Content {
			walk(child)
		}
	}
	walk(root)
	return text.String(), highlighted
}

// A search snippet read in DisplayBody drops HTML comments - whether the footer stands on its own
// block or inline, and whether or not highlight sentinels fell inside the comment - while keeping
// the matched words and their highlight. Read in DisplayLatest, the same snippet keeps its html
// node, as a document hit must.
func TestDisplaySnippetJSONBodyModeDropsHTMLComments(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	const footer = `<!-- legion: {"session":"s1","phase":"retro"} -->`
	for _, tc := range []struct {
		name, snippet, wantText, wantHighlighted string
	}{
		{
			name:            "block footer",
			snippet:         "Keep the " + start + "astrolabe" + stop + " here\n\n" + footer,
			wantText:        "Keep the astrolabe here",
			wantHighlighted: "astrolabe",
		},
		{
			name:            "inline footer",
			snippet:         "Keep the " + start + "astrolabe" + stop + " " + footer + " here",
			wantText:        "Keep the astrolabe  here",
			wantHighlighted: "astrolabe",
		},
		{
			name:            "sentinels inside dropped comment",
			snippet:         "Keep the " + start + "astrolabe" + stop + " <!-- " + start + "legion" + stop + `: {"session":"s1","phase":"retro"} --> here`,
			wantText:        "Keep the astrolabe  here",
			wantHighlighted: "astrolabe",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodyTree := DisplaySnippetJSON(tc.snippet, start, stop, DisplayBody, DisplayGrammarNow())
			if bytes.Contains(bodyTree, []byte(`"type":"html"`)) {
				t.Errorf("DisplayBody snippet kept an html node: %s", bodyTree)
			}
			if bytes.Contains(bodyTree, []byte("legion:")) || bytes.Contains(bodyTree, []byte(start)) || bytes.Contains(bodyTree, []byte(stop)) {
				t.Errorf("DisplayBody snippet leaked footer or sentinel: %s", bodyTree)
			}
			var text, highlighted strings.Builder
			for _, run := range snippetRuns(t, bodyTree) {
				text.WriteString(run.text)
				if run.highlighted {
					highlighted.WriteString(run.text)
				}
			}
			if text.String() != tc.wantText || highlighted.String() != tc.wantHighlighted {
				t.Errorf("DisplayBody snippet text=%q highlighted=%q, want text=%q highlighted=%q: %s",
					text.String(), highlighted.String(), tc.wantText, tc.wantHighlighted, bodyTree)
			}

			latestTree := DisplaySnippetJSON(tc.snippet, start, stop, DisplayLatest, DisplayGrammarNow())
			if !bytes.Contains(latestTree, []byte(`"type":"html"`)) {
				t.Errorf("DisplayLatest snippet dropped its html node: %s", latestTree)
			}
		})
	}
}

func TestDisplayCacheSeparatesInputAndStoredRenderingGrammars(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process's creation policy.
	for _, creating := range []bool{false, true} {
		markdown := "```math\nz\n```\n\n$x$\n"
		if creating {
			markdown = strings.Replace(markdown, "z\n", "w\n", 1)
		}
		func() {
			if creating {
				defer CreateStagedForTest()()
			}
			// Read input first, including its math-language fence on a creating build.
			_ = DisplayJSON(markdown, DisplayVersion)
			for _, math := range []bool{false, true} {
				grammar := DisplayRenderingGrammar(math)
				var root struct {
					Content []struct {
						Type    string `json:"type"`
						Content []struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"content"`
					} `json:"content"`
				}
				tree := grammar.DisplayJSON(markdown, DisplayVersion)
				if err := json.Unmarshal(tree, &root); err != nil {
					t.Fatalf("decode the rendering's tree: %v", err)
				}
				if len(root.Content) != 2 || root.Content[0].Type != "code_block" || len(root.Content[1].Content) != 1 {
					t.Fatalf("the rendering's tree does not hold code followed by one inline value: %s", tree)
				}
				inline := root.Content[1].Content[0]
				if math && inline.Type != "math_inline" || !math && (inline.Type != "text" || inline.Text != "$x$") {
					t.Fatalf("creating %t, math %t: the inline reading is %+v: %s", creating, math, inline, tree)
				}
			}
		}()
	}
}

func TestMathSnippetTreesReadOpenBlocksAsOrdinaryMarkdown(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	walk := mathReadingCorpus(t)
	display, equation, fence := walk.display, walk.equation, walk.fence
	displayAt, equationAt, fenceAt := strings.IndexByte(display, '\n')+1, strings.IndexByte(equation, '\n')+1, strings.IndexByte(fence, '\n')+1
	for _, row := range []struct {
		name, cut string
		// unlabelled is whether the ordinary tree's code block is the math fence the cut leaves
		// open, which the cut answers with no language.
		unlabelled bool
	}{
		{"display opener", display[:displayAt-1], false},
		{"equation opener", equation[:equationAt-1], false},
		{"math fence opener", fence[:fenceAt-1], true},
		{"display source", display[:displayAt+3], false},
		{"equation source", equation[:equationAt+3], false},
		{"fence source", fence[:fenceAt+3], true},
		{"window starts in display", display[displayAt:], false},
		{"window starts in equation", equation[equationAt:], false},
		{"window starts in fence", fence[fenceAt:], false},
	} {
		t.Run("search-result: "+row.name, func(t *testing.T) {
			ordinary := DisplayRenderingGrammar(false).DisplayJSON(row.cut, DisplayBody)
			want := displayJSONShape(t, ordinary, row.unlabelled)
			for _, grammar := range []DisplayGrammar{DisplayGrammarNow(), DisplayRenderingGrammar(false)} {
				if created := DisplaySnippetJSON(row.cut, snippetStart, snippetStop, DisplayBody, grammar); !bytes.Equal(displayJSONShape(t, created, false), want) {
					t.Fatalf("cut %q = %s, want %s", row.cut, created, want)
				}
			}
		})
	}
}

// displayJSONShape is tree, a display tree's encoding, encoded again with its keys in one order,
// and where unlabelled is set with the language taken off each code block whose language is math,
// as a cut read answers a math-language fence it leaves open.
func displayJSONShape(t *testing.T, tree []byte, unlabelled bool) []byte {
	t.Helper()
	var root any
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	taken := 0
	var visit func(value any)
	visit = func(value any) {
		node, _ := value.(map[string]any)
		if attrs, _ := node["attrs"].(map[string]any); unlabelled && node["type"] == "code_block" && attrs["language"] == "math" {
			attrs["language"] = nil
			taken++
		}
		children, _ := node["content"].([]any)
		for _, child := range children {
			visit(child)
		}
	}
	visit(root)
	if unlabelled && taken == 0 {
		t.Fatalf("the tree %s holds no math-language code", tree)
	}
	encoded, err := json.Marshal(root)
	if err != nil {
		t.Fatalf("encode the tree: %v", err)
	}
	return encoded
}

// snippetMathSources is the source of each formula raw, a snippet's display tree, draws, in order.
func snippetMathSources(t *testing.T, raw []byte) []string {
	t.Helper()
	type node struct {
		Type    string  `json:"type"`
		Text    string  `json:"text"`
		Content []*node `json:"content"`
	}
	var tree node
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	var sources []string
	var visit func(*node)
	visit = func(current *node) {
		if current.Type == "math_block" || current.Type == "math_inline" {
			var source strings.Builder
			for _, child := range current.Content {
				source.WriteString(child.Text)
			}
			sources = append(sources, source.String())
			return
		}
		for _, child := range current.Content {
			visit(child)
		}
	}
	visit(&tree)
	return sources
}

func TestMathSearchWindowsKeepOnlyWholeSourceFormulas(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	words := "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty anchor "
	walk := mathReadingCorpus(t)
	display, equation, fence := walk.display, walk.equation, walk.fence
	displayAt, equationAt, fenceAt := strings.IndexByte(display, '\n')+1, strings.IndexByte(equation, '\n')+1, strings.IndexByte(fence, '\n')+1
	displaySource, fenceSource := strings.Split(display, "\n")[1], strings.Split(fence, "\n")[1]
	for _, row := range []struct {
		name, source, window string
		want                 []string
	}{
		{"window ends in display source", words + "\n\n" + display + "\n\nAfter.", words + "\n\n" + display[:displayAt+3], nil},
		{"window ends in equation source", words + "\n\n" + equation + "\n\nAfter.", words + "\n\n" + equation[:equationAt+3], nil},
		{"window ends in fenced source", words + "\n\n" + fence + "\n\nAfter.", words + "\n\n" + fence[:fenceAt+3], []string{fenceSource}},
		{"whole display before the cut", display + "\n\n" + words + strings.Repeat(" tail", 30), display + "\n\n" + words, []string{displaySource}},
		{"window starts in display source", display + "\n\n" + words + strings.Repeat(" tail", 30), display[displayAt:] + "\n\n" + words, nil},
		{"window starts in equation source", equation + "\n\n" + words + strings.Repeat(" tail", 30), equation[equationAt:] + "\n\n" + words, nil},
		{"window starts in fenced source", fence + "\n\n" + words + strings.Repeat(" tail", 30), fence[fenceAt:] + "\n\n" + words, []string{fenceSource}},
		{"window cannot read inline dollars from inside display source", "$$\n\\text{Compare $x^2$}\n$$\n\n" + words + strings.Repeat(" tail", 30), "\\text{Compare $x^2$}\n$$\n\n" + words, []string{`\text{Compare $x^2$}`}},
		{"two cut boundaries cannot pair the first closer with the second opener", display + "\n\n" + words + "\n\n" + display, display[displayAt:] + "\n\n" + words + "\n\n" + display[:displayAt+3], []string{displaySource, displaySource}},
	} {
		t.Run("search-result: "+row.name, func(t *testing.T) {
			headline := strings.Replace(row.window, "anchor", snippetStart+"anchor"+snippetStop, 1)
			snippet := SearchSnippet(headline, row.source, snippetStart, snippetStop, DisplayBody, DisplayGrammarNow()).Markdown
			raw := DisplaySnippetJSON(snippet, snippetStart, snippetStop, DisplayBody, DisplayGrammarNow())
			if sources := snippetMathSources(t, raw); !slices.Equal(sources, row.want) {
				t.Fatalf("snippet %q draws %q, want %q: %s", snippet, sources, row.want, raw)
			}
			ordinary := DisplaySnippetJSON(snippet, snippetStart, snippetStop, DisplayBody, DisplayRenderingGrammar(false))
			t.Logf("source=%q\nheadline=%q\nsnippet=%q\ncreated_tree=%s\nordinary_tree=%s", row.source, headline, snippet, raw, ordinary)
			if bytes.Contains(ordinary, []byte(`"type":"math_`)) {
				t.Fatalf("ordinary snippet draws math: %s", ordinary)
			}
			if !bytes.Contains(raw, []byte(`"type":"searchHighlight"`)) {
				t.Fatalf("snippet lost the query's match: %s", raw)
			}
		})
	}
}

// TestMathSearchWindowsDrawNoFormulaFromInsideAnInlineSource windows each corpus line that is one
// formula whose source holds other dollars so the window ends after each byte of it, and so it
// starts there: the snippet draws that formula whole or no formula at all.
func TestMathSearchWindowsDrawNoFormulaFromInsideAnInlineSource(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	const lead = "Before "
	words := "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty anchor"
	tail := strings.Repeat(" tail", 30)
	nested := 0
	for index, line := range mathDollarTryLines(t) {
		formula := line[1 : len(line)-1]
		if !strings.Contains(formula, "$") || !slices.Equal(mathSources(DisplayGrammarNow().ReadForDisplay(line, DisplayBody)), []string{formula}) {
			continue
		}
		nested++
		t.Run(fmt.Sprintf("search-result: corpus line %d windowed at each byte", index), func(t *testing.T) {
			ends, starts := words+" "+line+tail, lead+line+" "+words+tail
			for at := 1; at < len(line); at++ {
				for _, window := range []struct{ source, headline string }{
					{ends, ends[:len(words)+1+at]},
					{starts, starts[len(lead)+at : len(lead)+len(line)+1+len(words)]},
				} {
					headline := strings.Replace(window.headline, "anchor", snippetStart+"anchor"+snippetStop, 1)
					snippet := SearchSnippet(headline, window.source, snippetStart, snippetStop, DisplayBody, DisplayGrammarNow()).Markdown
					raw := DisplaySnippetJSON(snippet, snippetStart, snippetStop, DisplayBody, DisplayGrammarNow())
					if sources := snippetMathSources(t, raw); len(sources) > 0 && !slices.Equal(sources, []string{formula}) {
						t.Fatalf("snippet %q of headline %q draws %q, want %q whole or no formula: %s", snippet, headline, sources, formula, raw)
					}
					if !bytes.Contains(raw, []byte(`"type":"searchHighlight"`)) {
						t.Fatalf("snippet %q lost the query's match: %s", snippet, raw)
					}
				}
			}
		})
	}
	if nested == 0 {
		t.Fatal("the corpus holds no line that is one formula whose source holds dollars")
	}
}

func TestMathSearchRunStopsAfterACompleteFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	fence := mathReadingCorpus(t).fence
	words := "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty anchor "
	source := words + "\n\n" + fence + "\n\nAfter."
	headline := strings.Replace(words, "anchor", snippetStart+"anchor"+snippetStop, 1) + "\n\n" + fence[:strings.IndexByte(fence, '\n')+4]
	t.Run("search-result: a complete fence at the end of a containing-block run needs no following line feed", func(t *testing.T) {
		got := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayBody, DisplayGrammarNow()).Markdown
		want := strings.Replace(words, "anchor", snippetStart+"anchor"+snippetStop, 1) + "\n\n" + fence
		if got != want {
			t.Fatalf("containing-block run = %q, want %q without the unrelated paragraph", got, want)
		}
	})
}

func TestMathCutCacheKeepsFenceLanguagesSeparate(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	walk := mathReadingCorpus(t)
	for _, creating := range []bool{false, true, false} {
		func() {
			if creating {
				defer CreateStagedForTest()()
			}
			for _, math := range []bool{false, true} {
				for _, complete := range []bool{false, true} {
					markdown := walk.fence
					if !complete {
						markdown = markdown[:strings.IndexByte(markdown, '\n')+4]
					}
					grammar := DisplayRenderingGrammar(math)
					base := DisplayRenderingGrammar(false).DisplayJSON(markdown, DisplayVersion)
					for _, cut := range []bool{false, true, false, true} {
						read := grammar
						if cut {
							read = read.Cut()
						}
						raw := read.DisplayJSON(markdown, DisplayVersion)
						want := DisplayRenderingGrammar(false).ReadForDisplay(markdown, DisplayVersion)
						if creating && cut && !complete {
							unlabelledMathFences(want)
						}
						expected, err := json.Marshal(want.toDisplayJSON())
						if err != nil {
							t.Fatal(err)
						}
						if !bytes.Equal(raw, expected) {
							t.Fatalf("creating=%t math=%t cut=%t whole=%t: cached tree = %s, want %s", creating, math, cut, complete, raw, expected)
						}
						stored := read.DisplayTreeToStore(markdown, DisplayVersion)
						if len(stored) > 0 {
							if !bytes.Equal(stored, base) {
								t.Fatalf("cut-dependent tree is shareable: %s, want %s", stored, base)
							}
						}
						if creating && cut && !complete && read.CanStore(markdown) {
							t.Fatal("an open math-language fence's cut tree is shareable")
						}
					}
				}
			}
		}()
	}
}
