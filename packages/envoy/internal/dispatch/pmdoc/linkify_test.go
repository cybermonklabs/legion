package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/reviewshapes"
)

// Go links exactly what the browser editor's engine (remark-gfm) links, and leaves text where the
// engine does. Each row's expectation is the engine's reading (gen/differential.ts), an email's
// href its mailto: URL. The last rows are R4's (INFRA-4224), which both readers read by Dispatch's
// own rule after remark-gfm's (wholeEmailLinks): an address holding a character RFC 5322 allows
// in a local part and GFM does not link, as a resource path's `/`, a `%` or a decoded `&` or `$`,
// holds no link, a character reference inside an address of GFM's characters leaves it linked
// whole, an address alone is linked whole, a later address a reader links from inside it after
// an email link that would not read on into it holds no link, and an address that inline markup
// or a link a reader made that would read on into it splits, or that a web address reaches into
// once its link went, keeps remark-gfm's reading. An address inside a bare `dispatch://` address
// holds no link (keepAddressesWhole), and the rule reads the run across the texts that leaves
// beside it, as the engine does. An address inline markup splits holds no one run, so it reads as
// the base reader (baseEmailReader) reads it.
//
// The browser editor reads a typed or edited textblock by the same rule without markdown
// (EmailLinksInText, and the engine's emailLinksInText): for each row, EmailLinksInText of the
// row's decoded text - the rule's reading with its links taken off, each mark kept - links the
// email links the rule's reading of the row links. A room holds decoded text, which the renderer
// spells in its own way, and Go reads the room's rendering: where the row's own spelling, a
// character reference or an escape, or an anchor the rendering does not write, is what the
// reading of the row turns on, the row's text read as the renderer writes it links otherwise,
// and typedReadings names what it links.
//
// The typed rows are textblocks a person typed key by key, as the room held them, which no
// markdown reading reaches: each as its runs, their marks and their links, with the email links
// EmailLinksInText reads in them, which the engine's emailLinksInText reads too (the same rows in
// packages/proof-editor/tests/whole-email-links.test.ts, TYPED_TEXTBLOCK_ROWS). The first are the
// deep review's shapes the probe's typed run at the head left plain where Go links an address
// whole: shapes 11, 477, 566, 769 and 825 as the room held them once typed, and 195 and 982 as it
// held them when the space after the address was typed, where the read-back of the address's run
// differs from its text past the address (`&#32;`, the reference the writer writes for that space,
// reads as those five characters inside a URL's path). Then two that show the writer's spellings:
// an escape it writes ends an address's domain (`a@b.co\_`), and it escapes the `@` too where that
// spelling reads back, but not where a web address the room holds unlinked keeps every spelling
// from reading back, since it then keeps its first writing. Last, review shapes whose run reads
// back only in one of the writer's later spellings, which links nothing the room does not: a
// letter beside a delimiter run written as its numeric reference (flanking), an escaped `~` as
// `&#126;`, a link's destination with a reference's `&` as `&amp;` and an email link as its
// address, and marks opened in the order the texts after carry them (byReach). Then the writer's
// nodes: an email link written as its address is still a node of its own, escaped as its own text;
// links read side by side with one target are one link; a `<` a later node's markdown closes
// into an autolink is escaped in a second writing; and a web link whose text is its href is written
// as that bare text.
func TestLinkifyReadsWhatTheEngineReads(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ markdown, want string }{
		{"mail alice@example.com now", `text "mail " | text "alice@example.com" link mailto:alice@example.com | text " now"`},
		{"(bob@example.org)", `text "(" | text "bob@example.org" link mailto:bob@example.org | text ")"`},
		{"a_a_a@b.c", `text "a_a_a@b.c" link mailto:a_a_a@b.c`},
		{"a_a_a@b.c_", `text "a_a_a@b.c_"`},
		{"x@y and a@@b.c", `text "x@y and a@@b.c"`},
		{"see https://example.com/a_b and www.example.org/x", `text "see " | text "https://example.com/a_b" link https://example.com/a_b | text " and " | text "www.example.org/x" link http://www.example.org/x`},
		{"@start of a line", `text "@start of a line"`},
		{"end.@dot", `text "end.@dot"`},
		{"x;https://x.test/a_ b", `text "x;" | text "https://x.test/a" link https://x.test/a | text "_ b"`},
		{"see http\\://x.test/a_ b", `text "see " | text "http://x.test/a_" link http://x.test/a_ | text " b"`},
		{"x;https://a.test/*b* c", `text "x;" | text "https://a.test/*b" link https://a.test/*b | text "* c"`},
		{"\"www.a.test/?u=https://b.test\"", `text "\"" | text "www.a.test/?u=" link http://www.a.test/?u= | text "https://b.test" link https://b.test | text "\""`},
		{"Grant act-as on agent-hosts@example-project.iam.gserviceaccount.com.", `text "Grant act-as on " | text "agent-hosts@example-project.iam.gserviceaccount.com" link mailto:agent-hosts@example-project.iam.gserviceaccount.com | text "."`},
		{"projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com", `text "projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com"`},
		{"serviceAccounts/000000000000-compute@developer.gserviceaccount.com", `text "serviceAccounts/000000000000-compute@developer.gserviceaccount.com"`},
		{"a/b.c@example.com", `text "a/b.c@example.com"`},
		{"a/b+c@example.com", `text "a/b+c@example.com"`},
		{"a/b_c@example.com", `text "a/b_c@example.com"`},
		{"serviceAccounts/agenthosts@example.com", `text "serviceAccounts/agenthosts@example.com"`},
		{"x agent&#45;hosts@example.com", `text "x " | text "agent-hosts@example.com" link mailto:agent-hosts@example.com`},
		{"agent&#45;hosts@example.com", `text "agent-hosts@example.com" link mailto:agent-hosts@example.com`},
		{"projects/p/serviceAccounts/agent-hosts\\@example.com", `text "projects/p/serviceAccounts/agent-hosts@example.com"`},
		{"a.b+c_d%e-f@example.com", `text "a.b+c_d%e-f@example.com"`},
		{"agent&amp;hosts@example.com", `text "agent&hosts@example.com"`},
		{"xé-agent@example.com", `text "xé" | text "-agent@example.com" link mailto:-agent@example.com`},
		{"xé&#45;hosts@example.com", `text "xé" | text "-hosts@example.com" link mailto:-hosts@example.com`},
		{"x $agent&#45;hosts@example.com", `text "x $agent-hosts@example.com"`},
		{"x 'agent&#45;hosts@example.com'", `text "x 'agent-hosts@example.com'"`},
		{"*agent*-hosts@example.com", `text "agent" | text "-hosts@example.com" link mailto:-hosts@example.com`},
		{"*agent*&#45;hosts@example.com", `text "agent" | text "-" | text "hosts@example.com" link mailto:hosts@example.com`},
		{"x<br>projects/p/serviceAccounts/agent-hosts@example.com", `text "x" | html "" | text "projects/p/serviceAccounts/agent-hosts@example.com"`},
		{`<span data-proof="comment" data-id="c1" data-by="user:x">a</span>gent&#45;hosts@example.com`, `text "a" | text "gent-hosts@example.com" link mailto:gent-hosts@example.com`},
		{"`SA:`agent&#45;hosts@example.com", `text "SA:" | text "agent-hosts@example.com" link mailto:agent-hosts@example.com`},
		{"www\\.a'b@c.test", `text "www.a" link http://www.a | text "'" | text "b@c.test" link mailto:b@c.test`},
		{"a@b.co+c@d.co", `text "a@b.co" link mailto:a@b.co | text "+c@d.co" link mailto:+c@d.co`},
		{"q/www.a.b~hosts@example.com", `text "q/" | text "www.a.b~" link http://www.a.b~ | text "hosts@example.com" link mailto:hosts@example.com`},
		{"x@y.co&#45;%hosts@example.com", `text "x@y.co" link mailto:x@y.co | text "-%" | text "hosts@example.com" link mailto:hosts@example.com`},
		{"x@y.co&#45;*hosts@example.com", `text "x@y.co" link mailto:x@y.co | text "-*" | text "hosts@example.com" link mailto:hosts@example.com`},
		{"%www.?hosts@example.com", `text "%" | text "www" link http://www | text ".?" | text "hosts@example.com" link mailto:hosts@example.com`},
		{"'_www.a.bhosts@example.com", `text "'" | text "_www.a.bhosts@example.com" link mailto:_www.a.bhosts@example.com`},
		{"q/&#45;www.a.bhosts@example.com", `text "q/-" | text "www.a.bhosts@example.com" link mailto:www.a.bhosts@example.com`},
		{"http://&#45;a.b@c.co", `text "http://-" | text "a.b@c.co" link mailto:a.b@c.co`},
		{"alice@example.com/bob-smith@example.com", `text "alice@example.com" link mailto:alice@example.com | text "/bob-smith@example.com"`},
		{"alice@example.com'bob-smith@example.com", `text "alice@example.com" link mailto:alice@example.com | text "'bob-smith@example.com"`},
		{"alice@example.com%bob-smith@example.com", `text "alice@example.com" link mailto:alice@example.com | text "%bob-smith@example.com"`},
		{"mail a@b.co&c-d@e.co now", `text "mail " | text "a@b.co" link mailto:a@b.co | text "&c-d@e.co now"`},
		{"dispatch://person/john.doe@example.com", `text "dispatch://person/john.doe@example.com"`},
		{"dispatch://issue/ACME-1/agent-hosts@example.com", `text "dispatch://issue/ACME-1/agent-hosts@example.com"`},
		{"dispatch://person/a@b.co/x-y@example.com", `text "dispatch://person/a@b.co/x-y@example.com"`},
		{"see dispatch://person/a@b.co then agent-hosts@example.com", `text "see dispatch://person/a@b.co then " | text "agent-hosts@example.com" link mailto:agent-hosts@example.com`},
		{"dispatch://x@y.co,agent-hosts@example.com", `text "dispatch://x@y.co,agent-hosts@example.com"`},
	} {
		doc, err := Parse(test.markdown)
		if err != nil {
			t.Fatalf("%q: %v", test.markdown, err)
		}
		if got := inlineSummary(doc.Children[0]); got != test.want {
			t.Errorf("%q:\n got %s\nwant %s", test.markdown, got, test.want)
		}
		if err := RefuseMisreadDocument(doc); err != nil {
			t.Errorf("a write of %q is refused: %v", test.markdown, err)
		}
		block := doc.Children[0]
		decoded := &Node{Type: block.Type, Attrs: block.Attrs, Children: withoutLinks(block.Children)}
		want, typed := typedReadings[test.markdown]
		if !typed {
			want = inlineSummary(withEmailLinksOnly(block))
		}
		if got := inlineSummary(withEmailLinks(decoded, EmailLinksInText(decoded))); got != want {
			t.Errorf("EmailLinksInText of %q's decoded text:\n got %s\nwant %s", test.markdown, got, want)
		}
	}
	for _, test := range []struct {
		name  string
		runs  []typedRun
		links []typedEmailLink
	}{
		{"review shape 11", []typedRun{
			{text: "| ***$www.a.b@e.co_:x<b>[**hosts^x@y.co@e.co-c@d.co "}, {text: "y", marks: []string{"inlineCode"}}, {text: " |"},
		}, []typedEmailLink{{"www.a.b@e.co", "mailto:www.a.b@e.co", false}, {"e.co-c@d.co", "mailto:e.co-c@d.co", true}}},
		{"review shape 477", []typedRun{
			{text: "<b>a#&@b)"}, {text: "&#x2D;\\.-@b..", marks: []string{"strong"}}, {text: "[\\.@e.co_/www.q.r](http://l.k)"},
		}, []typedEmailLink{{".@e.co", "mailto:.@e.co", true}}},
		{"review shape 566", []typedRun{
			{text: "  - q'"}, {text: "s", marks: []string{"strike_through"}}, {text: "&period;@e.c_o&#64;e.co__e_+www.a.b@e.co_,c@d.co_"},
		}, []typedEmailLink{{"c@d.co", "mailto:c@d.co", true}}},
		{"review shape 769", []typedRun{
			{text: "&lowbar;&lowbar;!@a.b.c.test/x"}, {text: "x", marks: []string{"inlineCode"}}, {text: " "},
			{text: "x@y.co", link: "mailto:x@y.co"}, {text: "\\-&amp;@www.e.co/x_a@b.co+^http://`@e.co and y@z.co_"},
		}, []typedEmailLink{{"y@z.co", "mailto:y@z.co", true}}},
		{"review shape 825", []typedRun{
			{text: "x", marks: []string{"inlineCode"}}, {text: " -%"}, {text: "@e.co-&#45;c@d.co_<", marks: []string{"emphasis"}},
			{text: "x@y.co", marks: []string{"emphasis"}, link: "mailto:x@y.co"}, {text: ">b^", marks: []string{"emphasis"}},
			{text: "$@www.e.co~_mailto:.#@e.co:x"},
		}, []typedEmailLink{{"c@d.co", "mailto:c@d.co", true}}},
		{"review shape 195, a space typed after it", []typedRun{
			{text: "| * Z^&#45;@e.c_o&amp;"}, {text: "c@d.co", link: "mailto:c@d.co"}, {text: " "},
			{text: "y", marks: []string{"inlineCode"}}, {text: "[&lowbar;9@b@d.co](http://l.k) "},
		}, []typedEmailLink{{"b@d.co", "mailto:b@d.co", true}}},
		{"review shape 982, a space typed after it", []typedRun{
			{text: "x@y.co/&#x2D;http://a.b/!$@e.c_o-?@ex-ample.co.uk "},
		}, []typedEmailLink{{"x@y.co", "mailto:x@y.co", true}}},
		{"an escape the writer writes ends the domain", []typedRun{{text: "mail a@b.co_ now"}}, nil},
		{"a web address keeps every spelling from reading back", []typedRun{
			{text: "mail a@b.co_ or www.example.com now"},
		}, []typedEmailLink{{"a@b.co", "mailto:a@b.co", true}}},
		// Go's writer keeps a spelling in which the run reads back, so the version holds no link the
		// room does not: a letter beside a delimiter run that punctuation stands inside written as
		// its numeric reference (flanking), with an escaped `~` written `&#126;` (shape 788).
		{"review shape 536, a flanking spelling", []typedRun{
			{text: "  - ?éwww.&amp;@e.co'c@d.co"}, {text: "x", marks: []string{"inlineCode"}}, {text: " "},
			{text: "c", marks: []string{"inlineCode"}}, {text: "\\"}, {text: "&#45;", marks: []string{"emphasis"}},
			{text: "http://\\-@e.co_%</b>\"^http://&amp;@a.b**"},
		}, nil},
		{"review shape 577, a flanking spelling", []typedRun{
			{text: "<", marks: []string{"emphasis"}}, {text: "x@y.co", marks: []string{"emphasis"}, link: "mailto:x@y.co"},
			{text: ">", marks: []string{"emphasis"}}, {text: "%.@e.co--"}, {text: "x", marks: []string{"emphasis", "inlineCode"}},
			{text: " \\", marks: []string{"emphasis"}}, {text: "q**b**&#45;9&@example.com and y@z.co_<br>\\*q/&#45;@ex-ample.co.uk<br>_"},
		}, nil},
		{"review shape 788, a flanking spelling with escaped tildes as references", []typedRun{
			{text: "| "}, {text: ",x &period;@e.c_o`", marks: []string{"emphasis"}}, {text: "a/)&amp;&period;/@a_b.c y_~"},
			{text: "s", marks: []string{"strike_through"}}, {text: "~!/é@a.b and y@z.co_ |"},
		}, nil},
		// A link's destination is written with each `&` that would open a reference as `&amp;`,
		// and an email link as its address (shape 780, pasted); a mark the texts after carry
		// furthest is opened outermost (shape 825, pasted: the emphasis outside the link).
		{"review shape 780 pasted, a link's destination and email links written as their address", []typedRun{
			{text: "_"}, {text: "www._www..\\-&#45;@x_y.com/bob-smith@example.com`x`", link: "http://www._www..\\-&#45;@x_y.com/bob-smith@example.com`x`"},
			{text: " ~"}, {text: "e", marks: []string{"emphasis"}}, {text: "~"}, {text: "9@example.com", link: "mailto:9@example.com"},
			{text: ".%c@d.co}x a/x@"}, {text: "y.coa_@e.co", link: "mailto:y.coa_@e.co"}, {text: ")"},
		}, nil},
		{"review shape 825 pasted, marks opened by reach", []typedRun{
			{text: "x"}, {node: "hardbreak"}, {text: "x", marks: []string{"inlineCode"}}, {text: " -%"},
			{text: "@e.co--c@d.co_", marks: []string{"emphasis"}}, {text: "x@y.co", marks: []string{"emphasis"}, link: "mailto:x@y.co"},
			{text: "b", marks: []string{"emphasis", "strong"}}, {text: "^", marks: []string{"emphasis"}}, {text: "$@"},
			{text: "www.e.co~_mailto:.#@e.co:x", link: "http://www.e.co~_mailto:.#@e.co:x"},
		}, nil},
		// An email link the writer writes as its address is still a node of its own, escaped as
		// its own text (shapes 1981, 2572 and 2856: the `_` after it stays as written, and that
		// spelling reads back otherwise); links read side by side with one target are one link
		// (shape 3958); and a `<` a later node's markdown closes into an autolink is escaped in a
		// second writing (shape 132).
		{"review shape 1981, an email link written as its address stays a node of its own", []typedRun{
			{text: "  - a.b???.b.c@e.co_&#45;"}, {text: "c@d.co_www", link: "mailto:c@d.co_www"}, {text: ".;9x@"},
			{text: "y.co9@e.co", link: "mailto:y.co9@e.co"}, {text: "_]**\\_#\\"}, {text: "-@example.com", link: "mailto:-@example.com"},
			{text: "%c@d.co**"},
		}, []typedEmailLink{{"c@d.co", "mailto:c@d.co", false}}},
		{"review shape 2572, an email link written as its address stays a node of its own", []typedRun{
			{text: "<br>&amp;%}@"}, {text: "e.co-c@d.co", link: "mailto:e.co-c@d.co"},
			{text: "{a@b.co+)^@a.b.c.test/b-c@d.co_&#64;%@b,"}, {text: "c@d.co", link: "mailto:c@d.co"}, {text: "_"},
		}, []typedEmailLink{{"a@b.co", "mailto:a@b.co", false}}},
		{"review shape 2856, an email link written as its address stays a node of its own", []typedRun{
			{text: "x", marks: []string{"inlineCode"}}, {text: " q/?.@e.co**x "}, {text: "x@y.co.x", link: "mailto:x@y.co.x"},
			{text: "@"}, {text: "y.co@e.co", link: "mailto:y.co@e.co"}, {text: "/b-c@d.co<br>&#45;"},
			{text: "a@e.c_o", link: "mailto:a@e.c_o"}, {text: "_"},
		}, []typedEmailLink{{"c@d.co", "mailto:c@d.co", false}}},
		{"review shape 3958, links read side by side with one target are one link", []typedRun{
			{text: "\"&#64;"}, {text: "s", marks: []string{"strike_through"}}, {text: "a=!@a_b.c`"},
			{text: "http://a.b/^9é@www.e.co y", marks: []string{"emphasis"}}, {text: "**"}, {text: "x@y.co", link: "mailto:x@y.co"},
			{text: "x@y.co/www.a.b~@www.e.co~", marks: []string{"emphasis"}}, {text: "*"},
		}, nil},
		{"review shape 132, a `<` a later node closes into an autolink is escaped", []typedRun{
			{text: "<", marks: []string{"emphasis"}}, {text: "x@y.co", marks: []string{"emphasis"}, link: "mailto:x@y.co"},
			{text: ">[", marks: []string{"emphasis"}}, {text: "x@y.co", marks: []string{"emphasis"}, link: "mailto:x@y.co"},
			{text: "](mailto:", marks: []string{"emphasis"}}, {text: "x@y.co", marks: []string{"emphasis"}, link: "mailto:x@y.co"},
			{text: ")$@a.b.c.test]", marks: []string{"emphasis"}}, {text: "&#x2D;"}, {text: "e", marks: []string{"emphasis"}},
			{text: "&@example.com.,"}, {text: "c@d.co_e_x", link: "mailto:c@d.co_e_x"}, {text: "@"},
			{text: "y.co.www.a.b@e.c_o", link: "mailto:y.co.www.a.b@e.c_o"}, {text: "%c@d.co"},
		}, nil},
		// A web link whose text is its href is written as that bare text, which the address after
		// it then reads on into (shape 555 pasted, as the paste's text was typed on after it).
		{"review shape 555 pasted, a web link written as its bare text", []typedRun{
			{text: "x", marks: []string{"inlineCode"}}, {text: " "}, {text: "http://a.b", link: "http://a.b"},
			{text: "-b.c@e.co"},
		}, nil},
		// The reader's email link on `a@b.com` and the writer's link `!` beside it, with the same
		// target, read back as one link over `a@b.com!`, which holds text the block holds linked:
		// no link (the editor's row 20). With the `!` read alone, the address is linked whole.
		{"a link the reader makes beside a written link with the same target", []typedRun{
			{text: "Write to a@b.com"}, {text: "!", link: "mailto:a@b.com"}, {text: " or www.example.com now"},
		}, nil},
		{"the same text with no link", []typedRun{
			{text: "Write to a@b.com! or www.example.com now"},
		}, []typedEmailLink{{"a@b.com", "mailto:a@b.com", true}}},
	} {
		block := typedTextblock(test.runs)
		text := inlineText(block.Children)
		var got []typedEmailLink
		for _, link := range EmailLinksInText(block) {
			got = append(got, typedEmailLink{text[link.From:link.To], link.Href, link.Whole})
		}
		if !slices.Equal(got, test.links) {
			t.Errorf("%s: EmailLinksInText of %q:\n got %v\nwant %v", test.name, text, got, test.links)
		}
	}
	const split = "*agent*-hosts@example.com"
	rule, err := Parse(split)
	if err != nil {
		t.Fatalf("Parse(%q): %v", split, err)
	}
	base, err := parseWriteAsBase(split)
	if err != nil {
		t.Fatalf("the base reader's reading of %q: %v", split, err)
	}
	if !base.Equal(rule) {
		t.Errorf("%q: the base reader reads %s, the rule %s", split, inlineSummaries(base), inlineSummaries(rule))
	}
}

