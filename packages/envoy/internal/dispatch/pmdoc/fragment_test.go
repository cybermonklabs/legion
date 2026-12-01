package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

// The shapes below were the browser balancer's own, one Go test per shape its suite covered,
// when both readings of a cut snippet existed and had to agree. The browser's is gone with the
// rest of its markdown parsing, so these are now the whole record of what a cut snippet must
// come back as. They come from ts_headline with search.go's options (MaxWords=24, MinWords=12,
// MaxFragments=1) run on a real Postgres.

func balanced(t *testing.T, fragment, want string) {
	t.Helper()
	if got := BalanceCutMarkdown(fragment); got != want {
		t.Errorf("BalanceCutMarkdown(%q) = %q, want %q", fragment, got, want)
	}
}

// ts_headline on `… twenty **anchor** after the mark …` with a 24-word window starts the window
// after the opener and ends it after the closer, so only the `**` after `anchor` survives, and
// the balancer drops exactly that.
func TestASnippetCutAfterABoldSpanOpenedLosesOnlyTheDelimiterTheCutLeftOpen(t *testing.T) {
	t.Parallel()
	balanced(t, "twenty anchor** after the mark twentyone", "twenty anchor after the mark twentyone")
	balanced(t,
		"stop the deploy before the cut and report back** eleven",
		"stop the deploy before the cut and report back eleven",
	)
	// The same for single emphasis, which CommonMark also leaves literal when unmatched.
	balanced(t, "check this thing* before you report back", "check this thing before you report back")
	balanced(t, "Please check *this thing before you report", "Please check this thing before you report")
}

// A delimiter the author typed on purpose stays: one CommonMark would read as literal. `** ` is
// not at either edge of a word and cannot open emphasis, so it is text, not a cut.
func TestADelimiterCommonMarkReadsAsLiteralStays(t *testing.T) {
	t.Parallel()
	balanced(t, "Use ** for bold", "Use ** for bold")
	balanced(t, "press the ` key then", "press the ` key then")
	balanced(t, "2 * 3 is 6", "2 * 3 is 6")
	balanced(t, "snake_case and __init__", "snake_case and __init__")
}

// A tilde run pairs only with a closer its own length, as GFM's strikethrough does: remark-gfm
// reads `~~a~` as plain text, and leaving `~a~` would strike out text the author never struck.
func TestATildeRunPairsOnlyWithACloserItsOwnLength(t *testing.T) {
	t.Parallel()
	balanced(t, "keep ~~a~ here", "keep a here")
	// A run of three or more is literal text to GFM (the third marker ends the sequence), so the
	// `~~` closer is the only delimiter here, and the cut is what took its opener.
	balanced(t, "x ~~~a~~ y", "x ~~~a y")
	// Runs that do pair are the author's, at either length.
	balanced(t, "a ~~struck~~ and ~one~ here", "a ~~struck~~ and ~one~ here")
	// A cut that took the closer leaves the opener to drop, as it does for `**`.
	balanced(t, "report ~~struck text the cut", "report struck text the cut")
}

// Delimiters inside a code span are code, never counted.
func TestDelimitersInsideACodeSpanAreNeverCounted(t *testing.T) {
	t.Parallel()
	balanced(t, "`code with ** inside` and **bold**", "`code with ** inside` and **bold**")
	balanced(t, "call `f(**kwargs)` with", "call `f(**kwargs)` with")
	balanced(t, "``a ` tick`` stays", "``a ` tick`` stays")
}

// A snippet cut inside a link keeps the link's words.
func TestASnippetCutInsideALinkKeepsTheLinksWords(t *testing.T) {
	t.Parallel()
	balanced(t, "read it and [link", "read it and link")
	balanced(t, "read [the docs](https://example.com/do", "read the docs")
	balanced(t, "docs](https://example.com/docs) and then", "docs and then")
}

// A link mend keeps the balancer's one rule: no removal sets two backticks side by side, since the
// joined run would close neither code span it stood between. A mend that would take out a link's
// syntax between the closing backtick of one code span and the opening backtick of the next is no
// mend, and the text comes back as it is.
func TestACutLinkMendThatWouldJoinTwoRunsOfBackticksIsNoMend(t *testing.T) {
	t.Parallel()
	// A closed link's tail, `](y)`, between two code spans.
	balanced(t, "`x`](y)`z` w", "`x`](y)`z` w")
	// The `[` of a link whose destination the cut left open, between two code spans.
	balanced(t, "`a`[`b`](c", "`a`[`b`](c")
}

