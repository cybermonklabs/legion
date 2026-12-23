package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func balanced(t *testing.T, fragment, want string) {
	t.Helper()
	got, kept := balanceCutMarkdown(fragment)
	if got != want {
		t.Errorf("balanceCutMarkdown(%q) = %q, want %q", fragment, got, want)
	}
	written, read := 0, 0
	for _, piece := range kept {
		stop := piece.at + piece.to - piece.from
		if piece.from != written || piece.to > len(got) || piece.at < read || stop > len(fragment) ||
			got[piece.from:piece.to] != fragment[piece.at:stop] {
			t.Fatalf("balanceCutMarkdown(%q) = %q keeps the pieces %+v, which are not the bytes it kept", fragment, got, kept)
		}
		written, read = piece.to, stop
	}
	if written != len(got) {
		t.Errorf("balanceCutMarkdown(%q) = %q keeps the pieces %+v, which leave out its bytes from %d on", fragment, got, kept, written)
	}
}

func TestASnippetCutAfterABoldSpanOpenedLosesOnlyTheDelimiterTheCutLeftOpen(t *testing.T) {
	t.Parallel()
	balanced(t, "twenty anchor** after the mark twentyone", "twenty anchor after the mark twentyone")
	balanced(t,
		"stop the deploy before the cut and report back** eleven",
		"stop the deploy before the cut and report back eleven",
	)
	balanced(t, "check this thing* before you report back", "check this thing before you report back")
	balanced(t, "Please check *this thing before you report", "Please check this thing before you report")
}

func TestADelimiterCommonMarkReadsAsLiteralStays(t *testing.T) {
	t.Parallel()
	balanced(t, "Use ** for bold", "Use ** for bold")
	balanced(t, "press the ` key then", "press the ` key then")
	balanced(t, "2 * 3 is 6", "2 * 3 is 6")
	balanced(t, "snake_case and __init__", "snake_case and __init__")
}

func TestATildeRunPairsOnlyWithACloserItsOwnLength(t *testing.T) {
	t.Parallel()
	balanced(t, "keep ~~a~ here", "keep a here")
	balanced(t, "x ~~~a~~ y", "x ~~~a y")
	balanced(t, "a ~~struck~~ and ~one~ here", "a ~~struck~~ and ~one~ here")
	balanced(t, "report ~~struck text the cut", "report struck text the cut")
}

func TestDelimitersInsideACodeSpanAreNeverCounted(t *testing.T) {
	t.Parallel()
	balanced(t, "`code with ** inside` and **bold**", "`code with ** inside` and **bold**")
	balanced(t, "call `f(**kwargs)` with", "call `f(**kwargs)` with")
	balanced(t, "``a ` tick`` stays", "``a ` tick`` stays")
}

func TestASnippetCutInsideALinkKeepsTheLinksWords(t *testing.T) {
	t.Parallel()
	balanced(t, "read it and [link", "read it and link")
	balanced(t, "read [the docs](https://example.com/do", "read the docs")
	balanced(t, "docs](https://example.com/docs) and then", "docs and then")
}

func TestACutLinkMendThatWouldJoinTwoRunsOfBackticksIsNoMend(t *testing.T) {
	t.Parallel()
	balanced(t, "`x`](y)`z` w", "`x`](y)`z` w")
	balanced(t, "`a`[`b`](c", "`a`[`b`](c")
}

func TestACutLinkMendTakesNoBracketABackslashEscapes(t *testing.T) {
	t.Parallel()
	balanced(t, "alpha \\[ and beta", "alpha \\[ and beta")
	balanced(t, "alpha \\](https://x.io) and beta", "alpha \\](https://x.io) and beta")
	balanced(t, "alpha \\\\[ and beta", "alpha \\\\ and beta")
}

func TestABalancedFragmentIsLeftExactlyAsItIs(t *testing.T) {
	t.Parallel()
	whole := "**Bold** then `code` and [a link](https://example.com) and ~~old~~ __u__ *i* _j_"
	balanced(t, whole, whole)
	balanced(t, "", "")
}

func TestAFragmentCutInsideACodeSpanDropsTheOpenBacktick(t *testing.T) {
	t.Parallel()
	balanced(t, "Before the cut `dispatch-deploy.y", "Before the cut dispatch-deploy.y")
}

func TestALeftoverStaysWhereTakingItOutWouldJoinTwoRunsOfBackticks(t *testing.T) {
	t.Parallel()
	balanced(t, "see `x`*``y`` z", "see `x`*``y`` z")
	balanced(t, "see `x`*_``y`` z", "see `x`_``y`` z")
}

func TestALeftoverGoesWithTheRunOfBackticksTheCutOpened(t *testing.T) {
	t.Parallel()
	balanced(t, "see `x`**``y-z", "see `x`y-z")
	balanced(t, "see `x`*``y", "see `x`y")
	balanced(t, "`a`*`", "`a`")
	balanced(t, "see `x`*` y", "see `x` y")
}

