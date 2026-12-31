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

func TestDisplayJSONIsTheDisplayReadsTreeAndIsKept(t *testing.T) {
	t.Parallel()
	const markdown = "A **bold** line nothing else in this package reads.\n"
	tree := DisplayJSONWithout(markdown, DisplayLatest, nil)
	want, err := json.Marshal(ReadForDisplay(markdown, DisplayLatest).toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display read: %v", err)
	}
	if !bytes.Equal(tree, want) {
		t.Errorf("DisplayJSONWithout =\n\t%s\nwant ReadForDisplay's\n\t%s", tree, want)
	}
	if again := DisplayJSONWithout(markdown, DisplayLatest, nil); &again[0] != &tree[0] {
		t.Errorf("a second read of the same text built the tree again")
	}
	if DisplayJSONWithout("", DisplayLatest, nil) != nil {
		t.Errorf("an empty text was read as a tree")
	}
}

//nolint:paralleltest // useEmptyDisplayCache replaces the process's display cache.
func TestDisplayJSONBoundedColdAndWarmLimits(t *testing.T) {
	useEmptyDisplayCache(t, 1<<20)
	const markdown = "[**x**](https://example.test/?a=1&b=2)"
	const want = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"x","marks":[{"type":"link","attrs":{"href":"https://example.test/?a=1\u0026b=2"}},{"type":"strong","attrs":{"marker":"*"}}]}]}]}`
	const exactBytes = 207
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		sum := TextSum(markdown)
		if _, held := HeldDisplayTree(sum, mode); held {
			t.Fatalf("mode %d started warm", mode)
		}
		if got, fits := DisplayJSONBounded(markdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d cold refusal: got %s, fits %v", mode, got, fits)
		}
		if _, held := HeldDisplayTree(sum, mode); held {
			t.Fatalf("mode %d cached a refused tree", mode)
		}
		got, fits := DisplayJSONBounded(markdown, mode, exactBytes)
		if !fits || string(got) != want || len(got) != exactBytes {
			t.Fatalf("mode %d exact fit: got %s (%d bytes), fits %v", mode, got, len(got), fits)
		}
		held, ok := HeldDisplayTree(sum, mode)
		if !ok || len(held) != exactBytes || &held[0] != &got[0] {
			t.Fatalf("mode %d did not cache the complete fitting tree", mode)
		}
		builds := DisplayTreeBuilds()
		if got, fits := DisplayJSONBounded(markdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d warm refusal: got %s, fits %v", mode, got, fits)
		}
		if DisplayTreeBuilds() != builds {
			t.Fatalf("mode %d rebuilt an oversized cached tree", mode)
		}
		again, fits := DisplayJSONBounded(markdown, mode, exactBytes)
		if !fits || &again[0] != &held[0] {
			t.Fatalf("mode %d did not reuse the fitting cached tree", mode)
		}
		if normal := DisplayJSONWithout(markdown, mode, nil); string(normal) != want {
			t.Fatalf("mode %d refusal changed unbounded output: %s", mode, normal)
		}
		const storedMarkdown = markdown + "\n"
		storedSum := TextSum(storedMarkdown)
		PutStoredDisplayTree(storedSum, mode, held)
		if got, fits := DisplayJSONBounded(storedMarkdown, mode, exactBytes-1); fits || got != nil {
			t.Fatalf("mode %d oversized stored cache entry: got %s, fits %v", mode, got, fits)
		}
		if got, fits := DisplayJSONBounded(storedMarkdown, mode, exactBytes); !fits || &got[0] != &held[0] {
			t.Fatalf("mode %d did not reuse a fitting stored cache entry", mode)
		}
	}
}

func TestDisplayJSONBoundedEmptyAndNegativeLimits(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, 1} {
		if got, fits := DisplayJSONBounded("", DisplayLatest, limit); !fits || got != nil {
			t.Fatalf("empty text at limit %d: got %s, fits %v", limit, got, fits)
		}
	}
	for _, markdown := range []string{"", "text"} {
		if got, fits := DisplayJSONBounded(markdown, DisplayLatest, -1); fits || got != nil {
			t.Fatalf("negative limit with %q: got %s, fits %v", markdown, got, fits)
		}
	}
	if got, fits := ReadForDisplay("text", DisplayLatest).DisplayJSONBounded(-1); fits || got != nil {
		t.Fatalf("negative parsed-tree limit: got %s, fits %v", got, fits)
	}
}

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

//nolint:paralleltest // useEmptyDisplayCache replaces the process's display cache.
func TestDisplayTreeLongestKeptFillsTheCacheInForce(t *testing.T) {
	for _, bound := range []int64{1024, 2048} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			useEmptyDisplayCache(t, bound)
			first := TextSum("A tree to evict.")
			PutStoredDisplayTree(first, DisplayLatest, json.RawMessage(`{}`))
			sum := TextSum("A tree that fills the cache.")
			tree := make(json.RawMessage, DisplayTreeLongestKept())
			PutStoredDisplayTree(sum, DisplayLatest, tree)
			if _, held := HeldDisplayTree(first, DisplayLatest); held {
				t.Error("a tree stayed beside an entry that should fill the cache")
			}
			if kept, held := HeldDisplayTree(sum, DisplayLatest); !held || len(kept) != len(tree) || displayCache().Held() != bound {
				t.Fatalf("the longest kept tree: held=%t length=%d charge=%d, want length=%d charge=%d",
					held, len(kept), displayCache().Held(), len(tree), bound)
			}
			larger := TextSum("One byte too large.")
			PutStoredDisplayTree(larger, DisplayLatest, make(json.RawMessage, len(tree)+1))
			if _, held := HeldDisplayTree(larger, DisplayLatest); held {
				t.Error("a tree one byte past the longest kept tree was kept")
			}
		})
	}
}

//nolint:paralleltest // the child changes the process's Go memory limit.
func TestTheDisplayCacheReadsTheMemoryLimitOnFirstUse(t *testing.T) {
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
	tree := DisplayJSONWithout(markdown, DisplayLatest, nil)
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
	if held, ok := HeldDisplayTree(TextSum(markdown), DisplayLatest); !ok || !bytes.Equal(held, tree) {
		t.Error("the first display tree was not kept")
	}
}

func TestDisplaySnippetJSONMarksWhatTheQueryMatched(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	tree := DisplaySnippetJSON("Keep the "+start+"astrolabe"+stop+" here", start, stop, DisplayLatest)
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
			tree := DisplaySnippetJSON(test.markdown, test.start, test.stop, DisplayLatest)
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

func TestDisplaySnippetJSONReadsTheBalancedSnippet(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	source := "Some words open the comment before the bold part. **one two three four five six seven eight nine " +
		"ten eleven twelve thirteen fourteen fifteen sixteen the new anchor build today** and then more words " +
		"after it for the rest of the week until friday comes around again"
	headline := "eight nine ten eleven twelve thirteen fourteen fifteen sixteen the new " + start + "anchor" + stop +
		" build today** and then more words after it for the rest"
	tree := DisplaySnippetJSON(SearchSnippet(headline, source, start, stop, DisplayLatest).Markdown, start, stop, DisplayLatest)
	if bytes.Contains(tree, []byte("**")) {
		t.Errorf("the cut's unmatched delimiter reached the tree: %s", tree)
	}
	if bytes.Contains(tree, []byte("strong")) {
		t.Errorf("the cut's unmatched delimiter opened a mark: %s", tree)
	}
}

type snippetRun struct {
	text        string
	href        string
	highlighted bool
}

func snippetRuns(t *testing.T, tree []byte) []snippetRun {
	t.Helper()
	var root struct {
		Content []struct {
			Content []struct {
				Text  string `json:"text"`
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
		run := snippetRun{text: piece.Text}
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
			snippet := SearchSnippet(test.headline, test.source, start, stop, DisplayLatest).Markdown
			tree := DisplaySnippetJSON(snippet, start, stop, DisplayLatest)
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
		tree := DisplaySnippetJSON(markdown, start, stop, DisplayLatest)
		if bytes.Contains(tree, []byte(start)) || bytes.Contains(tree, []byte(stop)) {
			t.Errorf("a sentinel of %q reached the tree: %s", markdown, tree)
		}
	}
}

func TestASnippetMarksAMatchInsideHTML(t *testing.T) {
	t.Parallel()
	const start, stop = "\uE000", "\uE001"
	const details = "<details>\n<summary>Notes</summary>\nThe <b>zqai</b> rig\n</details>"
	for _, test := range []struct{ name, snippet, text string }{
		{
			name:    "a block of HTML set back into its headline",
			snippet: SearchSnippet("Notes \nThe  "+start+"zqai"+stop, details, start, stop, DisplayLatest).Markdown,
			text:    details,
		},
		{
			name:    "a short body whose headline stands in it as it is",
			snippet: SearchSnippet(start+"zqai"+stop, "<p>Use the zqai rig</p>", start, stop, DisplayLatest).Markdown,
			text:    "<p>Use the zqai rig</p>",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := DisplaySnippetJSON(test.snippet, start, stop, DisplayLatest)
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
			bodyTree := DisplaySnippetJSON(tc.snippet, start, stop, DisplayBody)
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

			latestTree := DisplaySnippetJSON(tc.snippet, start, stop, DisplayLatest)
			if !bytes.Contains(latestTree, []byte(`"type":"html"`)) {
				t.Errorf("DisplayLatest snippet dropped its html node: %s", latestTree)
			}
		})
	}
}