// typedReadings are the rows of TestLinkifyReadsWhatTheEngineReads whose decoded text, as the
// renderer writes it, the rule reads otherwise than the row's own spelling: what that reading
// links in it (EmailLinksInText), each email link alone. The reading of each such row turns on a
// character reference, an escape or an anchor the rendering does not write, which the room's text
// does not hold.
var typedReadings = map[string]string{
	// The reference's `;` started the tokenizer's link after the `-`; typed, the `-` is the run's.
	"*agent*&#45;hosts@example.com": `text "agent" | text "-hosts@example.com" link mailto:-hosts@example.com`,
	// The anchor's span split the address in the source; no rendering writes the anchor, so the
	// address read is whole, across the anchored `a`.
	`<span data-proof="comment" data-id="c1" data-by="user:x">a</span>gent&#45;hosts@example.com`: `text "a" link mailto:agent-hosts@example.com | text "gent-hosts@example.com" link mailto:agent-hosts@example.com`,
	// Typed, `www.a'b@c.test` is one web address, which reaches into the address: no email link.
	"www\\.a'b@c.test": `text "www.a'b@c.test"`,
	// The reference ended the first address for the tokenizer; typed, the run holds the `-%` or
	// `-*` and the first address's domain, and nothing is linked.
	"x@y.co&#45;%hosts@example.com": `text "x@y.co-%hosts@example.com"`,
	"x@y.co&#45;*hosts@example.com": `text "x@y.co-*hosts@example.com"`,
	// Typed, a web address starts at the `www.` (or the scheme) and reaches into the address, and
	// the email link stays out: the first exception keeps the web reading.
	"'_www.a.bhosts@example.com":      `text "'_www.a.bhosts@example.com"`,
	"q/&#45;www.a.bhosts@example.com": `text "q/-www.a.bhosts@example.com"`,
	"http://&#45;a.b@c.co":            `text "http://-a.b@c.co"`,
}