// A `[` or `]` after an odd number of backslashes is escaped, as CommonMark reads it: it is text,
// not a link's syntax, so it is no cut link, and the mend leaves it and the backslash before it.
// A mend that took it out would leave the backslash to read as text: "alpha \ and beta". Two
// backslashes are one escaped backslash, which escapes nothing, so the `[` after them is a cut
// link's, and the mend takes it out.
func TestACutLinkMendTakesNoBracketABackslashEscapes(t *testing.T) {
	t.Parallel()
	// The `[` of a link whose text the cut left open.
	balanced(t, "alpha \\[ and beta", "alpha \\[ and beta")
	// The `]` of a closed link's tail.
	balanced(t, "alpha \\](https://x.io) and beta", "alpha \\](https://x.io) and beta")
	balanced(t, "alpha \\\\[ and beta", "alpha \\\\ and beta")
}

// A fragment whose marks are balanced is left exactly as it is.
func TestABalancedFragmentIsLeftExactlyAsItIs(t *testing.T) {
	t.Parallel()
	whole := "**Bold** then `code` and [a link](https://example.com) and ~~old~~ __u__ *i* _j_"
	balanced(t, whole, whole)
	balanced(t, "", "")
}

// A fragment cut inside a code span drops the open backtick.
func TestAFragmentCutInsideACodeSpanDropsTheOpenBacktick(t *testing.T) {
	t.Parallel()
	balanced(t, "Before the cut `dispatch-deploy.y", "Before the cut dispatch-deploy.y")
}

// A leftover between two code spans stays where taking it out would join the closing backtick of
// the one and the opening backticks of the other into one run, which closes neither span. Two
// leftovers side by side are one removal to the rule, so of two between the spans the first goes
// and the second stays, which keeps the backticks apart.
func TestALeftoverStaysWhereTakingItOutWouldJoinTwoRunsOfBackticks(t *testing.T) {
	t.Parallel()
	balanced(t, "see `x`*``y`` z", "see `x`*``y`` z")
	balanced(t, "see `x`*_``y`` z", "see `x`_``y`` z")
}

// A leftover stays only to keep apart two runs of backticks that both stay. Where the run after it
// opens a code span the cut took the closer of, the balancer takes that run out too: the two
// removals stand side by side, are one removal to the rule, and join nothing, so the leftover goes
// with the run.
func TestALeftoverGoesWithTheRunOfBackticksTheCutOpened(t *testing.T) {
	t.Parallel()
	balanced(t, "see `x`**``y-z", "see `x`y-z")
	balanced(t, "see `x`*``y", "see `x`y")
	balanced(t, "`a`*`", "`a`")
	balanced(t, "see `x`*` y", "see `x` y")
}

// Outside a code span a backtick after an odd number of backslashes is escaped, as CommonMark reads
// it: it is literal, and a run that starts with one opens a code span with the backticks after it
// alone. Inside a code span a backslash is literal and escapes nothing.
func TestACutReadsABackslashBeforeABacktickAsCommonMarkDoes(t *testing.T) {
	t.Parallel()
	// The escaped backtick opens no code span, so the `**` is a leftover. The last backtick then
	// opens a span the cut took the closer of, and with no prose after it it goes too.
	balanced(t, "\\`a **b` c", "\\`a b c")
	balanced(t, "\\`a **b` c d", "\\`a b` c d")
	// Two backslashes are one escaped backslash, which escapes nothing.
	balanced(t, "\\\\`a **b` c", "\\\\`a **b` c")
	// A run that starts with an escaped backtick opens with the rest, which the next run of their
	// length closes, not the next run of the whole run's length.
	balanced(t, "\\``a **b` c", "\\``a **b` c")
	balanced(t, "\\```a`` **b``` c", "\\```a`` b c")
	// The backslash inside `a\` escapes nothing, so the code span ends at its backtick and the
	// `**` after it is a leftover.
	balanced(t, "`a\\` **b c", "`a\\` b c")
	// An escaped backtick at the fragment's end opens nothing, so it is no span the cut opened.
	balanced(t, "foo \\`bar", "foo \\`bar")
	// A run that starts with an escaped backtick and opens a span the cut took the closer of loses
	// the backticks after the escaped one, which stays.
	balanced(t, "x \\``dispatch-deploy.y", "x \\`dispatch-deploy.y")
	// Here the backtick left would close the lone backtick before it, since the backslash escapes
	// nothing inside a code span, and read the words between as code; so the run stays whole.
	balanced(t, "x ` tick then a\\`` end", "x ` tick then a\\`` end")
}

