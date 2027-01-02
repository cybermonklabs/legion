package excerpt

import (
	"slices"
	"strings"
	"testing"
)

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
}