func TestACutReadsABackslashBeforeABacktickAsCommonMarkDoes(t *testing.T) {
	t.Parallel()
	balanced(t, "\\`a **b` c", "\\`a b c")
	balanced(t, "\\`a **b` c d", "\\`a b` c d")
	balanced(t, "\\\\`a **b` c", "\\\\`a **b` c")
	balanced(t, "\\``a **b` c", "\\``a **b` c")
	balanced(t, "\\```a`` **b``` c", "\\```a`` b c")
	balanced(t, "`a\\` **b c", "`a\\` b c")
	balanced(t, "foo \\`bar", "foo \\`bar")
	balanced(t, "x \\``dispatch-deploy.y", "x \\`dispatch-deploy.y")
	balanced(t, "x ` tick then a\\`` end", "x ` tick then a\\`` end")
}

func TestACutReadsABackslashBeforeADelimiterAsCommonMarkDoes(t *testing.T) {
	t.Parallel()
	balanced(t, "a\\*`b` c", "a\\*`b` c")
	balanced(t, "x\\*\\`y` z", "x\\*\\`y z")
	balanced(t, "x\\*\\`y` z w", "x\\*\\`y` z w")
	balanced(t, "\\**a* b", "\\**a* b")
	balanced(t, "a\\_`b` c", "a\\_`b` c")
	balanced(t, "\\~~~a~~ b", "\\~~~a~~ b")
	balanced(t, "a\\\\*b c", "a\\\\b c")
}

const (
	snippetStart = "\uE000"
	snippetStop  = "\uE001"
	snippetCore1 = snippetStart + "CORE" + snippetStop + snippetStart + "-1" + snippetStop
)

const short = " w1 w2 w3 w4 w5 w6 w7 w8 w9 w10 w11 w12 w13 w14 w15 w16 w17 w18 w19 w20 w21 w22 w23 w24 w25"

type snippetText struct {
	text   string
	marks  []string
	parent string
}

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

func snippetTextHolding(markdown, word string) (snippetText, bool) {
	for _, text := range snippetTexts(markdown) {
		if strings.Contains(text.text, word) {
			return text, true
		}
	}
	return snippetText{}, false
}

func TestASearchSnippetReadsAsTheSourceItQuotes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, source, headline, want string
		check                        func(t *testing.T, snippet string)
	}{
		{
			name:     "a code span in a short body",
			source:   "Run `CORE-1` locally please",
			headline: snippetCore1 + "` locally please",
			want:     "Run `" + snippetCore1 + "` locally please",
			check:    inCodeSpan("CORE-1"),
		},
		{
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
			name:     "the first word dropped from a short body",
			source:   "The release is blocked on CORE-99 until it lands",
			headline: "release is blocked on " + snippetStart + "CORE" + snippetStop + snippetStart + "-99" + snippetStop + " until it lands",
			want: "The release is blocked on " + snippetStart + "CORE" + snippetStop + snippetStart + "-99" + snippetStop +
				" until it lands",
			check: readsText("The release is blocked on CORE-99 until it lands"),
		},
		{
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
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown
			if got != test.want {
				t.Fatalf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
			test.check(t, got)
		})
	}
}

func TestASearchSnippetReadsAHitInTheModeItsTextIsShownIn(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	const twenty = " one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
		"sixteen seventeen eighteen nineteen twenty"
	inComment := "Notes below.\n\n<!-- legion: " + marked + twenty
	for _, test := range []struct {
		name, source, headline string
		document, body         string
		check                  func(*testing.T, string)
	}{
		{
			name:     "an indented code block after an HTML comment a body drops",
			source:   "Before" + words.String() + "\n\n> a\n<!-- comment -->\n    code1\n    last zqai" + words.String() + "\n\nAfter.",
			headline: "a\n \n    code1\n    last " + marked + words.String(),
			document: "a\n<!-- comment -->\n    code1\n    last " + marked + words.String(),
			body:     "> a\n<!-- comment -->\n    code1\n    last " + marked + words.String(),
			check:    readsAsABody("a"+"code1 last zqai"+words.String(), []string{"zqai"}),
		},
		{
			name:     "a match inside an HTML comment nothing closes",
			source:   "Notes below.\n\n<!-- legion: zqai" + twenty + " twentyone twentytwo",
			headline: inComment,
			document: inComment,
			body:     inComment,
			check:    readsAsABody("Notes below.", nil),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.document {
				t.Errorf("SearchSnippet(%q, %q) of a document = %q, want %q", test.headline, test.source, got, test.document)
			}
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayBody).Markdown
			if got != test.body {
				t.Fatalf("SearchSnippet(%q, %q) of a body = %q, want %q", test.headline, test.source, got, test.body)
			}
			test.check(t, got)
		})
	}
}