// typedRun is a run of a typed textblock of TestLinkifyReadsWhatTheEngineReads: its text, its
// marks but its link, and its link's target, or "" for none; or, where node names one, an inline
// node that is no text, such as a hardbreak.
type typedRun struct {
	text  string
	marks []string
	link  string
	node  string
}

// typedEmailLink is an email link EmailLinksInText reads in a typed textblock: its text, its
// target and whether it is whole.
type typedEmailLink struct {
	text, href string
	whole      bool
}

// typedTextblock is the paragraph that holds runs.
func typedTextblock(runs []typedRun) *Node {
	paragraph := &Node{Type: "paragraph"}
	for _, run := range runs {
		if run.node != "" {
			paragraph.Children = append(paragraph.Children, &Node{Type: run.node})
			continue
		}
		node := &Node{Type: "text", Text: run.text}
		for _, mark := range run.marks {
			node.Marks = append(node.Marks, Mark{Type: mark})
		}
		if run.link != "" {
			node.Marks = append(node.Marks, Mark{Type: "link", Attrs: Attrs{"href": run.link}})
		}
		sortNodeMarks(node)
		paragraph.Children = append(paragraph.Children, node)
	}
	return paragraph
}

// Go links an email address whole, or not at all, as the browser editor's engine does (R4,
// INFRA-4224; wholeEmailLinks, and the engine's packages/proof-editor/tests/whole-email-links.test.ts
// with the same rows). Each row is markdown and what Go writes of its reading: the markdown itself
// where the address takes no link, and the markdown with the whole address written as its link,
// `[addr](mailto:addr)`, where it takes one, or with each link a reader made written so, where a
// link stays as the reader made it; a row written with an escape or a character reference is
// written in Go's own spelling. Each row is read in a paragraph and again at a line's start, in
// a list item, after a word and inside a word of one, in a typed block and in a list item there,
// in a quote and in a table cell. In each, Render of Parse's tree is that writing, a write of the
// tree is not refused (RefuseMisreadDocument), the display read in both modes reads Parse's tree,
// block ids aside, and the engine reads the markdown and its rendering as Go reads the markdown.
//
// The rows whose reading the rule changes come first, each with what Go and the engine read before
// it. The rest read the same before it, and are the controls: an address alone, a path that holds
// no `-`, `.`, `+` or `_`, a link that already starts at its run's start, a run of GFM's
// characters that reaches into an email link a reader made, which keeps both links, an address
// that a link a reader made splits where it would read on into the address were it written bare,
// whatever the run holds, which keeps both links, one that a web address would reach into once
// its link went, which keeps the link, an address inline markup splits, which keeps remark-gfm's
// reading, and the links a writer wrote, which are never changed - an early link stored
// explicitly, as a rendering stored before the rule writes it, is written unchanged.
func TestLinkifyLinksAnEmailWholeOrNotAtAll(t *testing.T) {
	const callout = `:::callout{#c1 kind="note" title="T"}`
	rows := []struct{ markdown, written string }{
		// Before: a link to `hosts@…`, `compute@…` and `c@…` after the path's last `-`, `.`, `+`
		// or `_`, where the transform searched again once the `/` refused the address.
		{"projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com", "projects/example-project/serviceAccounts/agent-hosts@example-project.iam.gserviceaccount.com"},
		{"projects/p/serviceAccounts/agent-hosts@example.com", "projects/p/serviceAccounts/agent-hosts@example.com"},
		{"serviceAccounts/000000000000-compute@developer.gserviceaccount.com", "serviceAccounts/000000000000-compute@developer.gserviceaccount.com"},
		{"a/b.c@example.com", "a/b.c@example.com"},
		{"a/b+c@example.com", "a/b+c@example.com"},
		{"a/b_c@example.com", "a/b_c@example.com"},
		// Before: links to `c@…` and `f@…`; each link that goes joins the text around it.
		{"a/b.c@example.com, d/e.f@example.com.", "a/b.c@example.com, d/e.f@example.com."},
		// Before: a link to `hosts@…`, which the transform read in the escape's decoded `@`.
		{"projects/p/serviceAccounts/agent-hosts\\@example.com", "projects/p/serviceAccounts/agent-hosts@example.com"},
		// Before: a link to `e-f@…` and to `hosts@…`, which the tokenizer started right after the
		// `%` and the reference's `;`; the run holds the `%` and the decoded `&`.
		{"a.b+c_d%e-f@example.com", "a.b+c_d%e-f@example.com"},
		{"agent&amp;hosts@example.com", "agent&hosts@example.com"},
		// Before: the text through the reference, and a link to `hosts@…`, which the tokenizer
		// started right after the reference's `;`. Each symbol is a character RFC 5322 allows in
		// a local part and GFM does not link, so the run holds it.
		{"x $agent&#45;hosts@example.com", "x $agent-hosts@example.com"},
		{"x 'agent&#45;hosts@example.com'", "x 'agent-hosts@example.com'"},
		{"x =agent&#45;hosts@example.com", "x =agent-hosts@example.com"},
		{"x #agent&#45;hosts@example.com", "x #agent-hosts@example.com"},
		{"x ?agent&#45;hosts@example.com", "x ?agent-hosts@example.com"},
		{"x ^agent&#45;hosts@example.com", "x ^agent-hosts@example.com"},
		// Before: `agent-` or `x agent-` and a link to `hosts@…`; the run is all GFM's.
		{"agent&#45;hosts@example.com", "[agent-hosts@example.com](mailto:agent-hosts@example.com)"},
		{"x agent&#45;hosts@example.com", "x [agent-hosts@example.com](mailto:agent-hosts@example.com)"},
		// `é` is no local-part character, so the run is the `-`, as `xé-hosts@…` reads.
		{"xé&#45;hosts@example.com", "xé[-hosts@example.com](mailto:-hosts@example.com)"},
		// Before: the tag, the path through `agent-` and a link to `hosts@…`. The tag's text ends
		// in `>`, so the run is the path's text, `/` and all.
		{"x<br>projects/p/serviceAccounts/agent-hosts@example.com", "x<br>projects/p/serviceAccounts/agent-hosts@example.com"},
		// Before: the code, `agent-` and a link to `hosts@…`. The code's text ends in `:`, so the
		// run is `agent-`, and the link takes it.
		{"`SA:`agent&#45;hosts@example.com", "`SA:`[agent-hosts@example.com](mailto:agent-hosts@example.com)"},
		// Before: the email link, the text through `bob-` or the `&`, and a link to `smith@…` or
		// `c-d@…`. Neither a `/` nor a `&` continues an email's domain, so the run reaches through
		// the first address's link to its `@` and holds that character: the later link goes.
		{"alice@example.com/bob-smith@example.com", "alice@example.com/bob-smith@example.com"},
		{"mail a@b.co&c-d@e.co now", "mail a@b.co&c-d@e.co now"},
		// The controls.
		{"Grant act-as on agent-hosts@example-project.iam.gserviceaccount.com.", "Grant act-as on [agent-hosts@example-project.iam.gserviceaccount.com](mailto:agent-hosts@example-project.iam.gserviceaccount.com)."},
		{"agent-hosts@example.com", "[agent-hosts@example.com](mailto:agent-hosts@example.com)"},
		{"x agent-hosts@example.com", "x [agent-hosts@example.com](mailto:agent-hosts@example.com)"},
		{"serviceAccounts/agenthosts@example.com", "serviceAccounts/agenthosts@example.com"},
		{"xé-agent@example.com", "xé[-agent@example.com](mailto:-agent@example.com)"},
		// A run of GFM's characters that reaches into an email link a reader made, which a `+`
		// does not continue: one link never takes another's text, so both stand.
		{"a@b.co+c@d.co", "[a@b.co](mailto:a@b.co)[+c@d.co](mailto:+c@d.co)"},
		// A link a reader made that, written bare, would read on into the text after it ends the
		// run as markup does, whatever the run holds: a web link, which runs on through the `'`,
		// `~` or `?` after it, and an email link before a `-`, which continues its domain.
		{"www\\.a'b@c.test", "[www.a](http://www.a)'[b@c.test](mailto:b@c.test)"},
		{"q/www.a.b~hosts@example.com", "q/[www.a.b~](http://www.a.b~)[hosts@example.com](mailto:hosts@example.com)"},
		{"x@y.co&#45;%hosts@example.com", "[x@y.co](mailto:x@y.co)-%[hosts@example.com](mailto:hosts@example.com)"},
		{"x@y.co&#45;*hosts@example.com", "[x@y.co](mailto:x@y.co)-*[hosts@example.com](mailto:hosts@example.com)"},
		{"%www.?hosts@example.com", "%[www](http://www).?[hosts@example.com](mailto:hosts@example.com)"},
		// The run holds a character GFM does not link, and once the link went, a web address GFM
		// links would reach into the address: the link stands.
		{"'_www.a.bhosts@example.com", "'[\\_www.a.bhosts@example.com](mailto:_www.a.bhosts@example.com)"},
		{"q/&#45;www.a.bhosts@example.com", "q/-[www.a.bhosts@example.com](mailto:www.a.bhosts@example.com)"},
		{"http://&#45;a.b@c.co", "http://-[a.b@c.co](mailto:a.b@c.co)"},
		// Markup splits the address: the run's text follows a node whose text ends in a character
		// of the run.
		{"*agent*-hosts@example.com", "*agent*[-hosts@example.com](mailto:-hosts@example.com)"},
		{"`agent`-hosts@example.com", "`agent`[-hosts@example.com](mailto:-hosts@example.com)"},
		{"*agent*&#45;hosts@example.com", "*agent*-[hosts@example.com](mailto:hosts@example.com)"},
		{"`agent`&#45;hosts@example.com", "`agent`-[hosts@example.com](mailto:hosts@example.com)"},
		{"[agent-hosts@example.com](mailto:agent-hosts@example.com)", "[agent-hosts@example.com](mailto:agent-hosts@example.com)"},
		{"agent-[hosts@example-project.iam.gserviceaccount.com](mailto:hosts@example-project.iam.gserviceaccount.com)", "agent-[hosts@example-project.iam.gserviceaccount.com](mailto:hosts@example-project.iam.gserviceaccount.com)"},
		{"agent-[\\[hosts@example.com](mailto:[hosts@example.com)", "agent-[\\[hosts@example.com](mailto:[hosts@example.com)"},
		{"<agent-hosts@example.com>", "[agent-hosts@example.com](mailto:agent-hosts@example.com)"},
		{"agent-<hosts@example.com>", "agent-[hosts@example.com](mailto:hosts@example.com)"},
		{"a/<hosts@example.com>", "a/[hosts@example.com](mailto:hosts@example.com)"},
	}
	contexts := []struct{ name, format string }{
		{"a paragraph", "%s\n"},
		// After a hard break, which the rendering writes as it is written here, where a soft
		// break is read as a space.
		{"at a line's start", "Lead\\\n%s\n"},
		{"a list item", "- %s\n"},
		{"after a word of a list item", "- x %s\n"},
		// After a letter outside ASCII, which no address takes into its local part.
		{"inside a word of a list item", "- é%s\n"},
		{"a typed block", callout + "\n%s\n:::\n"},
		{"a list item in a typed block", callout + "\n- %s\n:::\n"},
		{"a quote", "> %s\n"},
		{"a table cell", "| a |\n| --- |\n| %s |\n"},
	}
	// No web address starts after a letter, so inside a word the www link and the scheme's address
	// are text, the run holds their `'` and `/`, and the address reads as written.
	insideAWord := map[string]string{"www\\.a'b@c.test": "www.a'b@c.test", "http://&#45;a.b@c.co": "http://-a.b@c.co"}
	// A row in a context, and Go's reading and rendering of it.
	type contextual struct {
		name, markdown, want, rendering string
		doc                             *Node
	}
	var reads []contextual
	for _, context := range contexts {
		for _, row := range rows {
			markdown, written := fmt.Sprintf(context.format, row.markdown), row.written
			if inWord, ok := insideAWord[row.markdown]; ok && context.name == "inside a word of a list item" {
				written = inWord
			}
			reads = append(reads, contextual{name: context.name + "/" + row.markdown, markdown: markdown, want: fmt.Sprintf(context.format, written)})
		}
	}
	for index := range reads {
		read := &reads[index]
		t.Run(read.name, func(t *testing.T) {
			doc, err := Parse(read.markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", read.markdown, err)
			}
			read.doc, read.rendering = doc, mustRender(t, doc)
			if read.rendering != read.want {
				t.Errorf("Render(Parse(%q)) = %q, want %q; Go reads %s", read.markdown, read.rendering, read.want, inlineSummaries(doc))
			}
			if err := RefuseMisreadDocument(doc); err != nil {
				t.Errorf("a write of %q is refused: %v", read.markdown, err)
			}
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
				if display := ReadForDisplay(read.markdown, mode); !withoutBlockIDs(display).Equal(withoutBlockIDs(doc)) {
					t.Errorf("the display read (%v) of %q is %s, and Parse's %s", mode, read.markdown, inlineSummaries(display), inlineSummaries(doc))
				}
			}
		})
	}
	// Parse refuses a link reference definition, so a reference link reaches Go through the display
	// read alone, which draws the definition as the text it is; its link is the writer's, and stays.
	const reference = "agent-[hosts@example.com][r]\n\n[r]: mailto:hosts@example.com\n"
	const referenceLink = `text "agent-" | text "hosts@example.com" link mailto:hosts@example.com`
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
		if got := inlineSummary(ReadForDisplay(reference, mode).Children[0]); got != referenceLink {
			t.Errorf("the display read (%v) of %q opens %s, want %s", mode, reference, got, referenceLink)
		}
	}
	t.Run("the engine", func(t *testing.T) {
		markdowns := []string{reference}
		for _, read := range reads {
			markdowns = append(markdowns, read.markdown, read.rendering)
		}
		readings := engineReadings(t, markdowns)
		if engine := readings[0]; engine == nil || len(engine.Children) != 1 || inlineSummary(engine.Children[0]) != referenceLink {
			t.Errorf("the engine reads %q as %s, want %s", reference, inlineSummaries(engine), referenceLink)
		}
		for index, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				if read.doc == nil {
					t.Skip("Go read no tree")
				}
				for offset, markdown := range []string{read.markdown, read.rendering} {
					if engine := readings[1+2*index+offset]; engine == nil || !withoutBlockIDs(engine).Equal(withoutBlockIDs(read.doc)) {
						t.Errorf("the engine reads %q as %s, and Go reads %q as %s", markdown, inlineSummaries(engine), read.markdown, inlineSummaries(read.doc))
					}
				}
			})
		}
	})
}

