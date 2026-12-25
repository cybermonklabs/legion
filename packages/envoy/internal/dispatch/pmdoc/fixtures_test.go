package pmdoc

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type fixture struct {
	Name               string          `json:"name"`
	Markdown           string          `json:"markdown"`
	PMJSON             json.RawMessage `json:"pm_json"`
	YjsUpdateV1B64     string          `json:"yjs_update_v1_b64"`
	RenderedByMilkdown string          `json:"rendered_by_milkdown"`
	YjsUpdateV1        []byte          `json:"-"`
}

type spliceFixture struct {
	Name        string          `json:"name"`
	Markdown    string          `json:"markdown"`
	From        string          `json:"from"`
	To          string          `json:"to"`
	At          string          `json:"at"`
	Point       string          `json:"point"`
	Replacement string          `json:"replacement"`
	PMJSON      json.RawMessage `json:"pm_json"`
}

type spliceFixtureFile struct {
	Schema string          `json:"schema"`
	Cases  []spliceFixture `json:"cases"`
}

func loadFixtures(t *testing.T) []fixture {
	t.Helper()
	return loadFixtureFile(t, "fixtures.json")
}

func loadFixtureFile(t *testing.T, name string) []fixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixtures: %v (run `bun run gen` in pmdoc/gen)", err)
	}

	var fixtures []fixture
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatalf("decode fixtures: %v", err)
	}
	if len(fixtures) == 0 {
		t.Fatalf("%s holds no fixtures", name)
	}
	for i := range fixtures {
		b, err := base64.StdEncoding.DecodeString(fixtures[i].YjsUpdateV1B64)
		if err != nil {
			t.Fatalf("fixture %s: decode update: %v", fixtures[i].Name, err)
		}
		fixtures[i].YjsUpdateV1 = b
	}
	return fixtures
}

func FromJSON(b []byte) (*Node, error) {
	return decodeJSON(b, true)
}

func decodeJSON(b []byte, normalizeImageLinks bool) (*Node, error) {
	var j jsonNode
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("pmdoc: decode json: %w", err)
	}
	n := j.toNode(normalizeImageLinks)
	sortNodeMarks(n)
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return n, nil
}

func (j *jsonNode) toNode(normalizeImageLinks bool) *Node {
	if normalizeImageLinks && j.Type == "image" {
		normalizeImageLinkAttrs(j.Attrs)
	}
	n := &Node{Type: j.Type, Attrs: decodeNodeAttrs(j.Type, j.Attrs, false, false), Text: j.Text}
	for _, m := range j.Marks {
		n.Marks = append(n.Marks, Mark{Type: m.Type, Attrs: decodeMarkAttrs(m.Type, m.Attrs, false)})
	}
	for _, c := range j.Content {
		n.Children = append(n.Children, c.toNode(normalizeImageLinks))
	}
	return n
}

func TestDifferentialImageLinkDefaultsKeepTheWholeImageGate(t *testing.T) {
	t.Parallel()
	markdown := "[![x](i.png \"picture\")](https://u.test)\n"
	tree, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := diffJSON(tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, title, link, linkTitle string
		correct                      bool
	}{
		{"empty link title", "picture", "https://u.test", "", true},
		{"lost link", "picture", "", "", false},
		{"changed link", "picture", "https://other.test", "", false},
		{"changed link title", "picture", "https://u.test", "other", false},
		{"changed picture title", "other", "https://u.test", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			reading := &diffReading{PM: fmt.Appendf(nil, `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"src":"i.png","alt":"x","title":%q,"link":%q,"linkTitle":%q}}]}]}`, row.title, row.link, row.linkTitle)}
			source, refused := diffRead(reading)
			if refused || source == nil {
				t.Fatalf("diffRead refused browser JSON: %s", reading.PM)
			}
			side := judge(diffDump{Tree: raw, Render: &markdown, ReadsBack: true}, source, diffRenderings{Render: reading})
			if side.correct != row.correct {
				t.Errorf("whole-image document correct = %t, want %t", side.correct, row.correct)
			}
			if row.correct {
				images, kept := linkedImages(source), linkedImages(side.tree)
				if len(images) != 1 || len(kept) != 1 || !keepsLink(images[0], kept[0]) {
					t.Error("the whole-image gate did not keep the browser image's link")
				}
			}
		})
	}
}

