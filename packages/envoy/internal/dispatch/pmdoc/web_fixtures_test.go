package pmdoc

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var checkWebFixture = flag.Bool("check", false, "fail when the committed web display fixture is stale instead of writing it")

func pmdocSourceDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("this test binary carries no path for web_fixtures_test.go")
	}
	return filepath.Dir(testcheckout.Runfile(file))
}

func webFixturePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(pmdocSourceDir(t),
		"..", "..", "..", "..", "dispatch", "web", "src", "features", "refs", "__fixtures__",
		"display-trees.json",
	)
}

const (
	webSnippetStart = "\uE000"
	webSnippetStop  = "\uE001"
)

const webMarkedCore1 = webSnippetStart + "CORE" + webSnippetStop + webSnippetStart + "-1" + webSnippetStop

type webFixtureCase struct {
	Name        string          `json:"name"`
	Markdown    string          `json:"markdown"`
	Latest      json.RawMessage `json:"latest"`
	Version     json.RawMessage `json:"version"`
	Snippet     json.RawMessage `json:"snippet,omitempty"`
	BodySnippet json.RawMessage `json:"body_snippet,omitempty"`
}

type webFixtureText struct{ name, markdown string }

func webFixtureTexts(t *testing.T) []webFixtureText {
	t.Helper()
	return []webFixtureText{
		{"formatted-body", "# Deploy\n\nStop the **deploy** and run `make check` first.\n\n- one item\n- two\n"},
		{"one-paragraph", "Stop the deploy and report back.\n"},
		{"a-reference", "Tracked as dispatch://CORE-1 since Monday.\n"},
		{"a-link", "Read [the design](https://example.com/design) first.\n"},
		{"a-picture", "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)\n"},
		{"a-mermaid-block", "Before.\n\n```mermaid\ngraph TD\n  A --> B\n```\n\nAfter.\n"},
		{"a-task-list", "- [x] done\n- [ ] open\n"},
		{
			"a-long-answer",
			"The deploy is held until the migration lands, and the migration is waiting on a " +
				"review nobody has started. I will pick the review up this afternoon and report " +
				"back once the migration is in and the deploy has run to the end.\n",
		},
		{
			"an-answered-decision",
			":::ask{#q2 urgency=\"blocking\" multiple=\"false\" state=\"resolved\" answered_by=\"alice\"" +
				" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;REST&#x22;]\"" +
				" answer=\"Ship REST first.\"}\nWhich transport should we expose?\n\n" +
				"* REST: matches the platform\n:::\n",
		},
		{
			"a-marked-snippet",
			"Stop the " + webSnippetStart + "deploy" + webSnippetStop + " and watch the " +
				webSnippetStart + "port" + webSnippetStop + " it listens on.\n",
		},
		{
			"a-marked-link",
			"Read [the " + webSnippetStart + "design" + webSnippetStop + "](https://example.com/d) first.\n",
		},
		{
			"a-marked-reference",
			"Tracked as dispatch://" + webMarkedCore1 + " since Monday.\n",
		},
		{
			"a-marked-key",
			"Tracked as " + webMarkedCore1 + " since Monday.\n",
		},
		{
			"a-marked-link-to-a-reference",
			"See [the " + webSnippetStart + "design" + webSnippetStop + "](dispatch://CORE-1).\n",
		},
		{
			"a-marked-autolink-to-a-reference",
			"See [dispatch://" + webSnippetStart + "CORE" + webSnippetStop + "-1](dispatch://" +
				webSnippetStart + "CORE" + webSnippetStop + "-1) since Monday.\n",
		},
		{
			"marks-inside-formatting",
			"**" + webSnippetStart + "Bold" + webSnippetStop + "** " + webSnippetStart + "word" +
				webSnippetStop + ", see `" + webSnippetStart + "code" + webSnippetStop + "` here\n",
		},
		{
			"a-mark-on-one-word-alone",
			"Report the " + webSnippetStart + "port" + webSnippetStop +
				" number to the support team before we export\n",
		},
		{
			"a-marked-word-and-reference",
			"Report the " + webSnippetStart + "port" + webSnippetStop +
				" to support before we export dispatch://" + webMarkedCore1 + "\n",
		},
		{
			"a-headline-with-references",
			"Blocked on **dispatch://CORE-2/ask/a1**, see `dispatch://CORE-3`\n",
		},
		{"a-headline-of-emoji", "a" + strings.Repeat("😀", 60) + "\n"},
		{"a-tag-shaped-run", "Use Array<string> here\n"},
		{"a-two-block-title", "**Stop** the deploy\n\n1. one\n2. two\n"},
		{"surfaces-fixture-marked", markedSurfacesFixture(t)},
		{
			"surfaces-picture-marked",
			"The broken " + webSnippetStart + "layout" + webSnippetStop +
				": ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)",
		},
		{"ordered-from-3", "3. Keep the old page.\n4. Then drop it.\n"},
		{"a-document-with-a-footer", "Notes on the " + webSnippetStart + "relay" + webSnippetStop + "\n\n" + webLegionFooter},
		{"table-five", "| Item | State |\n| --- | --- |\n| Fern | Ready |\n| Pine | Held |\n| Ash | Ready |\n| Birch | Held |\n| Oak | Ready |\n"},
		{"table-fifty-one", "| Item | State |\n| --- | --- |\n" + strings.Repeat("| Early | Ready |\n", 50) + "| Last | Held |\n"},
		{"table-in-list", "- Inventory\n\n  | Item | State |\n  | --- | --- |\n  | Willow | Ready |\n"},
		{"table-reference", "| Item | Reference |\n| --- | --- |\n| Elm | dispatch://CORE-1 |\n"},
	}
}