// refusedEmailShape is a row of testdata/refused-email-shapes.jsonl: a document holding an email
// address, the cause a write of it was once refused for, if any, a note where the row's reading
// was ruled on, and its inline runs as Go and the engine read it, each its text, or a node that is
// no text as its type in brackets, and the href of the link over it, if any. The file also
// records, under set and refused, where each shape was measured; no test reads them.
type refusedEmailShape struct {
	Markdown  string      `json:"markdown"`
	Mechanism string      `json:"mechanism"`
	Note      string      `json:"note"`
	Runs      []inlineRun `json:"runs"`
}

// The notes of two kinds of row of testdata/refused-email-shapes.jsonl start with these
// (TestLinkifyStoresEveryRefusedShape).
const (
	secondAddressNote = "a second address after an email link"
	explicitOnlyNote  = "an earlier link the renderer cannot write bare"
)

// inlineRun is one inline node of a reading: its text, and the href of the link over it, or "".
type inlineRun struct {
	Text string `json:"text"`
	Link string `json:"link"`
}

// inlineRuns is every inline node of doc, in document order, as an inlineRun.
func inlineRuns(doc *Node) []inlineRun {
	var runs []inlineRun
	Walk(doc, func(node *Node) bool {
		if !isInlineNodeType(node.Type) {
			return true
		}
		run := inlineRun{Text: node.Text}
		if node.Type != "text" {
			run.Text = "[" + node.Type + "]"
		}
		for _, mark := range node.Marks {
			if mark.Type == "link" {
				run.Link = mark.Attrs["href"].(string)
			}
		}
		runs = append(runs, run)
		return true
	})
	return runs
}