func TestASearchSnippetsTreeMarksEachMatchItsHitsTreeMarks(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	source := "Before" + words.String() + "\n\nTo <!--zqai <b>bold</b>" + words.String() + " and more words here\n\nAfter."
	headline := marked + "  bold"
	if got, want := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest).Markdown, "<!--"+marked+" <b>bold</b>"; got != want {
		t.Errorf("SearchSnippet(%q, %q) of a document = %q, want %q", headline, source, got, want)
	}
	got := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayBody).Markdown
	tree := DisplaySnippetJSON(got, snippetStart, snippetStop, DisplayBody)
	if _, highlighted := readHTMLSnippet(t, tree); !slices.Equal(highlighted, []string{"zqai"}) {
		t.Errorf("SearchSnippet(%q, %q) of a body = %q, whose tree %s marks %q, want zqai", headline, source, got, tree, highlighted)
	}
	if want := "To <!--" + marked + " <b>bold</b>" + words.String() + " and more words here"; got != want {
		t.Errorf("SearchSnippet(%q, %q) of a body = %q, want %q", headline, source, got, want)
	}
}

// The run of blocks an answer falls back to marks each match the whole hit's tree marks too. A
// display read that refuses one of a text's blocks reads each top-level block on its own
// (displayBlockByBlock): below, a table one of whose rows is wider than its header. So the whole
// hit reads `![zqai][r]` without its definition, as text that marks zqai. The cut, from the
// definition `[r]: /p.png` on, reads an image whose alt text is zqai, which marks nothing, and so
// does the run of blocks that holds the cut, which holds no refused block and is read whole: the
// snippet is the whole source, whose tree marks zqai.
func TestASearchSnippetsRunMarksEachMatchItsHitsTreeMarks(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	source := "Before" + short + "\n\n[r]: /p.png\n\n![zqai][r]" + short + "\n\n| H |\n| - |\n| a | EXTRA |"
	headline := "r]: /p.png\n\n![" + marked + "][r]" + short[:strings.Index(short, " w21")]
	got := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest).Markdown
	if want := strings.Replace(source, "![zqai]", "!["+marked+"]", 1); got != want {
		t.Errorf("SearchSnippet(%q, %q) = %q, want %q", headline, source, got, want)
	}
	tree := DisplaySnippetJSON(got, snippetStart, snippetStop, DisplayLatest)
	if _, highlighted := readHTMLSnippet(t, tree); !slices.Equal(highlighted, []string{"zqai"}) {
		t.Errorf("SearchSnippet(%q, %q) = %q, whose tree %s marks %q, want zqai", headline, source, got, tree, highlighted)
	}
}

func TestASearchSnippetOfABodyCommentIsItsParagraphAndALinksTailIsItsWords(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	source := "Before" + short + "\n\nTo <!--zqai--!><b>bold</b>x" + short + " and more words here\n\nAfter."
	headline := marked + "--!> bold"
	got := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayBody).Markdown
	if want := "To <!--" + marked + "--!><b>bold</b>x" + short + " and more words here"; got != want {
		t.Errorf("SearchSnippet(%q, %q) of a body = %q, want %q", headline, source, got, want)
	}
	tree := DisplaySnippetJSON(got, snippetStart, snippetStop, DisplayBody)
	if _, highlighted := readHTMLSnippet(t, tree); !slices.Equal(highlighted, []string{"zqai"}) {
		t.Errorf("SearchSnippet(%q, %q) of a body = %q, whose tree %s marks %q, want zqai alone",
			headline, source, got, tree, highlighted)
	}

	window := short[:strings.Index(short, " w24")]
	source = "Before" + short + "\n\nSee [aa [bb] cccc](x.md)zqai" + short + "\n\nAfter."
	headline = marked + window
	if got, want := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest).Markdown, "cccc"+marked+window; got != want {
		t.Errorf("SearchSnippet(%q, %q) of a document = %q, want %q", headline, source, got, want)
	}
}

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
		if got := SearchSnippet(short, elsewhere, snippetStart, snippetStop, DisplayLatest).Markdown; got != short {
			t.Errorf("a four-word headline was balanced against %q: %q", elsewhere, got)
		}
		if got, want := SearchSnippet(window, elsewhere, snippetStart, snippetStop, DisplayLatest).Markdown, strings.Replace(window, "**", "", 1); got != want {
			t.Errorf("SearchSnippet(window) against %q = %q, want %q", elsewhere, got, want)
		}
	}
	if got := SearchSnippet("", "", snippetStart, snippetStop, DisplayLatest).Markdown; got != "" {
		t.Errorf("no headline became the snippet %q", got)
	}
}

