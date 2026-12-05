// Package reviewshapes draws the email-address shapes of the round 6 deep review of PR #4369
// (INFRA-4224, finding 1): its generator, rebuilt with its draws unchanged, at seed 4369 and bound
// 20,000, with main's verdicts on them. pmdoc's tests hold the write path to every shape, and docs'
// and api's tests hold an edit of each, through the service and through its routes, to what an
// upload of it stores. It is an ordinary package rather than a _test.go file because those three
// packages cannot import one another's test helpers, and it imports nothing of pmdoc, so pmdoc's own
// tests can import it; nothing outside tests does.
package reviewshapes

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

// Seed and Bound fix the draw: rand.New(rand.NewPCG(Seed, Seed^0x4224)), the first Bound distinct
// markdowns.
const (
	Seed  = 4369
	Bound = 20000
)

// SHA256 is the sha256 of the drawn markdowns, each followed by a NUL, so a change to the generator
// that would move main's verdicts below fails a test before it reads them. The browser editor's
// generated test draws the same shapes with a TypeScript port of Shapes
// (packages/proof-editor/tests/review-shapes.ts) and holds its draw to this sum, so a change here is
// made there too.
const SHA256 = "6ee575d9ed1a807274b49e6563244328eac61da1cca5a2ddb19bf24ab3f0ab17"

// MainRefuses are the indexes of the shapes main e4584fae refuses to store, 86 of the 20,000; main
// stores every other one. They are main's own verdicts, the base's write itself: the review's
// program took them on 2026-11-20, on a `git archive e4584fae` copy of packages/envoy, by calling
// main's ParseForWrite(markdown, nil) on each row of the file PMDOC_REVIEW_SHAPES_OUT writes
// (pmdoc's TestWriteStoresEveryReviewShapeMainStores) and listing each index where it answers an
// error. INFRA-4848 took them again at main a234db15 and found the same 86, for an upload and for an
// edit's insert. To take them again, write that file at this build and run the same call over its
// rows at main.
var MainRefuses = []int{
	172, 202, 377, 423, 912, 1283, 1391, 1762, 2001, 2140, 2313, 2732, 2882, 3005, 3194, 3243, 3359,
	3731, 4038, 4062, 4292, 4546, 4726, 4871, 4985, 5092, 5274, 5475, 6153, 6185, 6617, 6914, 7187,
	7526, 7714, 8318, 8827, 9021, 9116, 9309, 9343, 10332, 10668, 10792, 10940, 11431, 11753, 11854,
	12023, 12092, 12221, 12308, 12682, 12699, 12834, 12993, 13053, 13056, 13346, 13852, 13901,
	14115, 14507, 14914, 15033, 15662, 15796, 16216, 16731, 16739, 16953, 17601, 17878, 18118,
	18304, 18346, 18503, 18532, 18556, 18861, 19100, 19303, 19636, 19640, 19851, 19968,
}

// UploadReadsAsBase are the indexes of the 10 shapes main stores whose upload stores the base
// reader's reading of the writer's markdown, the write path's second tier, since no tree the rule
// reads of them, with the base's links or without, reads back: the 10 an edit's insert refused at
// 8d2cff66 (INFRA-4224 round 12), which R1 of INFRA-4848 names. pmdoc's
// TestTheSecondTierKeepsAnAnchorOverTheTextItCovers finds them again by the tier each upload takes.
var UploadReadsAsBase = []int{1794, 4781, 6772, 9161, 9382, 11970, 15366, 17501, 17667, 19977}

// PasteReadsOtherwiseInLinks is the one shape main stores beside UploadReadsAsBase whose paste a
// settlement at the pre-split commit 3a2b339b versioned so that the version reads back otherwise,
// in links alone, as the third case does for an upload: R1 of INFRA-4848 names it with the 10 as
// the browser path's exception.
const PasteReadsOtherwiseInLinks = 17586

