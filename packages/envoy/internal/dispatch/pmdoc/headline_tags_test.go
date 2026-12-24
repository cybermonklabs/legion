package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

func TestASearchSnippetKeepsTheTextItsHeadlineReadAsATag(t *testing.T) {
	t.Parallel()
	longComment := "<!-- " + strings.Repeat("x", 2100) + " -->"
	bareComment := "<!--" + strings.Repeat("x", 2100) + "-->"
	const counted = " one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
		"sixteen seventeen eighteen nineteen twenty twentyone twentytwo twentythree"
	for _, test := range []struct {
		name, source, headline, want string
		checks                       []func(t *testing.T, snippet string)
	}{
		{
			name:     "a tag in a short body",
			source:   "zqai <img src=x> kept",
			headline: snippetStart + "zqai" + snippetStop + "   kept",
			want:     snippetStart + "zqai" + snippetStop + " <img src=x> kept",
			checks:   []func(*testing.T, string){readsText("zqai  kept"), readsHTML("<img src=x>")},
		},
		{
			name:     "a comment's markers in two code spans",
			source:   "Write `<!--` to open a comment and `-->` to close it",
			headline: "Write ` ` to " + snippetStart + "close" + snippetStop,
			want:     "Write `<!--` to open a comment and `-->` to " + snippetStart + "close" + snippetStop + " it",
			checks:   []func(*testing.T, string){inCodeSpan("<!--"), inCodeSpan("-->")},
		},
		{
			name:     "tags in a code span",
			source:   "Use `<b>bold</b>` for bold zqai text",
			headline: "bold ` for bold " + snippetStart + "zqai" + snippetStop + " text",
			want:     "Use `<b>bold</b>` for bold " + snippetStart + "zqai" + snippetStop + " text",
			checks:   []func(*testing.T, string){inCodeSpan("<b>bold</b>")},
		},
		{
			name: "tags in a long body cut in the middle of prose",
			source: "Some words open the comment before the bold part. **one two three four five six seven eight " +
				"nine ten eleven twelve the new <b>gyroscope</b> rig today** and then the <img src=\"rig.png\" " +
				"alt=\"rig\"> deploy goes out for the rest of the week until friday comes around again",
			headline: "four five six seven eight nine ten eleven twelve the new  " + snippetStart + "gyroscope" +
				snippetStop + "  rig today** and then the   deploy goes out for the rest",
			want: "four five six seven eight nine ten eleven twelve the new <b>" + snippetStart + "gyroscope" +
				snippetStop + "</b> rig today and then the <img src=\"rig.png\" alt=\"rig\"> deploy goes out for the rest",
			checks: []func(*testing.T, string){readsNoBold, readsHTML("<b>", "</b>", `<img src="rig.png" alt="rig">`)},
		},
		{
			name: "tags in a fenced code block",
			source: "We went over the whole plan for the next quarter with the platform team this morning and agreed " +
				"on most of it before lunch.\n\n```html\n<div class=\"steps\">\n<p>step one alpha bravo charlie</p>\n" +
				"<p>step two delta echo foxtrot</p>\n<p>step three golf hotel india</p>\n" +
				"<div class=\"x\">run gyroscope calibrate now</div>\n<p>step four juliet kilo lima</p>\n" +
				"<p>step five mike november oscar</p>\n</div>\n```\n\nThen report back to the platform team before " +
				"the end of the week please.",
			headline: "step two delta echo foxtrot \n step three golf hotel india \n run " + snippetStart + "gyroscope" +
				snippetStop + " calibrate now \n step four juliet kilo lima \n step five mike november oscar",
			want: "```html\n<p>step two delta echo foxtrot</p>\n<p>step three golf hotel india</p>\n<div class=\"x\">run " +
				snippetStart + "gyroscope" + snippetStop + " calibrate now</div>\n<p>step four juliet kilo lima</p>\n" +
				"<p>step five mike november oscar</p>",
			checks: []func(*testing.T, string){inCodeBlock("gyroscope"), inCodeBlock(`<div class="x">run`)},
		},
		{
			name:     "a tag too long for ts_headline to write",
			source:   "zqai " + longComment + " kept now",
			headline: snippetStart + "zqai" + snippetStop + "  kept",
			want:     snippetStart + "zqai" + snippetStop + " " + longComment + " kept now",
			checks:   []func(*testing.T, string){readsText("zqai  kept now"), readsHTML(longComment)},
		},
		{
			name:     "a dropped tag right before the matched word",
			source:   "alpha " + bareComment + "zqai kept now",
			headline: "alpha " + snippetStart + "zqai" + snippetStop + " kept",
			want:     "alpha " + bareComment + snippetStart + "zqai" + snippetStop + " kept now",
			checks:   []func(*testing.T, string){readsText("alpha zqai kept now"), readsHTML(bareComment)},
		},
		{
			name:     "a dropped tag right after the matched word",
			source:   "alpha zqai" + bareComment + " kept now",
			headline: "alpha " + snippetStart + "zqai" + snippetStop + " kept",
			want:     "alpha " + snippetStart + "zqai" + snippetStop + bareComment + " kept now",
			checks:   []func(*testing.T, string){readsText("alpha zqai kept now"), readsHTML(bareComment)},
		},
		{
			name:     "a `<` that opens no tag beside tags",
			source:   "if 2 < 3 then <b>zqai</b> kept now",
			headline: "then  " + snippetStart + "zqai" + snippetStop + "  kept",
			want:     "if 2 < 3 then <b>" + snippetStart + "zqai" + snippetStop + "</b> kept now",
			checks:   []func(*testing.T, string){readsText("if 2 < 3 then zqai kept now"), readsHTML("<b>", "</b>")},
		},
		{
			name: "a comment holding a delimiter in a long body cut",
			source: "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
				"alpha zqai <!-- see _config here --> kept beta gamma sixteen seventeen eighteen nineteen twenty " +
				"twentyone twentytwo twentythree twentyfour twentyfive twentysix twentyseven twentyeight " +
				"twentynine thirty",
			headline: "seven eight nine ten eleven twelve thirteen fourteen fifteen alpha " + snippetStart + "zqai" +
				snippetStop + "   kept beta gamma sixteen seventeen eighteen nineteen twenty twentyone twentytwo " +
				"twentythree twentyfour twentyfive",
			want: "seven eight nine ten eleven twelve thirteen fourteen fifteen alpha " + snippetStart + "zqai" +
				snippetStop + " <!-- see _config here --> kept beta gamma sixteen seventeen eighteen nineteen " +
				"twenty twentyone twentytwo twentythree twentyfour twentyfive",
			checks: []func(*testing.T, string){readsHTML("<!-- see _config here -->")},
		},
		{
			name: "a comment's markers in two code spans in a long body cut",
			source: "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
				"**Write `<!--` to open** a comment and `-->` to zqai close it, then go on sixteen seventeen " +
				"eighteen nineteen twenty twentyone twentytwo twentythree twentyfour twentyfive twentysix " +
				"twentyseven twentyeight twentynine thirty",
			headline: "seven eight nine ten eleven twelve thirteen fourteen fifteen **Write ` ` to " + snippetStart +
				"zqai" + snippetStop + " close it, then go on sixteen seventeen eighteen nineteen twenty " +
				"twentyone twentytwo",
			want: "seven eight nine ten eleven twelve thirteen fourteen fifteen **Write `<!--` to open** a comment " +
				"and `-->` to " + snippetStart + "zqai" + snippetStop + " close it, then go on sixteen seventeen " +
				"eighteen nineteen twenty twentyone twentytwo",
			checks: []func(*testing.T, string){inCodeSpan("<!--"), inCodeSpan("-->"), inBold("to open")},
		},
		{
			name: "a comment that starts a long body holding no match",
			source: "<!-- note --> one two three four five six seven eight nine ten eleven twelve thirteen " +
				"fourteen fifteen sixteen seventeen eighteen nineteen twenty twentyone twentytwo twentythree " +
				"twentyfour twentyfive twentysix twentyseven",
			headline: "  one two three four five six seven eight nine ten eleven twelve",
			want:     "<!-- note --> one two three four five six seven eight nine ten eleven twelve",
		},
		{
			name:     "a tag that holds a space right before the window's first word",
			source:   "Before" + short + ` <a href="https://x.example/a">zqai</a>` + counted + " twentyfour twentyfive",
			headline: snippetStart + "zqai" + snippetStop + " " + counted,
			want:     `<a href="https://x.example/a">` + snippetStart + "zqai" + snippetStop + "</a>" + counted,
			checks:   []func(*testing.T, string){readsText("zqai" + counted), readsHTML(`<a href="https://x.example/a">`, "</a>")},
		},
		{
			name:     "a tag that holds a space right after the window's last word",
			source:   "Before" + short + " zqai" + counted + `<a href="https://x.example/b">more</a> words after it here`,
			headline: snippetStart + "zqai" + snippetStop + counted,
			want:     snippetStart + "zqai" + snippetStop + counted + `<a href="https://x.example/b">more</a>`,
			checks:   []func(*testing.T, string){readsText("zqai" + counted + "more"), readsHTML(`<a href="https://x.example/b">`, "</a>")},
		},
		{
			name:     "a comment that holds a backtick before the window's first word",
			source:   "Before" + short + "\n\nx <!-- `-->` `zqai*`" + counted + " twentyfour twentyfive",
			headline: snippetStart + "zqai" + snippetStop + "*`" + counted,
			want:     "<!-- `-->` `" + snippetStart + "zqai" + snippetStop + "`" + counted,
			checks:   []func(*testing.T, string){readsHTML("<!-- `-->` `" + snippetStart + "zqai" + snippetStop + "`" + counted), marksAsADocument("zqai")},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown
			if got != test.want {
				t.Fatalf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
			for _, check := range test.checks {
				check(t, got)
			}
		})
	}
}