// R4 (INFRA-4224) stores every email address, so a write the rule once refused is stored now. The
// rows are 66 shapes, 55 of them once refused - the run reaching into a link a reader made (cause
// A), or a dropped link leaving a web address (cause B) - and 11 every build stores; 5 more of
// cause B, where the web address is inside the local part or opens with a scheme; and 4 whose
// earlier link the renderer cannot write bare. The engine's
// packages/proof-editor/tests/whole-email-links.test.ts reads the same rows. Each is read as the
// row says Go and the engine read it, a write of it is not refused (ParseForWrite), its rendering
// reads back as its tree, and the engine reads the markdown and the rendering as Go reads the
// markdown. A row of cause B keeps the email link the reader made and gets no web-address link.
// Four of the 11, noted secondAddressNote, hold a second address that a reader links from inside
// it, after an email link that would not read on into it
// (`alice@example.com/bob-smith@example.com`): they store with no link on the second address. The
// last four, noted explicitOnlyNote, are shapes the run rule refuses without its second exception
// (writtenExplicitOnly), where the earlier link the reader made stands next to an email link the
// writer wrote or starts `_www.`: they store as the reader read them, the later address linked as
// the reader linked it.
func TestLinkifyStoresEveryRefusedShape(t *testing.T) {
	shapes := readRefusedEmailShapes(t)
	docs := make([]*Node, len(shapes))
	noted := map[string]int{}
	var markdowns []string
	for index, shape := range shapes {
		doc, err := Parse(shape.Markdown)
		if err != nil {
			t.Errorf("Parse(%q): %v", shape.Markdown, err)
			markdowns = append(markdowns, shape.Markdown, shape.Markdown)
			continue
		}
		runs := inlineRuns(doc)
		if !slices.Equal(runs, shape.Runs) {
			t.Errorf("Go reads %q as %v, want %v", shape.Markdown, runs, shape.Runs)
		}
		if _, err := ParseForWrite(shape.Markdown, nil); err != nil {
			t.Errorf("a write of %q is refused: %v", shape.Markdown, err)
		}
		rendering := mustRender(t, doc)
		if back, err := Parse(rendering); err != nil || !back.Equal(doc) {
			t.Errorf("%q is written %q, which Go reads back as %s (%v), not %s", shape.Markdown, rendering, inlineSummaries(back), err, inlineSummaries(doc))
		}
		if shape.Mechanism == "B" {
			emails := 0
			for _, run := range runs {
				if strings.HasPrefix(run.Link, "mailto:") {
					emails++
				} else if run.Link != "" {
					t.Errorf("%q holds a web-address link, %v", shape.Markdown, run)
				}
			}
			if emails == 0 {
				t.Errorf("%q holds no email link", shape.Markdown)
			}
		}
		links := 0
		for _, run := range runs {
			if run.Link != "" {
				links++
			}
		}
		switch {
		case strings.HasPrefix(shape.Note, secondAddressNote):
			// The first address alone is linked.
			noted[secondAddressNote]++
			if links != 1 {
				t.Errorf("%q holds %d links, want the first address's alone", shape.Markdown, links)
			}
		case strings.HasPrefix(shape.Note, explicitOnlyNote):
			// As the reader read it: the earlier link and the later address's both.
			noted[explicitOnlyNote]++
			if links < 2 {
				t.Errorf("%q holds %d links, want the earlier link's and the later address's", shape.Markdown, links)
			}
		}
		docs[index] = doc
		markdowns = append(markdowns, shape.Markdown, rendering)
	}
	if noted[secondAddressNote] != 4 || noted[explicitOnlyNote] != 4 {
		t.Errorf("testdata/refused-email-shapes.jsonl notes %v, want four of %q and four of %q", noted, secondAddressNote, explicitOnlyNote)
	}
	readings := engineReadings(t, markdowns)
	for index, shape := range shapes {
		if docs[index] == nil {
			continue
		}
		for offset, markdown := range markdowns[2*index : 2*index+2] {
			if engine := readings[2*index+offset]; engine == nil || !withoutBlockIDs(engine).Equal(withoutBlockIDs(docs[index])) {
				t.Errorf("the engine reads %q as %s, and Go reads %q as %s", markdown, inlineSummaries(engine), shape.Markdown, inlineSummaries(docs[index]))
			}
		}
	}
}

// readRefusedEmailShapes is every row of testdata/refused-email-shapes.jsonl, which holds 75.
func readRefusedEmailShapes(t *testing.T) []refusedEmailShape {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "refused-email-shapes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var shapes []refusedEmailShape
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var shape refusedEmailShape
		if err := json.Unmarshal([]byte(line), &shape); err != nil {
			t.Fatalf("testdata/refused-email-shapes.jsonl: %v", err)
		}
		shapes = append(shapes, shape)
	}
	if len(shapes) != 75 {
		t.Fatalf("testdata/refused-email-shapes.jsonl holds %d shapes, want 75", len(shapes))
	}
	return shapes
}

// runHolding is the first inline run of doc whose text holds text (inlineRuns), or the zero run
// where none does.
func runHolding(doc *Node, text string) inlineRun {
	for _, run := range inlineRuns(doc) {
		if strings.Contains(run.Text, text) {
			return run
		}
	}
	return inlineRun{}
}