const webLegionFooter = `<!-- legion: {"session":"s1","phase":"retro"} -->`

var webFixtureBodies = []webFixtureText{
	{"body-a-comment-mid-line", webSnippetStart + "zq" + webSnippetStop + " one <!-- gone --> two"},
	{"body-an-unclosed-comment", webSnippetStart + "zq" + webSnippetStop + " unclosed <!-- gone to the end"},
	{"body-an-empty-comment", webSnippetStart + "zq" + webSnippetStop + " <!-->shown"},
	{"body-an-empty-comment-with-a-dash", webSnippetStart + "zq" + webSnippetStop + " <!--->shown"},
	{"body-a-comment-closed-by-a-bang", webSnippetStart + "zq" + webSnippetStop + " a <!--b--!>c"},
	{"body-a-comment-in-a-fence", webSnippetStart + "zq" + webSnippetStop + " fence\n\n```\n<!-- kept -->\n```"},
	{"body-a-comment-in-indented-code", webSnippetStart + "zq" + webSnippetStop + " <!-- a -->\n\n    <!-- indented kept -->"},
	{"body-a-comment-in-a-code-span", webSnippetStart + "zq" + webSnippetStop + " x <!-- a --> `<!-- span kept -->` y"},
	{"body-a-tag", webSnippetStart + "zq" + webSnippetStop + " <img src=x> kept"},
	{"body-comments-in-a-quote", "> " + webSnippetStart + "a" + webSnippetStop + " <!-- x --> b\n>     c <!-- y -->"},
	{"body-comments-in-a-list-item", "- a\n  - b <!-- c -->\n\n    " + webSnippetStart + "para" + webSnippetStop + " <!-- d --> e"},
	{"body-an-opener-before-a-code-block", webSnippetStart + "Use" + webSnippetStop + " <!-- to open a comment:\n\n```html\n<!-- note -->\n```"},
	{"body-an-opener-in-a-code-block", webSnippetStart + "zq" + webSnippetStop + " block\n\n```\n<!--\n```\n\nwords after"},
	{"body-an-opener-in-a-code-span", webOpenerInACodeSpan},
	{"body-an-opener-in-a-code-span-and-a-footer", webOpenerInACodeSpan + "\n\n" + webLegionFooter},
	{"body-a-tag-in-a-sentence", "Fix <Suspense> " + webSnippetStart + "fallback" + webSnippetStop},
	{"body-a-code-span-in-a-comment", webSnippetStart + "x" + webSnippetStop + " <!-- see `y` --> z"},
	{"body-a-backtick-in-a-comment", webSnippetStart + "x" + webSnippetStop + " <!-- a ` --> `b <!-- c` d"},
	{"body-a-comment-with-a-footer", "I saw the " + webSnippetStart + "relay" + webSnippetStop + " drop one\n\n" + webLegionFooter},
	{"body-a-message-with-a-footer", "The " + webSnippetStart + "relay" + webSnippetStop + " is back\n\n" + webLegionFooter},
}