func TestASearchSnippetTheTagsCannotPlaceIsReadAlone(t *testing.T) {
	t.Parallel()
	disagreed := snippetStart + "zqai" + snippetStop + "   kept"
	if got := SearchSnippet(disagreed, "zqai <a😀> kept", snippetStart, snippetStop, DisplayLatest).Markdown; got != disagreed {
		t.Errorf("a headline the port's tags cannot place became %q, want it alone", got)
	}
}

func TestASearchSnippetIsNoPlaceInsideATag(t *testing.T) {
	t.Parallel()
	prose := "zqai kept beta gamma delta epsilon one two three four five six seven eight nine ten " +
		"eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen"
	for _, test := range []struct{ source, headline, want string }{
		{
			source:   "</a> a" + strings.Repeat(" w", SearchSnippetWords),
			headline: snippetStart + "a" + snippetStop,
			want:     snippetStart + "a" + snippetStop,
		},
		{
			source:   "<!--" + prose + " nineteen twenty--> " + prose + " nineteen twenty",
			headline: snippetStart + strings.Replace(prose, "zqai", "zqai"+snippetStop, 1),
			want:     snippetStart + strings.Replace(prose, "zqai", "zqai"+snippetStop, 1),
		},
	} {
		if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
			t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
		}
	}
}