func loadSpliceFixtures(t *testing.T) []spliceFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "splices.json"))
	if err != nil {
		t.Fatalf("read splice fixtures: %v (run `bun run gen` in pmdoc/gen)", err)
	}
	var fixtureFile spliceFixtureFile
	if err := json.Unmarshal(raw, &fixtureFile); err != nil {
		t.Fatalf("decode splice fixtures: %v", err)
	}
	if fixtureFile.Schema != "pmdoc/replace-range-oracle/v1" {
		t.Fatalf("splice fixture schema = %q", fixtureFile.Schema)
	}
	return fixtureFile.Cases
}

func TestFixturesAreWithinSchema(t *testing.T) {
	t.Parallel()
	fixtures := loadFixtures(t)
	wantNames := []string{
		"adjacent-lists", "ask-answer-holding-a-backslash-escape", "ask-answered", "ask-in-list-nested-33-deep",
		"ask-in-list-nested-8-deep", "ask-in-quotes-nested-16-deep", "ask-in-quotes-nested-60-deep",
		"ask-opening-with-a-list", "ask-taking-several-answers", "ask",
		"bare-address-after-punctuation", "bare-addresses-each-with-its-own-host",
		"bare-addresses-the-tokenizer-reads-inside-an-address", "bare-person-address-holding-a-dot",
		"bare-person-address-holding-a-hyphen", "bare-url-trailing-punctuation",
		"bare-url", "blockquote", "browser-list-spacing",
		"byte-order-mark-as-a-character-reference-opening-a-later-run", "byte-order-mark-as-a-character-reference",
		"byte-order-mark-before-a-checked-task", "byte-order-mark-before-a-nul-and-crlf-line-endings",
		"byte-order-mark-before-a-task-item-holding-a-comment", "byte-order-mark-before-an-ask-block",
		"byte-order-mark-before-front-matter", "byte-order-mark-in-the-middle-of-a-line",
		"byte-order-marks-two-before-a-heading",
		"callout-blocks", "callout-holding-two-paragraphs", "callout-nested", "callout",
		"carriage-return-references",
		"checked-task-form-then-three-hundred-paragraphs", "checked-task-holding-only-a-block-level-tag",
		"code-directive-example", "code-fence", "code-span-line-ends", "code-span-tag-line-in-containers", "code",
		"definition-callout-holding-an-unclosed-fence",
		"definition-items-spaced-around-callouts-holding-an-unclosed-fence", "delimiter-rows-on-partly-lazy-lines",
		"directive-like-text", "editor-frames-ask", "editor-frames-callout", "editor-frames-check",
		"editor-frames-decision", "editor-frames-plain", "editor-frames-plan_role", "editor-frames-plan_task",
		"editor-frames-reading", "editor-frames-requirement", "email-autolinks-in-a-spec", "emphasis-beside-a-tilde",
		"emphasis-beside-another-marker",
		"emphasis-rule-of-three", "emphasis", "empty-containers", "empty-footnote-definitions-in-quoted-items",
		"empty-items-before-a-block-outside-their-item", "empty-items-holding-the-next-line",
		"empty-items-in-a-quote-after-indented-code", "empty", "escaped-block-markers", "escapes", "explicit-url-space",
		"explicit-url-title", "fence-blank-before-the-block-after-its-container",
		"fence-in-a-quote-unclosed-over-a-tab-line", "fence-indented-in-a-quote-over-shorter-whitespace-lines",
		"fence-indented-over-shorter-whitespace-lines", "fenced-code-whitespace-lines-short-of-the-fence-indent",
		"footnote-block-indents", "footnote-definition-ask-opening-with-a-list", "footnote-ending-in-a-block-in-an-item",
		"footnote-ending-in-a-block", "footnote-label-escapes", "footnote-opening-on-a-later-line", "footnote-placement",
		"footnote-spread-inside-a-quoted-item", "footnote-unreferenced", "footnote", "frontmatter-empty",
		"frontmatter-fence-whitespace", "frontmatter-long-fence", "frontmatter-opener-unclosed", "frontmatter",
		"generated-indented-code-g21-g10436-round6", "generated-indented-code-g21-g11819-round6",
		"generated-indented-code-g21-g1560-round6", "generated-indented-code-g21-g217-round6",
		"generated-indented-code-g21-g5616-round6", "generated-indented-code-g21-g6243-round6",
		"generated-indented-code-g21-g754-round6", "generated-indented-code-g21-g7991-round6",
		"generated-indented-code-g21-g8243-round6", "generated-indented-code-g21-g9089-round6",
		"generated-indented-code-g21-g9305-round6", "generated-indented-code-g21-g9745-round6",
		"generated-indented-code-g22-g11512-round6", "generated-indented-code-g22-g1471-round6",
		"generated-indented-code-g22-g4026-round6", "generated-indented-code-g22-g6351-round6",
		"generated-indented-code-g22-g6373-round6", "generated-indented-code-g22-g6776-round6",
		"generated-indented-code-g22-g6846-round6", "generated-indented-code-g22-g7356-round6",
		"generated-indented-code-g22-g7786-round6", "generated-indented-code-g22-g7832-round6",
		"generated-indented-code-g22-g9407-round6", "generated-indented-code-g22-g9654-round6",
		"generated-indented-code-g22-g9908-round6", "graph-excerpt-mention-in-a-form-heading",
		"graph-excerpt-mention-in-an-indexed-callout-title-then-words",
		"graph-excerpt-mention-in-an-indexed-callout-title",
		"graph-excerpt-mention-in-an-unindexed-callout-title-then-words",
		"graph-excerpt-mention-in-an-unindexed-callout-title",
		"hard-break-before-inline-html-then-a-paragraph",
		"hard-breaks-before-inline-html", "heading-line-breaks", "headings", "hr", "html-declarations", "html",
		"image-alt-line-ends", "image-delimiters", "image", "indented-code-after-a-closed-callout",
		"indented-code-ending-in-a-whitespace-line-with-no-line-feed", "indented-code-tab-lines",
		"indented-code-trailing-whitespace-lines", "indented-delimiter-rows-before-setext-underlines",
		"inline-code-backticks", "inline-code-spaces",
		"inline-drawing-after-checked-at-the-answer-head-cut",
		"inline-drawing-after-checked-at-the-item-head-cut", "inline-drawing-after-checked",
		"inline-drawing-after-unchecked", "inline-drawing-before-checked", "inline-drawing-before-unchecked",
		"inline-drawing-other-checked", "inline-drawing-other-unchecked",
		"item-callout-code-ending-in-a-short-whitespace-line",
		"item-callout-holding-two-paragraphs-after-an-empty-item",
		"item-callout-holding-two-paragraphs-beside-an-unreferenced-definition",
		"item-callout-list-ending-in-a-short-whitespace-line", "item-callout-paragraph-ending-in-a-blank-line",
		"item-callout-quote-ending-in-a-blank-line", "item-callouts-holding-an-unclosed-fence-before-a-lazy-line",
		"item-callouts-holding-an-unclosed-fence-before-flow-content", "item-definition-callout-opening-with-a-blank-line",
		"item-fence-before-a-callout-after-blank-lines", "item-nested-callouts-ending-in-a-blank-line",
		"item-opening-with-an-empty-definition-line", "item-unclosed-callout-code-ending-in-a-short-whitespace-line",
		"item-unclosed-callout-paragraph-ending-in-a-blank-line", "items-spaced-around-callouts-holding-an-unclosed-fence",
		"lazy-lines-holding-only-an-html-tag", "leaf-marks-in-one-document",
		"link-addresses-after-a-bracket-no-link-opens", "link-delimiters", "linked-images",
		"links-after-an-address-written-in-full", "links-followed-by-a-word-or-an-email", "links-holding-an-autolink",
		"links", "list-item-code-blank-lines",
		"list-item-headings-with-hard-breaks", "list-item-opening-with-a-code-block-after-words",
		"list-item-opening-with-a-quote-after-words", "list-item-with-lazy-lines-and-brackets",
		"list-items-chained-50-deep", "list-nested-33-deep-with-headings", "list-nested-33-deep",
		"list-nested-49-deep-with-blank-lines",
		"list-spacing-in-containers", "lists-after-code-after-a-list", "lists-after-code-after-a-quote",
		"lists-opening-in-a-container-after-code", "lists-spaced-by-indented-code-whitespace-lines", "lists", "long",
		"markdown-surfaces-fixture", "marks-on-addresses-before-inline-html", "marks-on-footnote-references",
		"marks-on-hard-breaks", "marks-on-images", "marks-on-inline-html", "marks", "mention", "nested-code",
		"nested-empty-items", "nested-marks", "nul-characters", "nul-in-a-directive-attribute",
		"nul-in-a-fence-info-string", "nul-in-a-link-destination", "nul-in-an-image",
		"ordered-list-prefixes", "ordered-sublists-starting-at-1-under-words",
		"outer-fence-closing-unclosed-inner-blocks", "overlapping-marks", "paragraphs", "quote-with-lazy-lines",
		"quoted-callouts-holding-an-unclosed-fence", "quoted-definition-fences-over-two-blank-lines",
		"quoted-definition-first-items", "quoted-definition-items", "quoted-definitions-ending-in-lists",
		"quoted-item-callout-holding-an-unclosed-fence-at-the-document-end",
		"quoted-item-callout-paragraph-ending-in-a-blank-line",
		"quoted-item-definition-callout-unclosed-fence-then-blank-lines-and-text",
		"quoted-item-definition-callout-unclosed-fence-then-blank-lines",
		"quoted-item-definition-callout-unclosed-tilde-fence-holding-code-then-blank-lines",
		"quoted-item-nested-callout-list-ending-in-a-blank-line", "quoted-item-typed-block-code-ending-in-a-blank-line",
		"quoted-item-typed-blocks-ending-in-blank-lines",
		"quoted-item-unclosed-callout-paragraph-ending-in-two-blank-lines", "quoted-items-holding-a-closed-callout",
		"quoted-items-spaced-around-callouts-holding-an-unclosed-fence",
		"quoted-lists-before-a-container-in-an-outer-quote", "quoted-lists-in-quoted-typed-blocks",
		"quoted-star-item-definition-callout-unclosed-fence-then-blank-lines",
		"quoted-star-item-definition-unspaced-callout-unclosed-fence-then-blank-lines",
		"quoted-star-item-unspaced-definition-callout-unclosed-fence-then-blank-lines",
		"quoted-typed-block-ending-with-no-line-feed", "quoted-typed-block-inner-list-ends",
		"quoted-typed-block-list-ends", "quoted-unclosed-fence-at-the-document-end",
		"quotes-nested-100-deep-with-headings", "quotes-nested-100-deep",
		"reply-quoting-a-block", "requirements-tasks-and-checks", "setext-underlines-after-delimiter-like-lines",
		"softbreak", "strikethrough-run-lengths", "sublists-under-words-opening-with-a-block",
		"tab-indented-list-markers", "table-cell-pipes", "table-header-only",
		"table-header-rows-of-other-cell-counts", "table-padded-row-then-full-table",
		"table-then-setext-underline", "table", "tables-then-empty-items",
		"task-after-empty-blank-line", "task-after-empty-box-only",
		"task-after-empty-browser-code", "task-after-empty-browser-heading", "task-after-empty-browser-table",
		"task-after-empty-escaped", "task-after-empty-full-item", "task-after-empty-in-quote",
		"task-after-empty-link", "task-after-empty-ordered", "task-after-empty-paragraph",
		"task-after-empty-second-item", "task-after-empty-tab", "task-after-empty-unchecked",
		"task-after-empty-upper", "task-after-empty-words", "task-before-ask-reconciliation-control",
		"task-emptied-browser", "task-emptied-go",
		"task-eof-both-nl", "task-eof-both", "task-eof-space-nl", "task-eof-space",
		"task-eof-tab-nl", "task-eof-tab", "task-escaped-box",
		"task-form-blank-empty-first-item-checked", "task-form-blank-empty-first-item-then-words-checked",
		"task-form-blank-empty-first-item-then-words-unchecked", "task-form-blank-empty-first-item-unchecked",
		"task-form-blank-empty-ordered-first-item-checked",
		"task-form-blank-ordered-start-2-checked", "task-form-blank-ordered-start-2-unchecked",
		"task-form-checked-aligned-table",
		"task-form-checked-bullet-list", "task-form-checked-callout", "task-form-checked-code",
		"task-form-checked-footnote-definition", "task-form-checked-heading", "task-form-checked-ordered-list",
		"task-form-checked-quote", "task-form-checked-rule", "task-form-checked-table",
		"task-form-in-callout", "task-form-in-footnote-definition", "task-form-in-quote",
		"task-form-nested-task-checked", "task-form-nested-task-unchecked", "task-form-nested", "task-form-no-block",
		"task-form-noblank-empty-first-item-checked", "task-form-noblank-empty-first-item-then-words-checked",
		"task-form-noblank-empty-first-item-then-words-unchecked", "task-form-noblank-empty-first-item-unchecked",
		"task-form-noblank-empty-ordered-first-item-checked",
		"task-form-noblank-nested-task-checked", "task-form-noblank-nested-task-unchecked",
		"task-form-noblank-ordered-start-2-checked", "task-form-noblank-ordered-start-2-unchecked",
		"task-form-ordered-paren", "task-form-second-item", "task-form-spread", "task-form-tab",
		"task-form-two-blocks", "task-form-typed-ask", "task-form-typed-check", "task-form-typed-decision",
		"task-form-typed-plan_task", "task-form-typed-requirement",
		"task-form-unchecked-bullet-list", "task-form-unchecked-callout", "task-form-unchecked-code",
		"task-form-unchecked-footnote-definition", "task-form-unchecked-heading", "task-form-unchecked-ordered-list",
		"task-form-unchecked-quote", "task-form-unchecked-rule", "task-form-unchecked-table",
		"task-form-upper-bullet-list", "task-form-upper-callout", "task-form-upper-code",
		"task-form-upper-footnote-definition", "task-form-upper-heading", "task-form-upper-ordered-list",
		"task-form-upper-quote", "task-form-upper-rule", "task-form-upper-table",
		"task-heading-box-atx-comment", "task-heading-box-atx", "task-heading-box-setext-equals",
		"task-heading-box-setext", "task-literal-box-browser",
		"task-literal-box-checked-bullet-list", "task-literal-box-checked-callout", "task-literal-box-checked-code",
		"task-literal-box-checked-footnote-definition", "task-literal-box-checked-ordered-list",
		"task-literal-box-checked-quote", "task-literal-box-checked-rule", "task-literal-box-checked-table",
		"task-literal-box-go",
		"task-literal-box-unchecked-bullet-list", "task-literal-box-unchecked-callout", "task-literal-box-unchecked-code",
		"task-literal-box-unchecked-footnote-definition", "task-literal-box-unchecked-heading",
		"task-literal-box-unchecked-ordered-list", "task-literal-box-unchecked-quote", "task-literal-box-unchecked-rule",
		"task-literal-box-unchecked-table",
		"task-markers", "tasks", "tight-quote-markers-with-a-tab-at-the-item-content",
		"twice-quoted-item-callout-fence-ending-in-a-blank-line", "typed-block-definitions-before-a-lone-tag-line",
		"typed-block-in-a-quote-ending-in-blank-lines", "typed-block-items-before-a-container",
		"typed-block-list-ending-in-a-line-of-spaces", "typed-block-opening-a-list-item-then-blank-lines",
		"typed-block-with-a-server-attribute", "typed-blocks-nested-32-deep", "typed-blocks-of-every-type",
		"unclosed-fences-before-the-next-block", "unicode",
		"witness-K-bullet", "witness-K-nested", "witness-K-ordered",
		"witness-L-checked-bullet-list-only", "witness-L-checked-bullet-list-siblings",
		"witness-L-checked-callout-only", "witness-L-checked-callout-siblings",
		"witness-L-checked-code-only", "witness-L-checked-code-siblings",
		"witness-L-checked-heading-only", "witness-L-checked-heading-siblings",
		"witness-L-checked-none-only", "witness-L-checked-none-siblings",
		"witness-L-checked-ordered-list-only", "witness-L-checked-ordered-list-siblings",
		"witness-L-checked-quote-only", "witness-L-checked-quote-siblings",
		"witness-L-checked-rule-only", "witness-L-checked-rule-siblings",
		"witness-L-checked-table-only", "witness-L-checked-table-siblings",
		"witness-L-plain-bullet-list-only", "witness-L-plain-bullet-list-siblings",
		"witness-L-plain-callout-only", "witness-L-plain-callout-siblings",
		"witness-L-plain-code-only", "witness-L-plain-code-siblings",
		"witness-L-plain-heading-only", "witness-L-plain-heading-siblings",
		"witness-L-plain-none-only", "witness-L-plain-none-siblings",
		"witness-L-plain-ordered-list-only", "witness-L-plain-ordered-list-siblings",
		"witness-L-plain-quote-only", "witness-L-plain-quote-siblings",
		"witness-L-plain-rule-only", "witness-L-plain-rule-siblings",
		"witness-L-plain-table-only", "witness-L-plain-table-siblings",
		"witness-L-unchecked-bullet-list-only", "witness-L-unchecked-bullet-list-siblings",
		"witness-L-unchecked-callout-only", "witness-L-unchecked-callout-siblings",
		"witness-L-unchecked-code-only", "witness-L-unchecked-code-siblings",
		"witness-L-unchecked-heading-only", "witness-L-unchecked-heading-siblings",
		"witness-L-unchecked-none-only", "witness-L-unchecked-none-siblings",
		"witness-L-unchecked-ordered-list-only", "witness-L-unchecked-ordered-list-siblings",
		"witness-L-unchecked-quote-only", "witness-L-unchecked-quote-siblings",
		"witness-L-unchecked-rule-only", "witness-L-unchecked-rule-siblings",
		"witness-L-unchecked-table-only", "witness-L-unchecked-table-siblings",
		"witness-T-header-delete-type", "witness-control-observer", "witness-control-store-gate",
		"writer-spellings", "writer-spells-a-flanked-letter-after-a-backslash",
	}
	if len(fixtures) != len(wantNames) {
		t.Fatalf("fixture count = %d, want %d", len(fixtures), len(wantNames))
	}
	for i, fx := range fixtures {
		if fx.Name != wantNames[i] {
			t.Fatalf("fixture %d = %q, want %q", i, fx.Name, wantNames[i])
		}
		if _, err := FromJSON(fx.PMJSON); err != nil {
			t.Errorf("%s: %v", fx.Name, err)
		}
	}
}