// A `*`, `_` or `~` after an odd number of backslashes is escaped, as a backtick is: it is literal
// text, and a run that starts with one is the rest of the run after it, which the flanking rules
// read with the escaped character before it. A run of one escaped character is none.
func TestACutReadsABackslashBeforeADelimiterAsCommonMarkDoes(t *testing.T) {
	t.Parallel()
	// The escaped `*` is no leftover, so the backslash still escapes it and not the backtick
	// after it: the code span stays a code span.
	balanced(t, "a\\*`b` c", "a\\*`b` c")
	// The escaped `*` stays, so the backslash after it still escapes the backtick, and no code
	// span opens there. The last backtick then opens a span the cut took the closer of, and with
	// no prose after it it goes, as it does where an escaped backtick comes first; with prose
	// after it the fragment comes back as it is.
	balanced(t, "x\\*\\`y` z", "x\\*\\`y z")
	balanced(t, "x\\*\\`y` z w", "x\\*\\`y` z w")
	// The run after the escaped `*` is one `*`, which opens the emphasis its closer closes.
	balanced(t, "\\**a* b", "\\**a* b")
	// The escaped `_` is no leftover either, so the code span after it stays a code span.
	balanced(t, "a\\_`b` c", "a\\_`b` c")
	// The run after the escaped `~` is `~~`, the rest of it, where `~~~` would be literal text: it
	// opens the strikethrough the `~~` after it closes.
	balanced(t, "\\~~~a~~ b", "\\~~~a~~ b")
	// Two backslashes are one escaped backslash, which escapes nothing, so the `*` is a leftover.
	balanced(t, "a\\\\*b c", "a\\\\b c")
}

// The balancer's removals can draw as code what the cut did not, through what the display read
// reads and the balancer does not, so where the balanced text's display read draws as code a text
// the cut's own does not, the cut comes back as it stands. Without its last backtick "```a`"
// opens a fenced code block at the text's start. In the second the literal URL holds the backticks
// after it, so the cut draws no code, and the mend of the link's tail takes the URL out, which
// leaves the double backticks opening a code span. In the third a backslash escapes the `[`, which
// is then no link's syntax, so no mend takes it (TestACutLinkMendTakesNoBracketABackslashEscapes):
// a mend that did would leave the backslash right before a backtick, which it would then escape,
// so the code span would open one backtick later and read `y-z` where the cut's reads "y-z`x ".
func TestABalancedCutThatWouldDrawNewCodeComesBackAsItWasCut(t *testing.T) {
	t.Parallel()
	for _, fragment := range []string{
		"```a`",
		"see](https://x.io/p)``CORE-1`b ``",
		"CORE-1\\[``y-z`x ``",
	} {
		balanced(t, fragment, fragment)
	}
}

// The sentinels ts_headline writes around what a search matched (search.go's markStart and
// markEnd), and CORE-1 as it marks a search for CORE-1: word by word (webMarkedCore1).
const (
	snippetStart = "\uE000"
	snippetStop  = "\uE001"
	snippetCore1 = snippetStart + "CORE" + snippetStop + snippetStart + "-1" + snippetStop
)

// snippetText is one text node of a snippet's display read: its text without the sentinels, the
// types of its marks, and the type of the node holding it.
type snippetText struct {
	text   string
	marks  []string
	parent string
}

// snippetTexts is every text node of markdown read for display, in document order.
func snippetTexts(markdown string) []snippetText {
	var texts []snippetText
	var walk func(node *Node)
	walk = func(node *Node) {
		for _, child := range node.Children {
			if child.Type != "text" {
				walk(child)
				continue
			}
			text := snippetText{
				text:   strings.NewReplacer(snippetStart, "", snippetStop, "").Replace(child.Text),
				parent: node.Type,
			}
			for _, mark := range child.Marks {
				text.marks = append(text.marks, mark.Type)
			}
			texts = append(texts, text)
		}
	}
	walk(ReadForDisplay(markdown, DisplayLatest))
	return texts
}

// snippetTextHolding is the text node of markdown's display read that holds word, and whether
// there is one.
func snippetTextHolding(markdown, word string) (snippetText, bool) {
	for _, text := range snippetTexts(markdown) {
		if strings.Contains(text.text, word) {
			return text, true
		}
	}
	return snippetText{}, false
}