func TestASearchSnippetReadAloneKeepsAMatchACutLinksDestinationHolds(t *testing.T) {
	t.Parallel()
	words := strings.Repeat("word ", 22)
	for _, headline := range []string{
		words + "see [docs](a.md#" + snippetStart + "zqai" + snippetStop,
		"docs](a.md#" + snippetStart + "zqai" + snippetStop + ") and " + words,
	} {
		if got := SearchSnippet(headline, "a source the headline was not cut from", snippetStart, snippetStop, DisplayLatest).Markdown; got != headline {
			t.Errorf("SearchSnippet(%q) read alone = %q, want it as it stands", headline, got)
		}
	}
}

func TestASearchSnippetReadAloneMarksEachMatchItsHeadlinesTreeMarks(t *testing.T) {
	t.Parallel()
	headline := "*<!--" + snippetStart + "zqai" + snippetStop + " <b>bold</b>" + short
	got := SearchSnippet(headline, "a source the headline was not cut from", snippetStart, snippetStop, DisplayBody).Markdown
	if got != headline {
		t.Errorf("SearchSnippet(%q) read alone in a body = %q, want it as it stands", headline, got)
	}
	tree := DisplaySnippetJSON(got, snippetStart, snippetStop, DisplayBody)
	if _, highlighted := readHTMLSnippet(t, tree); !slices.Equal(highlighted, []string{"zqai"}) {
		t.Errorf("SearchSnippet(%q) read alone in a body = %q, whose tree %s marks %q, want zqai", headline, got, tree, highlighted)
	}
}

func TestASearchSnippetThatWouldDrawCodeWhereItsSourceDrawsNoneIsTheRunOfBlocksThatHoldsTheCut(t *testing.T) {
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
			name:     "a paragraph in a block of HTML that a comment opens above a blank line",
			source:   between("<!--\n\n`-->` `y-z` " + window + rest),
			headline: "`" + marked("y") + "-z` " + window,
			want:     "<!--\n\n`-->` `" + marked("y") + "-z` " + window + rest,
		},
		{
			name:     "a paragraph that ends a source a comment opens and nothing closes",
			source:   "<!-- a draft that nothing closes\n\n`y-z` " + window + rest,
			headline: "`" + marked("y") + "-z` " + window,
			want:     "<!-- a draft that nothing closes\n\n`" + marked("y") + "-z` " + window + rest,
		},
		{
			name:     "a cut from a line that is a block of HTML into the paragraph after it",
			source:   between("<!--x--> `y-z` one two three four five six\n\nseven eight nine ten eleven twelve" + rest),
			headline: "`" + marked("y") + "-z` one two three four five six\n\nseven eight nine ten eleven twelve",
			want:     "<!--x--> `" + marked("y") + "-z` one two three four five six\n\nseven eight nine ten eleven twelve" + rest,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
		})
	}
}

func TestASearchSnippetWhoseBalancingWouldDrawCodeIsTheRunOfBlocksThatHoldsTheCut(t *testing.T) {
	t.Parallel()
	const window = "one two three four five six seven eight nine ten eleven twelve thirteen fourteen " +
		"fifteen sixteen seventeen eighteen nineteen twenty"
	between := func(lines string) string {
		return "The paragraph before it.\n\n" + lines + "\n\nThe paragraph after it."
	}
	marked := snippetStart + "one" + snippetStop + strings.TrimPrefix(window, "one")
	for _, test := range []struct{ name, source, headline, want string }{
		{
			name:     "a cut that ends in a fence its last backtick keeps from opening",
			source:   between("Some words before the cut " + window + "\n```a`"),
			headline: marked + "\n```a`",
			want:     "Some words before the cut " + marked + "\n```a`",
		},
		{
			name:     "a cut that starts in the tail of a link whose address holds backticks",
			source:   between("Some words before it see](https://x.io/p)``CORE-1`b `` " + window),
			headline: "see](https://x.io/p)``" + snippetCore1 + "`b `` " + window,
			want:     "Some words before it see](https://x.io/p)``" + snippetCore1 + "`b `` " + window,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
		})
	}
}