func TestSpliceFixturesHaveRequiredCoverage(t *testing.T) {
	t.Parallel()
	fixtures := loadSpliceFixtures(t)
	wantNames := []string{
		"paragraph-inline", "paragraph-multiblock", "paragraph-list", "list-item-code",
		"list-items-paragraph", "task-list-open-checked", "task-list-open-unchecked",
		"list-items-join-inline", "table-cells-join-inline", "nested-list-item-to-parent-next-inline",
		"heading-into-paragraph-inline", "blockquote-last-paragraph-to-following-paragraph-inline",
		"open-side-deeper-than-close-side-inline", "close-side-deeper-than-open-side-inline",
		"task-list-replacement-in-plain-bullet", "heading-into-following-list-item-inline",
		"list-item-into-following-heading-inline", "blockquote-into-following-list-inline",
		"blockquote-last-paragraph-into-following-list-inline", "blockquote-list",
		"headings-paragraph", "code-blocks-paragraph", "heading-code", "code-list", "table-cell-code",
		"table-cell-inline", "table-header-into-first-body-cell-inline",
		"insert-inline-after-quote", "insert-inline-at-textblock-start", "insert-inline-at-textblock-end",
		"insert-blocks-after-quote-splits-paragraph", "insert-block-at-doc-start", "insert-block-at-doc-end",
		"insert-block-after-heading-textblock", "insert-block-before-heading-textblock",
		"insert-paragraph-after-list-item-textblock", "callout-paragraph-and-code", "callout-paragraph-and-list", "callout-paragraph-and-heading", "callout-in-list-item-code", "callout-in-blockquote-code", "nested-callout-code", "callout-across-paragraphs-code",
	}
	if len(fixtures) != len(wantNames) {
		t.Fatalf("splice fixture count = %d, want %d", len(fixtures), len(wantNames))
	}
	for index, fixture := range fixtures {
		if fixture.Name != wantNames[index] {
			t.Fatalf("splice fixture %d = %q, want %q", index, fixture.Name, wantNames[index])
		}
	}
}