func TestASearchSnippetKeepsATagTheDeploymentsCtypeReads(t *testing.T) {
	t.Parallel()
	headline := snippetStart + "zqai" + snippetStop + "   kept"
	for _, tag := range []string{
		"<a\u3000href=x>",
		"<a href=x\u2003title=y>",
		"<a\u05b0b>",
		"<a\u2160b>",
	} {
		source := "zqai " + tag + " kept"
		if got, want := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest).Markdown, snippetStart+"zqai"+snippetStop+" "+tag+" kept"; got != want {
			t.Errorf("SearchSnippet(%q, %q) = %q, want %q", headline, source, got, want)
		}
	}
}

func TestASnippetReadsAsATagWhatTheTextSearchParserReadsAsOne(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		source string
		tags   []string
	}{
		{source: "a <img src=x> b", tags: []string{"<img src=x>"}},
		{source: "a <a title='x > y'> b", tags: []string{"<a title='x > y'>"}},
		{source: `a <a t="a\"b"> b`, tags: []string{`<a t="a\"b">`}},
		{source: `a <a t='it\'s'> b`, tags: []string{`<a t='it\'s'>`}},
		{source: "a <br/> b", tags: []string{"<br/>"}},
		{source: "a <br /> b", tags: []string{"<br />"}},
		{source: "a </a/> b", tags: []string{"</a/>"}},
		{source: "a </a b> b", tags: []string{"</a b>"}},
		{source: "a <a b> b", tags: []string{"<a b>"}},
		{source: "a <a b=c d> b", tags: []string{"<a b=c d>"}},
		{source: "a <a b=~%&?#> b", tags: []string{"<a b=~%&?#>"}},
		{source: "a <a\thref=x> b", tags: []string{"<a\thref=x>"}},
		{source: "a <a.b-c:d_e> b", tags: []string{"<a.b-c:d_e>"}},
		{source: "a <:x> b", tags: []string{"<:x>"}},
		{source: "a <_y> b", tags: []string{"<_y>"}},
		{source: "a <!DOCTYPE html> b", tags: []string{"<!DOCTYPE html>"}},
		{source: "a <!doctype html> b", tags: []string{"<!doctype html>"}},
		{source: `a <?xml v="1"?> b`, tags: []string{`<?xml v="1"?>`}},
		{source: "a <!-- c --> b", tags: []string{"<!-- c -->"}},
		{source: "a <!-- c ---> b", tags: []string{"<!-- c --->"}},
		{source: "a <!----> b", tags: []string{"<!---->"}},
		{source: "a <!--->z --> b", tags: []string{"<!--->z -->"}},
		{source: "a <!-->z --> b", tags: []string{"<!-->z -->"}},
		{source: "a <!--->z b"},
		{source: `a <a t="\x\y\"y"> b`, tags: []string{`<a t="\x\y\"y">`}},
		{source: `a <a t="\x\"y"> b`},
		{source: "a <a <b> c", tags: []string{"<b>"}},
		{source: "a <a/b> b"},
		{source: "a <a/ > b"},
		{source: "a </3> b"},
		{source: "a <3b> b"},
		{source: "a <b c=@> b"},
		{source: "a <a&b> b"},
		{source: "a <? x> b"},
		{source: "a <?y> b"},
		{source: "a <!e> b"},
		{source: "a <b"},
		{source: `a <a href="x"`},
		{source: "a <!-- c"},
		{source: `a <a t="x\`},
		{source: `a b <a t="\x`},
		{source: "a <aé> b", tags: []string{"<aé>"}},
		{source: `a <a t="é"> b`, tags: []string{`<a t="é">`}},
		{source: "a <é> b"},
		{source: "a <a t=é> b"},
	} {
		var read []string
		for _, tag := range headlineTags(test.source) {
			read = append(read, test.source[tag.start:tag.end])
		}
		if !slices.Equal(read, test.tags) {
			t.Errorf("%q reads the tags %q, want %q", test.source, read, test.tags)
		}
	}
	for _, test := range []struct {
		bytes int
		kept  bool
	}{{bytes: 2047, kept: true}, {bytes: 2048, kept: false}} {
		comment := "<!-- " + strings.Repeat("x", test.bytes-len("<!--  -->")) + " -->"
		tags := headlineTags("zqai " + comment + " kept now")
		if len(tags) != 1 || tags[0].end-tags[0].start != test.bytes || tags[0].kept != test.kept {
			t.Errorf("a comment of %d bytes reads as the tags %+v, want one kept=%v", test.bytes, tags, test.kept)
		}
	}
}