// A search hit's snippet is the headline set back into the source ts_headline read and widened
// to the source's own constructs. Each headline below is exactly what ts_headline answered for
// its source with search.go's headlineOptions, measured on PostgreSQL 18.6; the
// check beside each is what the snippet must read as.
func TestASearchSnippetReadsAsTheSourceItQuotes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, source, headline, want string
		check                        func(t *testing.T, snippet string)
	}{
		{
			// ts_headline drops `Run` and the opening backtick, so CORE-1 alone read as prose.
			name:     "a code span in a short body",
			source:   "Run `CORE-1` locally please",
			headline: snippetCore1 + "` locally please",
			want:     "Run `" + snippetCore1 + "` locally please",
			check:    inCodeSpan("CORE-1"),
		},
		{
			// The window starts inside the span; the balancer alone would drop its closing tick.
			name: "a code span the window starts inside",
			source: "Before you ship the change to the staging cluster for the platform team please run " +
				"`make check --verbose --race --count one two three four five six seven eight nine ten CORE-1 locally` on a clean tree",
			headline: "count one two three four five six seven eight nine ten " + snippetCore1 + " locally` on a clean tree",
			want: "`make check --verbose --race --count one two three four five six seven eight nine ten " +
				snippetCore1 + " locally` on a clean tree",
			check: inCodeSpan("CORE-1"),
		},
		{
			name:     "a worded link cut at its text in a short body",
			source:   "See [the gyroscope](dispatch://CORE-1) now",
			headline: snippetStart + "gyroscope" + snippetStop + "](dispatch://CORE",
			want:     "See [the " + snippetStart + "gyroscope" + snippetStop + "](dispatch://CORE-1) now",
			check:    inLink("the gyroscope"),
		},
		{
			name: "a worded link cut at its text in a long body",
			source: "We spent the whole morning going over the plan for next quarter with everyone. See [the old and " +
				"very much broken spare part of the ship gyroscope alignment rig](dispatch://CORE-1) now and then " +
				"report back to the platform team before the end of the week please.",
			headline: "very much broken spare part of the ship " + snippetStart + "gyroscope" + snippetStop +
				" alignment rig](dispatch://CORE-1) now and then report back to the platform team before",
			want: "[the old and very much broken spare part of the ship " + snippetStart + "gyroscope" + snippetStop +
				" alignment rig](dispatch://CORE-1) now and then report back to the platform team before",
			check: inLink("the old and very much broken spare part of the ship gyroscope alignment rig"),
		},
		{
			name:     "a bare address cut inside the address in a short body",
			source:   "Ask dispatch://person/alice first",
			headline: "person/alice " + snippetStart + "first" + snippetStop,
			want:     "Ask dispatch://person/alice " + snippetStart + "first" + snippetStop,
			check:    readsText("dispatch://person/alice"),
		},
		{
			name: "a bare address cut inside the address in a long body",
			source: "Ask dispatch://person/alice first and then the platform team about the deploy checklist the " +
				"release notes the migration plan and the rollback steps before the window closes tonight please thanks again everyone",
			headline: "person/alice " + snippetStart + "first" + snippetStop + " and then the platform team about the " +
				"deploy checklist the release notes the migration plan and the rollback steps before the window",
			want: "dispatch://person/alice " + snippetStart + "first" + snippetStop + " and then the platform team about the " +
				"deploy checklist the release notes the migration plan and the rollback steps before the window",
			check: readsText("dispatch://person/alice"),
		},
		{
			// A short body's headline less its first word reads as the whole body again.
			name:     "the first word dropped from a short body",
			source:   "The release is blocked on CORE-99 until it lands",
			headline: "release is blocked on " + snippetStart + "CORE" + snippetStop + snippetStart + "-99" + snippetStop + " until it lands",
			want: "The release is blocked on " + snippetStart + "CORE" + snippetStop + snippetStart + "-99" + snippetStop +
				" until it lands",
			check: readsText("The release is blocked on CORE-99 until it lands"),
		},
		{
			// The window starts on an indented line: the snippet keeps the lines' indentation.
			name: "an indented code block",
			source: "Run these on the build host when the deploy finishes.\n\n    step one alpha bravo charlie\n" +
				"    step two delta echo foxtrot\n    step three golf hotel india\n    run gyroscope calibrate now\n" +
				"    step four juliet kilo lima\n    step five mike november oscar\n\nThen report back.",
			headline: "step two delta echo foxtrot\n    step three golf hotel india\n    run " + snippetStart + "gyroscope" +
				snippetStop + " calibrate now\n    step four juliet kilo lima\n    step five mike november oscar",
			want: "    step two delta echo foxtrot\n    step three golf hotel india\n    run " + snippetStart + "gyroscope" +
				snippetStop + " calibrate now\n    step four juliet kilo lima\n    step five mike november oscar",
			check: inCodeBlock("gyroscope"),
		},
		{
			// The window starts past the fence: the snippet puts the fence line back in front.
			name: "a fenced code block",
			source: "Run these on the build host when the deploy finishes.\n\n```sh\nstep one alpha bravo charlie\n" +
				"step two delta echo foxtrot\nstep three golf hotel india\nrun gyroscope calibrate now\n" +
				"step four juliet kilo lima\nstep five mike november oscar\n```\n\nThen report back.",
			headline: "step two delta echo foxtrot\nstep three golf hotel india\nrun " + snippetStart + "gyroscope" +
				snippetStop + " calibrate now\nstep four juliet kilo lima\nstep five mike november oscar",
			want: "```sh\nstep two delta echo foxtrot\nstep three golf hotel india\nrun " + snippetStart + "gyroscope" +
				snippetStop + " calibrate now\nstep four juliet kilo lima\nstep five mike november oscar",
			check: inCodeBlock("gyroscope"),
		},
		{
			// A blank line ends the block of HTML that `<details>` opens, so the fence under it
			// opens a code block that the display read draws too, and the snippet is the code
			// block's lines with the fence in front: the check that an answer draws as code only
			// what its source does (TestASearchSnippetDrawsNoCodeBlockAFenceInsideHTMLDoesNotOpen)
			// passes it. The headline is what PostgreSQL 18.7 answered for zqai.
			name: "a fenced code block in a details block, after a blank line",
			source: "<details>\n\n```\none two three four five six seven eight nine ten eleven twelve thirteen " +
				"fourteen fifteen sixteen alpha zqai beta gamma seventeen eighteen nineteen twenty twentyone " +
				"twentytwo twentythree twentyfour twentyfive twentysix\n```\n\n</details>",
			headline: "seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen alpha " + snippetStart +
				"zqai" + snippetStop + " beta gamma seventeen eighteen nineteen twenty twentyone twentytwo " +
				"twentythree twentyfour twentyfive twentysix",
			want: "```\none two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
				"sixteen alpha " + snippetStart + "zqai" + snippetStop + " beta gamma seventeen eighteen nineteen " +
				"twenty twentyone twentytwo twentythree twentyfour twentyfive twentysix",
			check: inCodeBlock("zqai"),
		},
		{
			// The window starts inside a bold run: the widened cut is still a cut, and the
			// balancer drops the closer whose opener it left out.
			name: "a long body cut in the middle of prose",
			source: "Some words open the comment before the bold part. **one two three four five six seven eight nine " +
				"ten eleven twelve thirteen fourteen fifteen sixteen the new anchor build today** and then more words " +
				"after it for the rest of the week until friday comes around again",
			headline: "eight nine ten eleven twelve thirteen fourteen fifteen sixteen the new " + snippetStart + "anchor" +
				snippetStop + " build today** and then more words after it for the rest",
			want: "eight nine ten eleven twelve thirteen fourteen fifteen sixteen the new " + snippetStart + "anchor" +
				snippetStop + " build today and then more words after it for the rest",
			check: readsNoBold,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop)
			if got != test.want {
				t.Fatalf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
			test.check(t, got)
		})
	}
}