func TestASearchSnippetDrawsAsCodeOnlyTheBytesItsSourceDrawsAsCode(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	for _, test := range []struct{ name, source, headline, want string }{
		{
			name:     "a code span in a table cell that escapes a pipe",
			source:   "Before" + words.String() + "\n\n| col |\n| --- |\n| `a\\|b` zqai" + words.String() + " |\n\nAfter.",
			headline: "`a\\|b` " + marked + words.String(),
			want:     "| col |\n| --- |\n| `a\\|b` " + marked + words.String() + " |",
		},
		{
			name:     "a code span over two lines of a list item",
			source:   "Before" + words.String() + "\n\n- `first\n  second` zqai" + words.String() + "\n\nAfter.",
			headline: "`first\n  second` " + marked + words.String(),
			want:     "- `first\n  second` " + marked + words.String(),
		},
		{
			name:     "the opening line of a fenced block in a list item",
			source:   "Before" + words.String() + "\n\n10. a\n\n    ```python zqai" + words.String() + "\n    body\n    ```\n\nAfter.",
			headline: "python " + marked + words.String(),
			want:     "10. a\n\n    ```python " + marked + words.String() + "\n    body\n    ```",
		},
		{
			name: "a table that a fenced block under a block of HTML holds",
			source: "<!-- a note\n\n```--> closes it\n\n```\n\n| col |\n| --- |\n| `a\\|b` zqai" + words.String() +
				" |\n\n```",
			headline: "| col |\n| --- |\n| `a\\|b` " + marked + words.String() + " |",
			want:     "```\n\n| col |\n| --- |\n| `a\\|b` " + marked + words.String() + " |\n\n```",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
		})
	}
}

func TestASearchSnippetsRunOfBlocksEndsItsLinesAsTheDisplayReadDoes(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	for _, test := range []struct{ name, source, headline, want string }{
		{
			name:     "CR LF line endings",
			source:   "Before.\r\n\r\n<!--x--> `y-z` zqai" + words.String() + " rest\r\n\r\nAfter.",
			headline: "`y-z` " + marked + words.String(),
			want:     "<!--x--> `y-z` " + marked + words.String() + " rest",
		},
		{
			name:     "lone carriage returns",
			source:   "Before" + words.String() + "\r\r<details>\r`y-z` zqai" + words.String() + "\r</details>\r\rAfter.",
			headline: "`y-z` " + marked + words.String(),
			want:     "<details>\r`y-z` " + marked + words.String() + "\r</details>",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
		})
	}
}

func TestASearchSnippetInACodeBlockEndsItsLinesAsTheDisplayReadDoes(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	for _, test := range []struct{ name, source, headline, want string }{
		{
			name:     "an indented fence a lone carriage return opens",
			source:   "Before" + words.String() + "\n\n  ```\rfirst\nmiddle\n  last zqai" + words.String() + "\n  ```\n\nAfter.",
			headline: "last " + marked + words.String(),
			want:     "  ```\r  last " + marked + words.String(),
		},
		{
			name:     "CR LF line endings",
			source:   "Before" + words.String() + "\r\n\r\n```\r\nfirst\r\nlast zqai" + words.String() + " rest\r\n```\r\n\r\nAfter.",
			headline: "last " + marked + words.String(),
			want:     "```\r\nlast " + marked + words.String() + " rest",
		},
		{
			name:     "a lone carriage return before the match's line in a body of line feeds",
			source:   "Before" + words.String() + "\n\n```\nfirst\rlast zqai" + words.String() + "\n```\n\nAfter.",
			headline: "last " + marked + words.String(),
			want:     "```\nlast " + marked + words.String(),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
		})
	}
}

func TestASearchSnippetPutsInFrontOnlyAFenceLineTheDisplayReadOpens(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	around := func(block string) string { return "Before" + words.String() + "\n\n" + block + "\n\nAfter." }
	plain, headline := "last zqai"+words.String(), "last "+marked+words.String()
	for _, test := range []struct{ name, source, want string }{
		{
			name:   "an indented block whose first line holds a fence",
			source: around("    ```\n    middle\n    " + plain),
			want:   "    " + headline,
		},
		{
			name:   "an indented block whose first line holds a fence, a lone carriage return before the match's line",
			source: around("    ```\n    middle\r    " + plain),
			want:   "    " + headline,
		},
		{
			name:   "an indented block in a quote whose first line holds a fence",
			source: around(">\t   ~~~\n>\t      middle\r>\t      " + plain + "\n>\t~~~"),
			want:   ">\t      " + headline,
		},
		{
			name:   "a fenced block in a list item's continuation lines, indented two columns",
			source: around("- step\n\n  ```go\n  first\n  " + plain + "\n  ```"),
			want:   "  ```go\n  " + headline,
		},
		{
			name:   "a fenced block in an ordered list item's continuation lines, indented four columns",
			source: around("1. step\n\n    ```go\n    first\n    " + plain + "\n    ```"),
			want:   "1. step\n\n    ```go\n    first\n    " + headline + "\n    ```",
		},
		{
			name:   "a fenced block in a nested list item's continuation lines, indented four columns",
			source: around("- a\n  - b\n\n    ```go\n    first\n    " + plain + "\n    ```"),
			want:   "- a\n  - b\n\n    ```go\n    first\n    " + headline + "\n    ```",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, ok := codeBlockHolding(text.CodeRanges(test.source), strings.Index(test.source, plain)); !ok {
				t.Fatalf("text.CodeRanges reads the match of %q in no code block", test.source)
			}
			got := SearchSnippet(headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown
			if got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", headline, test.source, got, test.want)
			}
			held := codeTextsDrawn(test.source)
			for _, code := range codeTextsDrawn(got) {
				if !slices.ContainsFunc(held, func(source string) bool { return strings.Contains(source, code) }) {
					t.Errorf("SearchSnippet(%q, %q) = %q, which draws %q as code where its source draws only %q",
						headline, test.source, got, code, held)
				}
			}
		})
	}
}