// RefusedPasteReadsOtherwise are the indexes of the 51 shapes of MainRefuses whose paste the
// browser path's exception may version so that the version reads back otherwise. A paste is in
// the room before any settlement, so nothing refuses it: R1 of INFRA-4848 bounds the exception for
// a text main refuses to these. 50 of them are those a settlement at the pre-split commit 3a2b339b
// versioned so (the planner's probe of 2026-11-30,
// dispatch://INFRA-4848/comment/76fd43d4-1277-4577-9332-606a9fb21421). The 51st is 2732, whose
// paste leaves ` _q@e.c_o` plain, a run R1's rule links whole reading the room's rendering, which
// the live repair adds no link on: the architect's ruling of 2026-12-01,
// dispatch://INFRA-4848/comment/426ca89f-4776-407b-8bfb-b1ab4f8f4560.
var RefusedPasteReadsOtherwise = []int{
	202, 377, 423, 1283, 1391, 2001, 2140, 2313, 2732, 2882, 3243, 3731, 4038, 4292, 4985, 5092,
	5274, 5475, 6153, 6185, 6914, 7187, 8318, 9021, 9116, 9309, 9343, 10332, 10668, 10940, 11431,
	11854, 12308, 12699, 12834, 13053, 13056, 13346, 13852, 13901, 14507, 16216, 17601, 18304,
	18346, 18532, 18556, 19100, 19636, 19851, 19968,
}

// FallbackTexts are the texts of pmdoc's fallbackShapes table (pmdoc/linkify_test.go), which a
// write stores only through a tier of the write path's fallback, each as main 1c7c8253 stores it.
// pmdoc's TestLinkifyStoresWhatOnlyTheFallbackStores holds the two lists to each other.
var FallbackTexts = []string{
	"**projects/p/agent-hosts@example.com**_)_\n",
	"Mail **a/b-c@example.com**_._\n",
	"**serviceAccounts/agent-hosts@example.com**_,_ see\n",
	"_a%b@example.com_**&**\n",
	"*<http://example.com>*_%c@d.co_\n",
	"[x@y.co](mailto:x@y.co)/www.-@example.com\n",
	"> <a@b.co>/www.&#45;@c__.__c**o***\n",
	"*<a@b.co>/www._agent@c.co/b~~ob-smith@example~~.com*\n",
	"***x@y.co/.%.@y.c****o*)\n",
	"- [x@y.co](mailto:x@y.co)/www.Z_@example-project.iam.gserviceaccount.*com.www*.q.com\n",
	"<a@b.co>/www.9.&#45;@example-project.iam.gserviceaccount.[co](http://x.co)m/x\n",
	"> `x` \\-&#x2D;ftp://éx@y.co*@e.co_@d.cowww..!$_@a.b.c.test/x**(?(\\-@e.co_**\n",
	"1. ;}www.b.c@a_b.c%c@d.co `y`/.,&period;@www.e.co_*]<br>#$@b&*\n",
	"- a\n  - &amp;<http://a.b>ZZ@x_y.com%c@d.co_a@b.co+){&period;_www.@example.com. and y@z.co_\n",
	"ref[^1]\n\n[^1]: [_e_}é&#45;@a.b.c.test&amp;c@d.co](http://l.k);agent-hosts_www.@e.c_o'c@d.co_q/;b.c@example.com. and y@z.co_\n",
}

// Shape is one drawn shape: the name of the block it stands in, and its markdown.
type Shape struct{ Container, Markdown string }

// before is what stands before a local part, one to three entries in a row.
var before = []string{"", "", " ", "x ", "q", "é", "/", "a/", "q/", "-", ".", "+", "_", "%", "'", "&", "&amp;", "&#45;", "&#x2D;", "&period;", "&lowbar;", "&#64;", `\-`, `\_`, `\.`, `\*`, "www.", "_www.", "b-_www.", "www.a.b", "http://", "https://", "http://a.b/", "ftp://", "mailto:", "x@y.co", "x@y.co/", "a@b.co+", "*e*", "**b**", "_e_", "`c`", "~~s~~", "<b>", "</b>", "<br>", "[l](http://a.b)", "[x@y.co](mailto:x@y.co)", "<x@y.co>", "<http://a.b>", "(", ")", "[", "]", "!", "#", "$", "=", "?", "^", "{", "}", "~", ":", ";", ",", "\"", "*", "**", "a.b", "a-b", "www.x.y/"}