// A headline SearchSnippet cannot find in its source is read alone, as the snippet was read
// before the source was: whole when it is shorter than the window, balanced when it is the window
// wide. ts_headline returns a short body whole (measured: `Use ** for bold and anchor here` ->
// `bold and <<anchor>> here`, 4 words), so the author's `**` is theirs; a window of 24 words
// around the match with the mark's opener left outside it loses the closer. A source holding tags
// is no different when the headline stands nowhere in it as ts_headline writes it either.
func TestASearchSnippetNotInItsSourceIsReadAlone(t *testing.T) {
	t.Parallel()
	short := "bold and ** " + snippetStart + "anchor" + snippetStop + " here"
	window := strings.Repeat("word ", 21) + "anchor** after the"
	if words := len(strings.Split(window, " ")); words != 24 {
		t.Fatalf("the window holds %d words, want 24", words)
	}
	for _, elsewhere := range []string{
		"a source the headline was not cut from",
		"a <b>source</b> the headline was <img src=x> not cut from",
	} {
		if got := SearchSnippet(short, elsewhere, snippetStart, snippetStop); got != short {
			t.Errorf("a four-word headline was balanced against %q: %q", elsewhere, got)
		}
		if got, want := SearchSnippet(window, elsewhere, snippetStart, snippetStop), strings.Replace(window, "**", "", 1); got != want {
			t.Errorf("SearchSnippet(window) against %q = %q, want %q", elsewhere, got, want)
		}
	}
	if got := SearchSnippet("", "", snippetStart, snippetStop); got != "" {
		t.Errorf("no headline became the snippet %q", got)
	}
}