func TestACheckOfASnippetFailsACodeTextItJoinsAcrossCodeItsSourceDraws(t *testing.T) {
	t.Parallel()
	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	around := func(block string) string { return "Before" + words.String() + "\n\n" + block + "\n\nAfter." }
	plain, headline := "last zqai"+words.String(), "last "+marked+words.String()
	for _, test := range []struct{ name, source, opener string }{
		{"lines ending in line feeds", around("    ```\n    middle\n    " + plain), "    ```\n"},
		{"a lone carriage return before the match's line", around("    ```\n    middle\r    " + plain), "    ```\n"},
		{"a quote", around(">\t   ~~~\n>\t      middle\r>\t      " + plain + "\n>\t~~~"), ">\t   ~~~\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			at := strings.Index(test.source, plain)
			end := at + len(plain)
			from, to := snippetLineStart(test.source, at), snippetLineEnd(test.source, end)
			setBack := headlineSetBack{headline: headline, start: snippetStart, stop: snippetStop, at: at, end: end}
			held := readDisplayPlaces(test.source[:at]+headline+test.source[end:], DisplayLatest, snippetStart, snippetStop).
				in(setBack.pieces(nil, 0, 0, len(test.source)))
			cut := test.source[from:at] + headline + test.source[end:to]
			joined := test.opener + cut
			pieces := setBack.pieces(appendPiece(nil, 0, len(test.opener), strings.Index(test.source, test.opener)), len(test.opener), from, to)
			if !held.drawsOutside(readDisplayPlaces(joined, DisplayLatest, snippetStart, snippetStop), pieces, nil) {
				t.Errorf("the check passes %q, which draws %q as code where its source %q draws %q",
					joined, codeTextsDrawn(joined), test.source, codeTextsDrawn(test.source))
			}
			if held.drawsOutside(readDisplayPlaces(cut, DisplayLatest, snippetStart, snippetStop), setBack.pieces(nil, 0, from, to), nil) {
				t.Errorf("the check fails %q, which draws %q as code where its source %q draws %q",
					cut, codeTextsDrawn(cut), test.source, codeTextsDrawn(test.source))
			}
		})
	}
}

func TestASearchSnippetDrawsCodeOnlyWhereItsSourceDrawsCode(t *testing.T) {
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
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	for _, test := range []struct{ name, source, headline, want string }{
		{
			name:     "a fence line in a details block, with the same words in a code span after it",
			source:   "<details>\n```\nzqai one\n```\n</details>\n\nprose `zqai one two`" + words.String(),
			headline: marked("zqai") + " one",
			want:     marked("zqai") + " one",
		},
		{
			name:     "a code span in a line that is a block of HTML, and the same code in a later paragraph",
			source:   between("<!--x--> `y-z` "+window+rest) + "\n\nLater we run `y-z` again.",
			headline: "`" + marked("y") + "-z` " + window,
			want:     "<!--x--> `" + marked("y") + "-z` " + window + rest,
		},
		{
			name:     "a cut that ends inside a fenced code block",
			source:   between("Run " + window + " on the host:\n```sh\nmake zqai\n\nmake check\n```"),
			headline: strings.TrimPrefix(window, "one ") + " on the host:\n```sh\nmake " + marked("zqai"),
			want:     strings.TrimPrefix(window, "one ") + " on the host:\n```sh\nmake " + marked("zqai"),
		},
		{
			name: "a paragraph in a fenced code block that opens above it and closes below it",
			source: between("<!-- a note\n\n```--> closes it\n\n```\n\n`y-z` " + window + rest +
				"\n\nmore of the code\n\n```"),
			headline: "`" + marked("y") + "-z` " + window,
			want:     "`" + marked("y") + "-z` " + window,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown; got != test.want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", test.headline, test.source, got, test.want)
			}
		})
	}
}