func TestASearchSnippetSetsBackATagOfTheParsersBoundFromEitherServersHeadline(t *testing.T) {
	t.Parallel()
	comment := "<!--" + strings.Repeat("x", headlineTagMaxBytes-len("<!---->")) + "-->"
	match := snippetStart + "zqai" + snippetStop
	for _, test := range []struct {
		name, source, headline, want string
	}{
		{"after the match, as 18.7 writes it", "zqai " + comment + " kept", match + "   kept", match + " " + comment + " kept"},
		{"after the match, as 18.6 writes it", "zqai " + comment + " kept", match + "  kept", match + " " + comment + " kept"},
		{"before the match, as 18.7 writes it", "kept " + comment + " zqai", "kept   " + match, "kept " + comment + " " + match},
		{"before the match, as 18.6 writes it", "kept " + comment + " zqai", "kept  " + match, "kept " + comment + " " + match},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
				short := func(text string) string { return strings.Replace(text, comment, "<2,047-byte comment>", 1) }
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, short(test.source), short(got), short(test.want))
			}
		})
	}
}

func TestATagInACutFragmentIsLeftByteForByte(t *testing.T) {
	t.Parallel()
	for _, fragment := range []string{
		"fifteen alpha zqai <!-- see _config here --> kept beta",
		"fifteen alpha zqai <!-- **note: keep --> kept beta",
		`fifteen alpha zqai <img alt="*star" src=x> kept beta`,
		`fifteen alpha zqai <a title="~~old" href=x> kept beta`,
		"fifteen alpha zqai <!-- [draft --> kept beta",
		`fifteen alpha zqai <a title="[x](y">`,
		`<a title="x](y)" href=z> kept beta gamma`,
		"fifteen alpha zqai <!-- a ` -->",
		"<img alt=\"`\" src=x> and `code` here",
	} {
		balanced(t, fragment, fragment)
	}
	balanced(t, `report back** <img alt="*star" src=x> eleven`, `report back <img alt="*star" src=x> eleven`)
	balanced(t, "report back** <!-- x -->`dispatch-deploy.y", "report back <!-- x -->dispatch-deploy.y")
}