// A headline read alone keeps its matches as a cut set back in its source does
// (TestASearchSnippetKeepsAMatchACutLinksDestinationHolds): where the mend of a cut link would
// drop a destination that holds the match, the headline comes back as it stands. In the first the
// destination the cut left open ends the headline; in the second a closed link's tail starts it.
func TestASearchSnippetReadAloneKeepsAMatchACutLinksDestinationHolds(t *testing.T) {
	t.Parallel()
	words := strings.Repeat("word ", 22)
	for _, headline := range []string{
		words + "see [docs](a.md#" + snippetStart + "zqai" + snippetStop,
		"docs](a.md#" + snippetStart + "zqai" + snippetStop + ") and " + words,
	} {
		if got := SearchSnippet(headline, "a source the headline was not cut from", snippetStart, snippetStop); got != headline {
			t.Errorf("SearchSnippet(%q) read alone = %q, want it as it stands", headline, got)
		}
	}
}

// A cut reads alone what its source reads in a line, so it can draw as code a text the source
// does not, and the snippet is then whole lines of the source, with the headline set back in
// them and nothing taken out: the smallest run of lines around the cut that draws no code the
// source does not (snippetLines). Each headline is a window of its source's words as ts_headline
// writes them, with the match marked.
//
// In the first four sources the run is the cut's block, the lines around the cut from one blank
// line to the next. In the first the comment that starts the line makes the line a block of HTML,
// which the code span after it is text of, and the cut alone reads that span as code. In the
// second the three backticks stand in the middle of a line, where they are text, and the cut that
// starts with them reads a fenced code block. In the third the comment holds a backtick, which is
// none to the display read: it pairs the backtick after the comment with the one before `a*` and
// draws the space between them as code, where the cut alone draws `a*`. In the fourth the cut ends
// inside a fenced code block that holds a blank line, so it draws that block's first line as a
// code block's whole text, and its block is the paragraph with the whole code block under it.
//
// In the last three the block, read alone, draws code the source does not. In the fifth the
// comment that opens a block of HTML stands two lines above the cut's paragraph, past a blank
// line, and the block of HTML runs to the line that holds `-->`, which is that paragraph: the run
// starts at the line that opens the comment, and holds neither paragraph around it. In the sixth
// such a block of HTML ends in a line that starts with three backticks, which text.CodeRanges
// reads as a fence's opening line and the next ``` as its closing one, where the display read
// opens a fenced code block at that next ``` and closes it under the cut's paragraph: the
// paragraph is code in the source and prose to the widening, no run from the source's first line
// passes before it holds the closing fence, and the run is the fenced code block. In the seventh
// nothing closes the comment that starts the source and the cut's paragraph ends it, so no run
// shorter than the whole source draws no code.
func TestASearchSnippetThatWouldDrawNewCodeIsWholeLinesOfItsSource(t *testing.T) {
	t.Parallel()
	const (
		window = "one two three four five six seven eight nine ten eleven twelve thirteen fourteen " +
			"fifteen sixteen seventeen eighteen nineteen twenty"
		rest = " and the rest of the line"
	)
	marked := func(word string) string { return snippetStart + word + snippetStop }
	between := func(lines string) string {
		return "The paragraph before it.\n\n" + lines + "\n\nThe paragraph after it."
	}
	for _, test := range []struct{ name, source, headline, want string }{
		{
			name:     "a code span in a line that is a block of HTML",
			source:   between("<!--x--> `y-z` " + window + rest),
			headline: "`" + marked("y") + "-z` " + window,
			want:     "<!--x--> `" + marked("y") + "-z` " + window + rest,
		},
		{
			name:     "three backticks in the middle of a line",
			source:   between("end ``` *CORE-1* ] " + window + rest),
			headline: "``` *" + snippetCore1 + "* ] " + window,
			want:     "end ``` *" + snippetCore1 + "* ] " + window + rest,
		},
		{
			name:     "a comment that holds a backtick before the cut",
			source:   between("x <!-- `-->` `a*` " + window + rest),
			headline: "`" + marked("a") + "*` " + window,
			want:     "x <!-- `-->` `" + marked("a") + "*` " + window + rest,
		},
		{
			name:     "a cut that ends inside a fenced code block",
			source:   between("Run " + window + " on the host:\n```sh\nmake zqai\n\nmake check\n```"),
			headline: strings.TrimPrefix(window, "one ") + " on the host:\n```sh\nmake " + marked("zqai"),
			want:     "Run " + window + " on the host:\n```sh\nmake " + marked("zqai") + "\n\nmake check\n```",
		},
		{
			name:     "a paragraph in a block of HTML that a comment opens above a blank line",
			source:   between("<!--\n\n`-->` `y-z` " + window + rest),
			headline: "`" + marked("y") + "-z` " + window,
			want:     "<!--\n\n`-->` `" + marked("y") + "-z` " + window + rest,
		},
		{
			name: "a paragraph in a fenced code block that opens above it and closes below it",
			source: between("<!-- a note\n\n```--> closes it\n\n```\n\n`y-z` " + window + rest +
				"\n\nmore of the code\n\n```"),
			headline: "`" + marked("y") + "-z` " + window,
			want:     "```\n\n`" + marked("y") + "-z` " + window + rest + "\n\nmore of the code\n\n```",
		},
		{
			name:     "a paragraph that ends a source a comment opens and nothing closes",
			source:   "<!-- a draft that nothing closes\n\n`y-z` " + window + rest,
			headline: "`" + marked("y") + "-z` " + window,
			want:     "<!-- a draft that nothing closes\n\n`" + marked("y") + "-z` " + window + rest,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop); got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
		})
	}
}