// laterAddress is the second address of each shape the tester found refused, which the rule reads
// with no link and the base links whole.
const laterAddress = "smith@example.com"

// R4 stores every text the base stores (main 948aeca5 stores each of these), each address as
// written or linked whole. These two hold an earlier email link the reader made and then a second
// address after `/`, as `alice@example.com/bob-smith@example.com` does, where the earlier link
// starts `b-_www.` or after a code span and a character reference: seeds 11, 23 and 4242 on
// math/rand's classic stream drew them (classicSeedShapes). The rule reads `smith@example.com`
// with no link, but the renderer writes the earlier email link explicit, and after an explicit
// link the rule keeps the link on `smith@example.com`, so no spelling of the rule's tree reads
// back: the write takes the base's reading of that address (FallBackEmailLinks). For each, (1) a
// write is not refused; (2) the tree the write stores renders to the text it stores, which reads
// back as that tree; (3) the browser editor's engine reads the stored text as the stored tree; and
// (4) the raw shape keeps the rule's reading, where Parse and the engine link nothing on
// `smith@example.com`, while the stored tree holds the base's link to it.
func TestLinkifyStoresTheShapesTheTesterFoundRefused(t *testing.T) {
	shapes := []string{
		"b-_www.@example.com./bob-smith@example.com\n",
		"`c`&period;.@x_y.com/bob-smith@example.com\n",
	}
	stored := make([]*Node, len(shapes))
	var markdowns []string
	for index, shape := range shapes {
		if _, err := ParseForWrite(shape, nil); err != nil {
			t.Errorf("a write of %q is refused: %v", shape, err)
		}
		tree, written, err := ParseWritten(shape, nil)
		if err != nil {
			t.Errorf("ParseWritten(%q): %v", shape, err)
			markdowns = append(markdowns, shape, shape)
			continue
		}
		if rendering := mustRender(t, tree); rendering != written.Markdown {
			t.Errorf("a write of %q stores %q, and its tree renders to %q", shape, written.Markdown, rendering)
		}
		if back, err := ParseRendering(written.Markdown); err != nil || !back.Equal(tree) {
			t.Errorf("a write of %q stores %q, which Go reads back as %s (%v), not as the stored tree %s", shape, written.Markdown, inlineSummaries(back), err, inlineSummaries(tree))
		}
		if run := runHolding(tree, laterAddress); run != (inlineRun{Text: laterAddress, Link: "mailto:" + laterAddress}) {
			t.Errorf("a write of %q stores %s, holding %v where the base links %s whole", shape, inlineSummaries(tree), run, laterAddress)
		}
		doc, err := Parse(shape)
		if err != nil {
			t.Errorf("Parse(%q): %v", shape, err)
		} else if run := runHolding(doc, laterAddress); run.Link != "" {
			t.Errorf("Go reads %q as %s, linking %v, where the rule links nothing on %s", shape, inlineSummaries(doc), run, laterAddress)
		}
		stored[index] = tree
		markdowns = append(markdowns, shape, written.Markdown)
	}
	readings := engineReadings(t, markdowns)
	for index, shape := range shapes {
		if stored[index] == nil {
			continue
		}
		if engine := readings[2*index+1]; engine == nil || !withoutBlockIDs(engine).Equal(withoutBlockIDs(stored[index])) {
			t.Errorf("a write of %q stores %q, which the engine reads as %s, not as the stored tree %s", shape, markdowns[2*index+1], inlineSummaries(engine), inlineSummaries(stored[index]))
		}
		if engine := readings[2*index]; engine == nil || runHolding(engine, laterAddress).Link != "" {
			t.Errorf("the engine reads %q as %s, where the rule links nothing on %s", shape, inlineSummaries(engine), laterAddress)
		}
	}
}

// FallBackEmailLinks gives an address the base's reading only where the rule's reading of it
// cannot be written so that it reads back. The rule reads the first shape the tester found refused
// with no link on `smith@example.com`, a tree no spelling reads back: the fallback gives that
// address the base's link and answers a tree whose rendering reads back as it, keeping the
// paragraph's block id and its text, a line after a hard break included, and leaving the tree it
// was given as it was. Each shape of testdata/refused-email-shapes.jsonl already reads back, and
// comes back as the tree it was given, uncopied, with changed false.
func TestLinkifyFallsBackToTheBaseWhereTheRuleDoesNotReadBack(t *testing.T) {
	const shape = "b-_www.@example.com./bob-smith@example.com\n"
	// inlineKinds is the kind of each inline node of doc's first block that is no text.
	inlineKinds := func(doc *Node) []string {
		var kinds []string
		for _, node := range doc.Children[0].Children {
			if node.Type != "text" {
				kinds = append(kinds, node.Type)
			}
		}
		return kinds
	}
	for _, markdown := range []string{shape, strings.TrimSuffix(shape, "\n") + "\\\nand on\n"} {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q): %v", markdown, err)
		}
		given := cloneNode(doc)
		if run := runHolding(doc, laterAddress); run.Link != "" {
			t.Fatalf("Go reads %q as %s, linking %v, where the rule links nothing on %s", markdown, inlineSummaries(doc), run, laterAddress)
		}
		tree, changed, err := FallBackEmailLinks(doc)
		if err != nil || !changed {
			t.Fatalf("FallBackEmailLinks(Parse(%q)) = %s, changed %v, %v; want the base's link on %s", markdown, inlineSummaries(tree), changed, err, laterAddress)
		}
		if run := runHolding(tree, laterAddress); run != (inlineRun{Text: laterAddress, Link: "mailto:" + laterAddress}) {
			t.Errorf("the fallback of %q is %s, holding %v where the base links %s whole", markdown, inlineSummaries(tree), run, laterAddress)
		}
		if TextContent(tree) != TextContent(doc) || !slices.Equal(inlineKinds(tree), inlineKinds(doc)) {
			t.Errorf("the fallback of %q is %s, not the text and inline nodes of %s", markdown, inlineSummaries(tree), inlineSummaries(doc))
		}
		written := mustRender(t, tree)
		if back, err := ParseRendering(written); err != nil || !back.Equal(tree) {
			t.Errorf("the fallback of %q is %s, written %q, which Go reads back as %s (%v)", markdown, inlineSummaries(tree), written, inlineSummaries(back), err)
		}
		if id := blockIDOf(doc.Children[0]); id == "" || blockIDOf(tree.Children[0]) != id {
			t.Errorf("the fallback of %q gives its paragraph the block id %q, not %q", markdown, blockIDOf(tree.Children[0]), id)
		}
		if !doc.EqualWithBlockIDs(given) {
			t.Errorf("the fallback of %q wrote the tree it was given: %s, was %s", markdown, inlineSummaries(doc), inlineSummaries(given))
		}
	}
	for _, shape := range readRefusedEmailShapes(t) {
		doc, err := Parse(shape.Markdown)
		if err != nil {
			t.Errorf("Parse(%q): %v", shape.Markdown, err)
			continue
		}
		tree, changed, err := FallBackEmailLinks(doc)
		if err != nil || changed || tree != doc {
			t.Errorf("FallBackEmailLinks(Parse(%q)) = %s, changed %v, %v; want the tree it was given, unchanged", shape.Markdown, inlineSummaries(tree), changed, err)
		}
		written := mustRender(t, tree)
		if back, err := ParseRendering(written); err != nil || !back.Equal(tree) {
			t.Errorf("FallBackEmailLinks(Parse(%q)) answers %s, written %q, which Go reads back as %s (%v)", shape.Markdown, inlineSummaries(tree), written, inlineSummaries(back), err)
		}
	}
}

// fallbackShape is a text a write stores only through the write path's fallback (fallbackTier),
// as the text main 1c7c8253 stores. Each reads back otherwise under the rule, so it does not fit
// testdata/refused-email-shapes.jsonl, whose every row's rule tree reads back as itself
// (TestLinkifyStoresEveryRefusedShape, TestLinkifyFallsBackToTheBaseWhereTheRuleDoesNotReadBack).
// tier is the tier a write of markdown stores it through (parseWritten), live the tier the
// fallback of the rule's tree of it answers through (FallBackEmailLinks of Parse), stored the
// rendering a write of it stores, which is the one main stores, measured with main's ParseForWrite
// and Render, and again the rendering a second write of stored stores, "" where that is stored.
type fallbackShape struct {
	markdown   string
	tier, live fallbackTier
	stored     string
	again      string
}