// local is what a local part is made of, one to three entries in a row.
var local = []string{"a", "hosts", "agent-hosts", "b.c", "www.", "www.a.b", "_www.", "-", ".", "+", "_", "%", "&", "'", "/", "!", "#", "$", "=", "?", "^", "`", "{", "}", "~", "*", "&#45;", "&amp;", "&period;", `\.`, `\_`, `\-`, "é", "9", "Z", "http://", "x@y.co"}

// domains is the domain after the `@`, one entry.
var domains = []string{"example.com", "e.co", "x_y.com", "a.b", "www.e.co", "example.com.", "ex-ample.co.uk", "a_b.c", "b", "a.b.c.test", "e.co-", "e.c_o", "e.co_"}

// after is what follows the domain, one entry.
var after = []string{"", "", " y", ".", "..", "/x", "-", "_", "%", "*", "**", "`", "&", ")", "]", "@d.co", "/bob-smith@example.com", "/b-c@d.co", ".www.q.com", "&#64;e.co", " and y@z.co", ",c@d.co", "+c@d.co", "-c@d.co", "_c@d.co", "&#45;c@d.co", "&amp;c@d.co", "'c@d.co", "%c@d.co", "?x", ":x", "~", "<br>", "/www.q.r"}

// wrappers is what each segment is wrapped in, one entry per segment.
var wrappers = []string{"%s", "%s", "%s", "*%s*", "**%s**", "_%s_", "~~%s~~", "[%s](http://l.k)", "`x` %s", "%s `y`"}

// containers is the block a shape stands in: 14 entries, the paragraph twice.
var containers = []struct{ name, format string }{
	{"a paragraph", "%s\n"},
	{"a paragraph", "%s\n"},
	{"a heading", "# %s\n"},
	{"a list item", "- %s\n"},
	{"a nested list item", "- a\n  - %s\n"},
	{"a quote", "> %s\n"},
	{"a list item in a quote", "> - %s\n"},
	{"a table cell", "| a |\n| --- |\n| %s |\n"},
	{"a typed block", ":::callout{#c1 kind=\"note\" title=\"T\"}\n%s\n:::\n"},
	{"an ordered list item", "1. %s\n"},
	{"a line after a backslash hard break", "x\\\n%s\n"},
	{"a footnote definition", "ref[^1]\n\n[^1]: %s\n"},
	{"a task item", "- [ ] %s\n"},
	{"a line after a two-space hard break", "x  \n%s\n"},
}

// Shapes draws the shapes: one to three segments, each wrapped; a text opening `<?`, `<!` or `:` is
// dropped; then a container, a table cell's `|` escaped and a text with a backslash before a `|` or
// at its end drawn in no cell; each markdown once.
func Shapes() []Shape {
	draw := rand.New(rand.NewPCG(Seed, Seed^0x4224))
	seen := map[string]bool{}
	var out []Shape
	for len(out) < Bound {
		var text string
		for range 1 + draw.IntN(3) {
			seg := segment(draw)
			text += fmt.Sprintf(wrappers[draw.IntN(len(wrappers))], seg)
		}
		if strings.HasPrefix(text, "<?") || strings.HasPrefix(text, "<!") || strings.HasPrefix(text, ":") {
			continue
		}
		container := containers[draw.IntN(len(containers))]
		if strings.HasPrefix(container.format, "|") {
			if strings.Contains(text, `\|`) || strings.HasSuffix(text, "\\") {
				continue
			}
			text = strings.ReplaceAll(text, "|", `\|`)
		}
		md := fmt.Sprintf(container.format, text)
		if seen[md] {
			continue
		}
		seen[md] = true
		out = append(out, Shape{container.name, md})
	}
	return out
}

// segment is one segment: what stands before the local part, the local part, an `@`, the domain and
// what follows it.
func segment(draw *rand.Rand) string {
	return Entries(draw, before, 3) + Entries(draw, local, 3) + "@" + domains[draw.IntN(len(domains))] + after[draw.IntN(len(after))]
}

// Entries is one to most entries of from in a row, drawn from draw: how many, then each.
func Entries(draw *rand.Rand, from []string, most int) string {
	var b strings.Builder
	for range 1 + draw.IntN(most) {
		b.WriteString(from[draw.IntN(len(from))])
	}
	return b.String()
}