func TestACutReadsACodeSpanThatStartsBeforeATagAsCode(t *testing.T) {
	t.Parallel()
	whole := "Write `<!--` to open a **comment and `-->` to close it** now"
	balanced(t, whole, whole)

	text := "`<!--` a <b> `-->` c"
	if tags := headlineTags(text); len(tags) != 1 || tags[0].start != 1 || tags[0].end != 17 {
		t.Errorf("headlineTags(%q) = %+v, want the one comment [1, 17)", text, tags)
	}
	want := []cutSpan{{start: 0, end: 6}, {start: 9, end: 12, tag: true}, {start: 13, end: 18}}
	if got := cutSpans(text); !slices.Equal(got, want) {
		t.Errorf("cutSpans(%q) = %+v, want %+v", text, got, want)
	}
}

func TestNoRemovalTakesAByteOfATagThatStartsInACodeSpan(t *testing.T) {
	t.Parallel()
	balanced(t, "`<!--` c~~ --> ***y", "`<!--` c~~ --> y")
	balanced(t, "`<!--` a `b -->", "`<!--` a `b -->")
	balanced(t, "`<!--` read [the docs -->", "`<!--` read [the docs -->")
}

func TestACutLinkWhoseDestinationIsATagKeepsItsWords(t *testing.T) {
	t.Parallel()
	balanced(t, "line](<a.md>) zqai eleven twelve", "line zqai eleven twelve")
	balanced(t, "read [the docs](<a.md>", "read the docs")
}

func TestACutLinkMendLeavesACodeSpanByteForByte(t *testing.T) {
	t.Parallel()
	for _, fragment := range []string{
		"fifteen alpha zqai `x <!-- [draft --> y` kept beta",
		"`<!-- a](b) -->` alpha zqai kept beta",
		"fifteen alpha zqai `arr[0` kept beta",
		"`a](b)` alpha zqai kept beta",
		"alpha zqai kept `[x](y`",
	} {
		balanced(t, fragment, fragment)
	}
	source := "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
		"alpha zqai `x <!-- [draft --> y` kept beta gamma sixteen seventeen eighteen nineteen twenty " +
		"twentyone twentytwo twentythree twentyfour twentyfive"
	headline := "seven eight nine ten eleven twelve thirteen fourteen fifteen alpha " + snippetStart + "zqai" +
		snippetStop + " `x   y` kept beta gamma sixteen seventeen eighteen nineteen twenty twentyone " +
		"twentytwo twentythree"
	want := "seven eight nine ten eleven twelve thirteen fourteen fifteen alpha " + snippetStart + "zqai" +
		snippetStop + " `x <!-- [draft --> y` kept beta gamma sixteen seventeen eighteen nineteen twenty " +
		"twentyone twentytwo twentythree"
	if got := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest).Markdown; got != want {
		t.Errorf("SearchSnippet(%q, %q) = %q, want %q", headline, source, got, want)
	}
}

func readsHTML(tags ...string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		var read []string
		for _, node := range collect(ReadForDisplay(snippet, DisplayLatest), func(node *Node) bool { return node.Type == "html" }) {
			read = append(read, attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value())
		}
		if !slices.Equal(read, tags) {
			t.Errorf("%q reads the HTML %q, want %q", snippet, read, tags)
		}
	}
}

func marksAsADocument(words ...string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		tree := DisplaySnippetJSON(snippet, snippetStart, snippetStop, DisplayLatest)
		if _, marked := readHTMLSnippet(t, tree); !slices.Equal(marked, words) {
			t.Errorf("%q reads as %s, which marks %q, want %q", snippet, tree, marked, words)
		}
	}
}

func inBold(word string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		text, ok := snippetTextHolding(snippet, word)
		if !ok {
			t.Fatalf("%q reads no text holding %q: %+v", snippet, word, snippetTexts(snippet))
		}
		if !slices.Contains(text.marks, "strong") {
			t.Errorf("%q reads %q with the marks %v, want bold", snippet, word, text.marks)
		}
	}
}