// fallbackShapes are texts only a tier of the fallback stores, each as main stores it. In the four
// `**…**`/`_…_` rows and `***x@y.co/…` the rule leaves an address unlinked and the emphasis beside
// it has no spelling that reads back; in `*<http://example.com>*…` a web address reads on into the
// address; in the rest an email link written explicit reads back with a link on `www`, and written
// bare (the base's spelling, inlineWithEscapes) it reads back under the rule with the later
// address unlinked.
var fallbackShapes = []fallbackShape{
	{"**projects/p/agent-hosts@example.com**_)_\n", baseLinksTier, baseLinksTier, "**projects/p/agent-**[**hosts@example.com**](mailto:hosts@example.com)*)*\n", ""},
	{"Mail **a/b-c@example.com**_._\n", baseLinksTier, baseLinksTier, "Mail **a/b-**[**c@example.com**](mailto:c@example.com)*.*\n", ""},
	{"**serviceAccounts/agent-hosts@example.com**_,_ see\n", baseLinksTier, baseLinksTier, "**serviceAccounts/agent-**[**hosts@example.com**](mailto:hosts@example.com)*,* see\n", ""},
	{"_a%b@example.com_**&**\n", baseLinksTier, baseLinksTier, "*a%*[*b@example.com*](mailto:b@example.com)**&**\n", ""},
	{"*<http://example.com>*_%c@d.co_\n", baseReadingTier, baseReadingTier, "*<http://example.com>%*[*c@d.co*](mailto:c@d.co)\n", ""},
	{"[x@y.co](mailto:x@y.co)/www.-@example.com\n", baseStoredTier, baseStoredTier, "x@y.co/www.-@example.com\n", ""},
	{"> <a@b.co>/www.&#45;@c__.__c**o***\n", baseStoredTier, baseStoredTier, "> a@b.co/www.-@c\\_\\_.\\_\\_c**o***\n", ""},
	// The rule reads the stored text with `_agent@c.co` unlinked, a tree whose own rendering, the
	// earlier address written explicit, reads back: so a second write stores that rendering, and
	// the renderer may not write a tree that reads back otherwise than it does (RendererVersion).
	{"*<a@b.co>/www._agent@c.co/b~~ob-smith@example~~.com*\n", baseStoredTier, baseStoredTier, "*a@b.co/www.\\_agent@c.co/b~~ob-smith@example~~.com*\n", "[*a@b.co*](mailto:a@b.co)*/www.\\_agent@c.co/b~~ob-smith@example~~.com*\n"},
	{"***x@y.co/.%.@y.c****o*)\n", baseLinksTier, baseLinksTier, "[***x@y.co***](mailto:x@y.co)***/.%***[***.@y.c***](mailto:.@y.c)*\\*\\*o*)\n", ""},
	{"- [x@y.co](mailto:x@y.co)/www.Z_@example-project.iam.gserviceaccount.*com.www*.q.com\n", baseStoredTier, baseStoredTier, "- x@y.co/www.Z\\_@example-project.iam.gserviceaccount.*com.www*.q.com\n", ""},
	{"<a@b.co>/www.9.&#45;@example-project.iam.gserviceaccount.[co](http://x.co)m/x\n", baseStoredTier, baseStoredTier, "a@b.co/www.9.-@example-project.iam.gserviceaccount.[co](http://x.co)m/x\n", ""},
	// Review shapes 2560, 9031, 11419, 11990: each holds a non-whole address beside a
	// trailing-underscore run that neither R1's rule nor main links; the fallback drops the phantom
	// link that only the rule tree's failed first rendering (`ats: false`) makes.
	{"> `x` \\-&#x2D;ftp://éx@y.co*@e.co_@d.cowww..!$_@a.b.c.test/x**(?(\\-@e.co_**\n", baseLinksTier, baseLinksTier, "> `x` --ftp://é[x@y.co](mailto:x@y.co)*\\@[e.co\\_@d.cowww](mailto:e.co_@d.cowww)..!$[_@a.b.c.test](mailto:_@a.b.c.test)/x\\*\\*(?(-\\@e.co\\_**\n", ""},
	{"1. ;}www.b.c@a_b.c%c@d.co `y`/.,&period;@www.e.co_*]<br>#$@b&*\n", baseLinksTier, baseLinksTier, "1. ;}[www.b.c@a_b.c](mailto:www.b.c@a_b.c)%[c@d.co](mailto:c@d.co) `y`/.,.\\@www.e.co\\_*]*<br>*#$\\@b&*\n", ""},
	{"- a\n  - &amp;<http://a.b>ZZ@x_y.com%c@d.co_a@b.co+){&period;_www.@example.com. and y@z.co_\n", baseLinksTier, baseLinksTier, "- a\n  - &<http://a.b>[ZZ@x_y.com](mailto:ZZ@x_y.com)%[c@d.co_a](mailto:c@d.co_a)\\@b.co+){.[\\_www.@example.com](mailto:_www.@example.com). and y\\@z.co\\_\n", ""},
	{"ref[^1]\n\n[^1]: [_e_}é&#45;@a.b.c.test&amp;c@d.co](http://l.k);agent-hosts_www.@e.c_o'c@d.co_q/;b.c@example.com. and y@z.co_\n", baseLinksTier, baseLinksTier, "ref[^1]\n\n[^1]: [*e*}é-@a.b.c.test&c@d.co](http://l.k);[agent-hosts_www.@e.c_o](mailto:agent-hosts_www.@e.c_o)'[c@d.co_q](mailto:c@d.co_q)/;[b.c@example.com](mailto:b.c@example.com). and y\\@z.co\\_\n", ""},
}

// fallbackStores is tree's rendering, and whether a write stores tree as that rendering: it reads
// back as tree as written, each textblock the rule reads otherwise read by the base reader
// (readBackEither), as the fallback's last tier holds its tree to.
func fallbackStores(t *testing.T, tree *Node) (string, bool) {
	t.Helper()
	rendering := mustRender(t, tree)
	back, err := ParseRendering(rendering)
	if err != nil {
		return rendering, false
	}
	base, err := parseRenderingAsBase(rendering)
	if err != nil {
		return rendering, false
	}
	return rendering, readsBackAsWritten(tree, readBackEither(tree, back, base))
}

// R4 (INFRA-4224) stores every text the base stores. A write of each fallbackShape is stored, by
// the tier the row names, as the text main stores: a tree of the first two tiers reads back as
// itself in Go and in the browser editor's engine, and the last tier's rendering, which the rule
// reads as another tree, reads back under the base reader as the tree stored. The replacement's
// parse (ParseWrittenAsReplacement), which POST /api/v1/markdown/round-trip answers and `dispatch
// artifact --force` reads, stores each as the write does (R1 of INFRA-4848). The rows are the texts
// api's TestEveryWriteThatCarriesTheWritersTextTakesTheFallback sends (reviewshapes.FallbackTexts).
func TestLinkifyStoresWhatOnlyTheFallbackStores(t *testing.T) {
	var readsBack []*Node
	var markdowns []string
	if texts := reviewshapes.FallbackTexts; !slices.EqualFunc(texts, fallbackShapes, func(text string, shape fallbackShape) bool { return text == shape.markdown }) {
		t.Errorf("reviewshapes.FallbackTexts = %q, not the texts of fallbackShapes", texts)
	}
	for _, shape := range fallbackShapes {
		tree, written, tier, err := parseWritten(shape.markdown, nil)
		if err != nil {
			t.Errorf("a write of %q is refused: %v", shape.markdown, err)
			continue
		}
		if tier != shape.tier {
			t.Errorf("a write of %q stores %s through tier %d, want tier %d", shape.markdown, inlineSummaries(tree), tier, shape.tier)
		}
		if rendering := mustRender(t, tree); rendering != written.Markdown {
			t.Errorf("a write of %q stores %q, and its tree renders to %q", shape.markdown, written.Markdown, rendering)
		}
		if written.Markdown != shape.stored {
			t.Errorf("a write of %q stores %q, where main stores %q", shape.markdown, written.Markdown, shape.stored)
		}
		if _, replaced, err := ParseWrittenAsReplacement(shape.markdown); err != nil || replaced.Markdown != written.Markdown {
			t.Errorf("the replacement's parse of %q stores %q (%v), where a write stores %q", shape.markdown, replaced.Markdown, err, written.Markdown)
		}
		back, err := ParseRendering(written.Markdown)
		if tier == baseStoredTier {
			if base, err := parseRenderingAsBase(written.Markdown); err != nil || !readsBackAsWritten(tree, base) {
				t.Errorf("a write of %q stores %q, which the base reads back as %s (%v), not as the stored tree %s", shape.markdown, written.Markdown, inlineSummaries(base), err, inlineSummaries(tree))
			}
			if err == nil && back.Equal(tree) {
				t.Errorf("a write of %q stores %q, which the rule reads back as the stored tree: the row needs no last tier", shape.markdown, written.Markdown)
			}
			continue
		}
		if err != nil || !back.Equal(tree) {
			t.Errorf("a write of %q stores %q, which Go reads back as %s (%v), not as the stored tree %s", shape.markdown, written.Markdown, inlineSummaries(back), err, inlineSummaries(tree))
		}
		readsBack = append(readsBack, tree)
		markdowns = append(markdowns, written.Markdown)
	}
	for index, engine := range engineReadings(t, markdowns) {
		if engine == nil || !withoutBlockIDs(engine).Equal(withoutBlockIDs(readsBack[index])) {
			t.Errorf("a write stores %q, which the engine reads as %s, not as the stored tree %s", markdowns[index], inlineSummaries(engine), inlineSummaries(readsBack[index]))
		}
	}
}