func TestASearchSnippetReadsAHitThreeTimesAtMost(t *testing.T) {
	t.Parallel()
	const (
		window = "one two three four five six seven eight nine ten eleven twelve thirteen fourteen " +
			"fifteen sixteen seventeen eighteen nineteen twenty"
		rest = " and the rest of the line"
	)
	marked := func(word string) string { return snippetStart + word + snippetStop }
	code := "`" + marked("y") + "-z` " + window
	type hit struct {
		name, source, headline string
		mode                   DisplayMode
		reads                  int
	}
	hits := []hit{
		{"an answer that draws no code", "Some words " + window + rest, marked("one") + strings.TrimPrefix(window, "one"), DisplayLatest, 1},
		{"an answer whose code its source draws there", "Some words `y-z` " + window + rest, code, DisplayLatest, 2},
		{"an answer the run of its blocks stands for", "Before.\n\n<!--x--> `y-z` " + window + rest + "\n\nAfter.", code, DisplayLatest, 3},
		{"an answer whose run is the whole source", "<!--\n\n`y-z` " + window + rest, code, DisplayLatest, 2},
		{"a headline read alone whose balanced text draws code", "a source the headline was not cut from", "word word word " + window + "\n```a`", DisplayLatest, 2},
		{
			"a cut below the first line of a fenced block in a list item, whose run stands for it",
			"Some words " + window + rest + "\n\n1. step\n\n    ```go\n    first\n    last zqai " + window + "\n    ```",
			"last " + marked("zqai") + " " + window, DisplayLatest, 3,
		},
		{
			"a body's answer whose tree marks fewer matches than the hit's, whose run stands for it",
			"Before" + strings.Repeat(" w", 25) + "\n\nTo <!--zqai <b>bold</b>" + strings.Repeat(" w", 25) + rest + "\n\nAfter.",
			marked("zqai") + "  bold", DisplayBody, 3,
		},
	}
	for _, row := range searchSnippetCostRows() {
		headline, source := row.build(searchSnippetWindow)
		hits = append(hits, hit{row.name, source, headline, DisplayLatest, row.reads})
	}
	for _, test := range hits {
		t.Run(test.name, func(t *testing.T) {
			reads := 0
			got := searchSnippet(test.headline, test.source, snippetStart, snippetStop, func(markdown string) displayPlaces {
				reads++
				return readDisplayPlaces(markdown, test.mode, snippetStart, snippetStop)
			})
			if want := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, test.mode).Markdown; got.Markdown != want {
				t.Fatalf("searchSnippet answered %q where SearchSnippet answers %q", got.Markdown, want)
			}
			requireSearchCutPieces(t, got, test.source)
			if reads != test.reads {
				t.Errorf("SearchSnippet(%q, %q) read %d texts, want %d", test.headline, test.source, reads, test.reads)
			}
		})
	}
}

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
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown
			if !strings.Contains(got, snippetStart+"zqai"+snippetStop) {
				t.Errorf("SearchSnippet(%q, %q) = %q, which does not mark zqai", test.headline, test.source, got)
			}
			if !strings.Contains(got, test.kept) {
				t.Errorf("SearchSnippet(%q, %q) = %q, which lacks %q as written", test.headline, test.source, got, test.kept)
			}
		})
	}
}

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
			got := SearchSnippet(test.headline, test.source, snippetStart, snippetStop, DisplayLatest).Markdown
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

func codeTextsDrawn(markdown string) []string {
	var codes []string
	for _, text := range snippetTexts(markdown) {
		if text.parent == "code_block" || slices.Contains(text.marks, "inlineCode") {
			codes = append(codes, text.text)
		}
	}
	return codes
}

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

func readsAsABody(text string, highlighted []string) func(*testing.T, string) {
	return func(t *testing.T, snippet string) {
		t.Helper()
		tree := DisplaySnippetJSON(snippet, snippetStart, snippetStop, DisplayBody)
		if tree == nil {
			t.Fatalf("%q read as a body's snippet into no tree", snippet)
		}
		if read := string(tree); strings.Contains(read, snippetStart) || strings.Contains(read, snippetStop) ||
			strings.Contains(read, `"type":"html"`) {
			t.Errorf("%q read as a body's snippet kept a sentinel or an html node: %s", snippet, tree)
		}
		if read, marked := readHTMLSnippet(t, tree); read != text || !slices.Equal(marked, highlighted) {
			t.Errorf("%q read as a body's snippet reads %q marking %q, want %q marking %q: %s",
				snippet, read, marked, text, highlighted, tree)
		}
	}
}

func readsNoBold(t *testing.T, snippet string) {
	t.Helper()
	for _, text := range snippetTexts(snippet) {
		if slices.Contains(text.marks, "strong") || strings.Contains(text.text, "**") {
			t.Errorf("%q reads %q with the marks %v, want no bold", snippet, text.text, text.marks)
		}
	}
}