// A search snippet keeps the match marked where the cut ends inside a link's destination that
// nothing closes and that holds the match: the text-search parser reads `zqai` after `#` or a
// backtick as a word of its own, so ts_headline marks it there and ends its headline with it. A
// mend of that cut link to its words would drop the destination, and with it the matched word
// and its marks, so the hit would show no match at all; with a tag in the cut it would keep the
// tag and lose the match. Each headline is what PostgreSQL 18.7 answered for zqai with
// headlineOptions in a C.utf8 database.
func TestASearchSnippetKeepsAMatchACutLinksDestinationHolds(t *testing.T) {
	t.Parallel()
	const (
		words = "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
			"sixteen seventeen eighteen nineteen twenty twentyone twentytwo twentythree twentyfour twentyfive twentysix"
		window = "nineteen twenty twentyone twentytwo twentythree twentyfour twentyfive twentysix"
	)
	for _, test := range []struct{ name, source, headline, kept string }{
		{
			name:     "a destination with a fragment",
			source:   words + " see [docs](a.md#zqai",
			headline: window + " see [docs](a.md#" + snippetStart + "zqai" + snippetStop,
		},
		{
			name:     "a destination with a backtick",
			source:   words + " see [x](y`zqai",
			headline: window + " see [x](y`" + snippetStart + "zqai" + snippetStop,
		},
		{
			name:     "a tag beside the link",
			source:   words + " <b>see</b> [docs](a.md#zqai",
			headline: window + "  see  [docs](a.md#" + snippetStart + "zqai" + snippetStop,
			kept:     "<b>see</b>",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop)
			if !strings.Contains(got, snippetStart+"zqai"+snippetStop) {
				t.Errorf("SearchSnippet(%q, %q) = %q, which does not mark zqai", test.headline, test.source, got)
			}
			if !strings.Contains(got, test.kept) {
				t.Errorf("SearchSnippet(%q, %q) = %q, which lacks %q as written", test.headline, test.source, got, test.kept)
			}
		})
	}
}