// The server's write of an editor's tree has no writer's markdown to fall back from. For each
// fallbackShape, the fallback of the rule's tree (FallBackEmailLinks of Parse) answers, by the tier
// the row names, a tree a write stores, its rendering reading back as it under the rule or, where
// the rule reads a textblock otherwise, under the base reader. An edit carries its markdown: each
// shapeEdit of the text, judged with the base reader's reading of it beside the edit's tree
// (FallBackMisreadWrite), is stored so too, as an upload of the edited document's text stores it.
func TestFallBackEmailLinksStoresWhatOnlyTheFallbackStores(t *testing.T) {
	for _, shape := range fallbackShapes {
		doc, err := Parse(shape.markdown)
		if err != nil {
			t.Errorf("Parse(%q): %v", shape.markdown, err)
			continue
		}
		read, err := readBackWritten(doc, maxSpanCells)
		if err != nil {
			t.Errorf("read back Parse(%q): %v", shape.markdown, err)
			continue
		}
		tree, tier, err := fallBackLive(doc, read)
		if err != nil || tier != shape.live {
			t.Errorf("the fallback of Parse(%q) answers %s through tier %d (%v), want tier %d", shape.markdown, inlineSummaries(tree), tier, err, shape.live)
		}
		public, changed, err := FallBackEmailLinks(doc)
		if err != nil || !public.EqualWithBlockIDs(tree) || changed != (tree != doc) {
			t.Errorf("FallBackEmailLinks(Parse(%q)) = %s, changed %t (%v), not the fallback's %s", shape.markdown, inlineSummaries(public), changed, err, inlineSummaries(tree))
		}
		if rendering, stores := fallbackStores(t, tree); !stores {
			t.Errorf("FallBackEmailLinks(Parse(%q)) answers %s, written %q, which a write does not store", shape.markdown, inlineSummaries(tree), rendering)
		}
		for _, edit := range shapeEdits {
			edited, rejection, err := edit.of(shape.markdown, false)
			if err != nil || rejection != "" {
				t.Errorf("%s of %q: %v %s", edit.name, shape.markdown, err, rejection)
				continue
			}
			stored, err := FallBackMisreadWrite(edited.before, edited.after, edited.written)
			if err != nil {
				t.Errorf("%s of %q is refused: %v", edited.name, shape.markdown, err)
				continue
			}
			rendering, stores := fallbackStores(t, stored)
			if !stores {
				t.Errorf("%s of %q stores %s, written %q, which a write does not store", edited.name, shape.markdown, inlineSummaries(stored), rendering)
			}
			if _, uploaded, err := ParseWritten(edited.upload, nil); err != nil || rendering != uploaded.Markdown {
				t.Errorf("%s of %q stores %q, where an upload of the same text stores %q (%v)", edited.name, shape.markdown, rendering, uploaded.Markdown, err)
			}
		}
	}
}

// The fallback's last tier is a fixed point, so a settlement writes no version after version:
// for each fallbackShape a write stores through it, the fallback of the tree the write stores, and
// of the tree the live path answers, is that tree, unchanged; and a second write of the rendering
// stored stores it again. The one row whose second write stores another rendering (again) stores
// a tree that reads back, which a third write keeps.
func TestTheFallbacksLastTierIsAFixedPoint(t *testing.T) {
	for _, shape := range fallbackShapes {
		if shape.tier != baseStoredTier {
			continue
		}
		tree, written, _, err := parseWritten(shape.markdown, nil)
		if err != nil {
			t.Errorf("a write of %q is refused: %v", shape.markdown, err)
			continue
		}
		if again, changed, err := FallBackEmailLinks(tree); err != nil || changed || again != tree {
			t.Errorf("the fallback of %s, the tree a write of %q stores, = %s, changed %t (%v); want it unchanged", inlineSummaries(tree), shape.markdown, inlineSummaries(again), changed, err)
		}
		if doc, err := Parse(shape.markdown); err != nil {
			t.Errorf("Parse(%q): %v", shape.markdown, err)
		} else if live, _, err := FallBackEmailLinks(doc); err != nil {
			t.Errorf("FallBackEmailLinks(Parse(%q)): %v", shape.markdown, err)
		} else if again, changed, err := FallBackEmailLinks(live); err != nil || changed || again != live {
			t.Errorf("the fallback of %s, the live path's answer for %q, = %s, changed %t (%v); want it unchanged", inlineSummaries(live), shape.markdown, inlineSummaries(again), changed, err)
		}
		want := shape.stored
		if shape.again != "" {
			want = shape.again
		}
		_, second, tier, err := parseWritten(written.Markdown, tree)
		if err != nil || second.Markdown != want {
			t.Errorf("a second write of %q stores %q (%v), want %q", written.Markdown, second.Markdown, err, want)
			continue
		}
		if shape.again == "" {
			continue
		}
		if tier != noFallback {
			t.Errorf("a second write of %q stores %q through tier %d, want a tree that reads back", written.Markdown, second.Markdown, tier)
		}
		if _, third, _, err := parseWritten(second.Markdown, nil); err != nil || third.Markdown != second.Markdown {
			t.Errorf("a third write of %q stores %q (%v), want it again", second.Markdown, third.Markdown, err)
		}
	}
}

// literalURL answers a URL at each offset of a line as a fresh read would, through the two records
// that keep a line linear: the domain read from an earlier trigger (literalDomains), which a www
// literal starting inside it reads again with its own underscores and dots, and a trail run
// already found to continue the URL (literalTrail).
func TestLiteralURLReadsEachOffsetAsAFreshRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		line string
		want map[int]int // offset → the URL's length, 0 for none; offsets not listed are checked against a fresh read only
	}{
		{"_www.a_www.a_www.ab", map[int]int{1: 0, 7: 0, 13: 6}},
		{"www.a_b.c.d www.d", map[int]int{0: 11, 12: 5}},
		{"www.x_y.z.com/q", map[int]int{0: 15}},
		{"www.a.b_c.d", map[int]int{0: 0}},
		{"https://x.test/a)\"; b", map[int]int{0: 16}},
		{"https://x.test/(a)) b", map[int]int{0: 18}},
		{"https://x.test/a&amp;&amp;) b", map[int]int{0: 16}},
		{"https://x.test/a&amp;x b", map[int]int{0: 22}},
		{"https://x.test/a.,;:!?'\"_~*)x b", map[int]int{0: 29}},
		{"https://x.test/a.,;:!?'\"_~*) b", map[int]int{0: 16}},
		{"https://x.test/a](b) https://x.test/c]x", map[int]int{0: 16, 21: 18}},
		{"HTTPS://X.TEST/Y www.", map[int]int{0: 16, 17: 0}},
	} {
		line := []byte(test.line)
		shared := &literalDomains{from: -1, end: -1}
		for offset := range len(line) {
			if !literalURLPrefix(line[offset:]) {
				continue
			}
			shared.base = offset
			got, _ := literalURL(line[offset:], shared)
			fresh, _ := literalURL(line[offset:], &literalDomains{from: -1, end: -1, base: offset})
			if got != fresh {
				t.Errorf("%q at %d: %d with the line's record, %d read fresh", test.line, offset, got, fresh)
			}
			if want, ok := test.want[offset]; ok && got != want {
				t.Errorf("%q at %d: length %d, want %d", test.line, offset, got, want)
			}
		}
	}
}

// A line of many addresses whose links the rule takes off is read in time linear in the line, and
// holds no link. Each link that goes asks whether a web address would then reach into its text
// (webAddressReachesInto), which reads the text beside the link only as far as the space on each
// side of it. Read to the line's ends, as it was, a line of `o'a@x.co`, whose `'` GFM does not
// link in a local part, took four times as long to parse for each doubling: in a two-processor
// gVisor pod, 57 ms for 1,000 addresses and 0.89 s for 4,000, and its CPU time grew 154 times
// from 64 addresses to 1,024, where read to the spaces it grew 19 times. The parse's CPU time over
// that step grows less than growthBound times (cputest.Growth), as timeGrowsLinearly holds a timed
// row.
func TestLinkifyUnlinksALineOfManyAddressesInLinearTime(t *testing.T) {
	const addresses = 1_024
	line := func(count int) string { return strings.Repeat("o'a@x.co ", count) + "\n" }
	doc, err := Parse(line(addresses))
	if err != nil {
		t.Fatalf("Parse a line of %d addresses: %v", addresses, err)
	}
	for _, run := range inlineRuns(doc) {
		if run.Link != "" {
			t.Fatalf("a line of %d addresses holds a link on %q to %s, want none", addresses, run.Text, run.Link)
		}
	}
	parse := func(count int) func() func() {
		markdown := line(count)
		return cputest.Again(func() {
			if _, err := Parse(markdown); err != nil {
				t.Fatalf("Parse a line of %d addresses: %v", count, err)
			}
		})
	}
	small := addresses / growthScale
	growth, smallWork, largeWork := cputest.Growth(growthSamples, growthScale, parse(small), parse(addresses))
	if growth >= growthBound {
		t.Fatalf("the parse's CPU time grew %.1f times, from %v for %d parses of %d addresses to %v for one of %d, want less than %d times",
			growth, smallWork, growthScale, small, largeWork, addresses, growthBound)
	}
	t.Logf("the parse's CPU time grew %.1f times, from %v for %d parses of %d addresses to %v for one of %d, at most %d", growth, smallWork, growthScale, small, largeWork, addresses, growthBound)
}

func inlineSummary(paragraph *Node) string {
	var parts []string
	for _, node := range paragraph.Children {
		part := fmt.Sprintf("%s %q", node.Type, node.Text)
		for _, mark := range node.Marks {
			if mark.Type == "link" {
				part += " link " + mark.Attrs["href"].(string)
			}
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " | ")
}