func TestDisplayPlacesCountTheByteOrderMark(t *testing.T) {
	t.Parallel()
	shifted := func(ranges []textRange) []textRange {
		moved := make([]textRange, len(ranges))
		for index, each := range ranges {
			moved[index] = textRange{each.start + 3, each.stop + 3}
		}
		return moved
	}
	for _, test := range []struct{ name, text string }{
		{
			name: "front matter, code spans and a fenced block",
			text: "---\ntitle: x\n---\n\nPara `code` end.\n\n> `a\n> b`\n\n```go\nx := 1\n```\n",
		},
		{name: "U+0000 after the mark", text: "\x00 para `c\x00de`\n\n```go\nx\x00\n```\n"},
		{name: "CR LF after the mark", text: "Para `code` end.\r\n\r\n```go\r\nx := 1\r\ny := 2\r\n```\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			plain := readDisplayPlaces(test.text, DisplayLatest, snippetStart, snippetStop)
			markdown := "\ufeff" + test.text
			places := readDisplayPlaces(markdown, DisplayLatest, snippetStart, snippetStop)
			for _, field := range []struct {
				name       string
				got, plain []textRange
			}{
				{"code", places.code, plain.code},
				{"skipped", places.skipped, plain.skipped},
				{"fences", places.fences, plain.fences},
				{"blocks", places.blocks, plain.blocks},
			} {
				if want := shifted(field.plain); !slices.Equal(field.got, want) {
					t.Errorf("the %s of %q are %v, want %v, the text's without the mark three bytes on", field.name, markdown, field.got, want)
				}
			}
			if len(places.code) == 0 || len(places.fences) == 0 || len(places.blocks) == 0 {
				t.Fatalf("the read of %q draws code %v and fences %v in blocks %v, so the row holds nothing to place", markdown, places.code, places.fences, places.blocks)
			}
			if first, last := places.blocks[0], places.blocks[len(places.blocks)-1]; first.start != 3 || last.stop != len(markdown) {
				t.Errorf("the blocks of %q run from %d to %d, want from 3, past the mark, to %d", markdown, first.start, last.stop, len(markdown))
			}
			if places.marks != plain.marks {
				t.Errorf("the tree of %q marks %d matches, want %d, as without the mark", markdown, places.marks, plain.marks)
			}
		})
	}

	marked := snippetStart + "zqai" + snippetStop
	var words strings.Builder
	for index := 1; index <= 25; index++ {
		fmt.Fprintf(&words, " w%d", index)
	}
	source := "Before" + words.String() + "\r\n\r\n```\r\nfirst\r\nlast zqai" + words.String() + " rest\r\n```\r\n\r\nAfter."
	headline := "last " + marked + words.String()
	want := "```\r\nlast " + marked + words.String() + " rest"
	for _, text := range []string{source, "\ufeff" + source} {
		if got := SearchSnippet(headline, text, snippetStart, snippetStop, DisplayLatest).Markdown; got != want {
			t.Errorf("SearchSnippet(%q, %q) = %q, want %q", headline, text, got, want)
		}
	}
}

func TestOffsetsBackCountTheByteOrderMark(t *testing.T) {
	t.Parallel()
	const plain = "Para `code` end.\n\n```go\nx := 1\n```\n"
	if back, mark := offsetsBack(plain); back != nil || mark != 0 {
		t.Errorf("offsetsBack(%q) = %v, %d, want nil, 0: every byte stands at its own offset", plain, back, mark)
	}
	for _, test := range []struct {
		markdown string
		want     []int
	}{
		{"\ufeffab", nil},
		{"\ufeff\ufeff", nil},
		{"\ufeffa\r\nb\x00", []int{3, 4, 6, 7, 7, 7, 8}},
		{"\ufeff\ufeff\x00", []int{3, 4, 5, 6, 6, 6, 7}},
	} {
		if got, mark := offsetsBack(test.markdown); !slices.Equal(got, test.want) || (got == nil) != (test.want == nil) || mark != 3 {
			t.Errorf("offsetsBack(%q) = %v, %d, want %v, 3", test.markdown, got, mark, test.want)
		}
	}
}

func TestASearchSnippetKeepsALaterParagraphsLeadingUFEFF(t *testing.T) {
	t.Parallel()
	for _, piece := range []string{
		"\ufeffQuokka words",
		"\ufeff# Quokka words",
		"\ufeff_under_ Quokka words",
	} {
		t.Run(piece, func(t *testing.T) {
			source := strings.Repeat("Introduction words before the match. ", 20) + "\n\n" + piece +
				"\n\n" + strings.Repeat("Tail words after the match. ", 20)
			headline := strings.Replace(piece, "Quokka", snippetStart+"Quokka"+snippetStop, 1)
			snippet := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayBody).Markdown
			plain := strings.NewReplacer(snippetStart, "", snippetStop, "").Replace(snippet)
			shown := ReadForDisplay(plain, DisplayBody)
			want := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: piece}}}
			if len(shown.Children) != 1 || !shown.Children[0].Equal(want) {
				got, _ := shown.JSON()
				t.Fatalf("the snippet %q draws %s, want one paragraph of literal text %q", snippet, got, piece)
			}
		})
	}
}