const webOpenerInACodeSpan = "Write `<!--` to open a " + webSnippetStart + "comment" + webSnippetStop + " and `-->` to close it"

func markedSurfacesFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pmdocSourceDir(t), "testdata", "fixtures.json"))
	if err != nil {
		t.Fatalf("read the display corpus: %v", err)
	}
	var documents []struct {
		Name     string `json:"name"`
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(raw, &documents); err != nil {
		t.Fatalf("decode the display corpus: %v", err)
	}
	for _, document := range documents {
		if document.Name != "markdown-surfaces-fixture" {
			continue
		}
		marked := strings.Replace(document.Markdown, "**Bold**",
			"**"+webSnippetStart+"Bold"+webSnippetStop+"**", 1)
		marked = strings.Replace(marked, "- second",
			"- "+webSnippetStart+"second"+webSnippetStop, 1)
		if marked == document.Markdown {
			t.Fatal("markdown-surfaces-fixture no longer holds the words the search row matches")
		}
		return marked
	}
	t.Fatal("the display corpus holds no markdown-surfaces-fixture")
	return ""
}

func TestWebDisplayFixture(t *testing.T) {
	t.Parallel()
	texts := webFixtureTexts(t)
	cases := make([]webFixtureCase, 0, len(texts))
	for _, text := range texts {
		built := webFixtureCase{
			Name:     text.name,
			Markdown: text.markdown,
			Latest:   webDisplayJSON(t, text.markdown, DisplayLatest),
			Version:  webDisplayJSON(t, text.markdown, DisplayVersion),
		}
		if strings.Contains(text.markdown, webSnippetStart) {
			built.Snippet = webSnippetJSON(t, text.markdown, DisplayLatest)
		}
		cases = append(cases, built)
	}
	for _, body := range webFixtureBodies {
		cases = append(cases, webFixtureCase{
			Name:        body.name,
			Markdown:    body.markdown,
			Latest:      webDisplayJSON(t, body.markdown, DisplayLatest),
			Version:     webDisplayJSON(t, body.markdown, DisplayVersion),
			BodySnippet: webSnippetJSON(t, body.markdown, DisplayBody),
		})
	}
	encoded, err := json.MarshalIndent(cases, "", "  ")
	if err != nil {
		t.Fatalf("encode web display fixture: %v", err)
	}
	encoded = append(encoded, '\n')
	path := webFixturePath(t)
	if *checkWebFixture {
		committed, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v (run `go test -tags testhooks ./internal/dispatch/pmdoc/ -run TestWebDisplayFixture`)", path, err)
		}
		if string(committed) != string(encoded) {
			t.Fatalf("the committed web display fixture is stale: run `go test -tags testhooks ./internal/dispatch/pmdoc/ -run TestWebDisplayFixture`")
		}
		t.Logf("web display fixture up to date (%d texts)", len(cases))
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("make the fixture's folder: %v", err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Logf("wrote %d texts to %s", len(cases), path)
}

func TestTheWebFixtureFindsItsFilesFromAnyDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if marked := markedSurfacesFixture(t); !strings.Contains(marked, webSnippetStart) {
		t.Errorf("the marked corpus document holds no sentinel: %q", marked)
	}
	if _, err := os.Stat(webFixturePath(t)); err != nil {
		t.Errorf("the web fixture is not where this build looks for it: %v", err)
	}
}

func webDisplayJSON(t *testing.T, markdown string, mode DisplayMode) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(ReadForDisplay(markdown, mode).toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display tree of %q: %v", markdown, err)
	}
	return encoded
}

func webSnippetJSON(t *testing.T, markdown string, mode DisplayMode) json.RawMessage {
	t.Helper()
	source := strings.NewReplacer(webSnippetStart, "", webSnippetStop, "").Replace(markdown)
	snippet := SearchSnippet(markdown, source, webSnippetStart, webSnippetStop, mode).Markdown
	tree := DisplaySnippetJSON(snippet, webSnippetStart, webSnippetStop, mode)
	if tree == nil {
		t.Fatalf("the snippet of %q read into no tree", markdown)
	}
	return tree
}