// A search snippet draws as code only a text its source draws as code, in every branch of
// SearchSnippet, the one for a cut inside a code block included. CommonMark reads each source
// below with its fence line inside an HTML block, which runs to the next blank line (an HTML
// comment's block runs to its `-->`), so the fence opens no code block and the prose after it is
// a paragraph: the display read of the source draws no code but `b`. The snippet must not prepend
// that fence line to the lines it cuts, which would draw them as a code block. Each headline is
// what PostgreSQL 18.7 answered for zqai with headlineOptions.
func TestASearchSnippetDrawsNoCodeBlockAFenceInsideHTMLDoesNotOpen(t *testing.T) {
	t.Parallel()
	const (
		words = "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen"
		more  = "seventeen eighteen nineteen twenty twentyone twentytwo twentythree twentyfour twentyfive twentysix"
		cut   = "eight nine ten eleven twelve thirteen fourteen fifteen sixteen alpha `b` " + snippetStart + "zqai" +
			snippetStop + " beta gamma " + more
	)
	for _, test := range []struct{ name, source, headline string }{
		{
			name:     "a fence line in an HTML comment's block",
			source:   "<!-- note\n```\n-->\n\n" + words + " alpha `b` zqai beta gamma " + more,
			headline: cut,
		},
		{
			name:     "a fence line in an HTML block that a blank line ends",
			source:   "<div>\n```\n\n" + words + " alpha `b` zqai beta gamma " + more,
			headline: cut,
		},
		{
			name:   "a fenced block in a details block with no blank line",
			source: "<details>\n```\n" + words + " alpha zqai beta gamma " + more + "\n```\n</details>",
			headline: "seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen alpha " + snippetStart +
				"zqai" + snippetStop + " beta gamma " + more,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop)
			if !strings.Contains(got, snippetStart+"zqai"+snippetStop) {
				t.Errorf("SearchSnippet(%q, %q) = %q, which does not mark zqai", test.headline, test.source, got)
			}
			held := codeTextsDrawn(test.source)
			for _, code := range codeTextsDrawn(got) {
				if !slices.ContainsFunc(held, func(source string) bool { return strings.Contains(source, code) }) {
					t.Errorf("SearchSnippet(%q, %q) = %q, which draws %q as code where its source draws only %q",
						test.headline, test.source, got, code, held)
				}
			}
		})
	}
}

// codeTextsDrawn is each text the display read of markdown draws as code, without the sentinels:
// each text of a code block, and each text an inline code mark marks.
func codeTextsDrawn(markdown string) []string {
	var codes []string
	for _, text := range snippetTexts(markdown) {
		if text.parent == "code_block" || slices.Contains(text.marks, "inlineCode") {
			codes = append(codes, text.text)
		}
	}
	return codes
}

// inCodeSpan checks that word reads as code text in an inline code mark, and is no link.
func inCodeSpan(word string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		text, ok := snippetTextHolding(snippet, word)
		if !ok {
			t.Fatalf("%q reads no text holding %q: %+v", snippet, word, snippetTexts(snippet))
		}
		if !slices.Contains(text.marks, "inlineCode") || slices.Contains(text.marks, "link") {
			t.Errorf("%q reads %q with the marks %v, want code and no link", snippet, word, text.marks)
		}
	}
}

// inLink checks that words read whole as the text of a link.
func inLink(words string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		var linked strings.Builder
		for _, text := range snippetTexts(snippet) {
			if slices.Contains(text.marks, "link") {
				linked.WriteString(text.text)
			}
		}
		if linked.String() != words {
			t.Errorf("%q reads the link text %q, want %q", snippet, linked.String(), words)
		}
	}
}

// readsText checks that the snippet's text, read for display, holds words whole.
func readsText(words string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		var read strings.Builder
		for _, text := range snippetTexts(snippet) {
			read.WriteString(text.text)
		}
		if !strings.Contains(read.String(), words) {
			t.Errorf("%q reads as %q, which does not hold %q", snippet, read.String(), words)
		}
	}
}

// inCodeBlock checks that word reads inside a code block.
func inCodeBlock(word string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		text, ok := snippetTextHolding(snippet, word)
		if !ok {
			t.Fatalf("%q reads no text holding %q: %+v", snippet, word, snippetTexts(snippet))
		}
		if text.parent != "code_block" {
			t.Errorf("%q reads %q in a %s, want a code block", snippet, word, text.parent)
		}
	}
}

// readsNoBold checks that no text of the snippet is bold and none holds a `**` left over.
func readsNoBold(t *testing.T, snippet string) {
	t.Helper()
	for _, text := range snippetTexts(snippet) {
		if slices.Contains(text.marks, "strong") || strings.Contains(text.text, "**") {
			t.Errorf("%q reads %q with the marks %v, want no bold", snippet, text.text, text.marks)
		}
	}
}
