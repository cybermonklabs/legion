package main

import (
	"reflect"
	"strings"
	"testing"
)

const editFixtureText = "# Plan\n\nAlpha bravo charlie delta echo foxtrot golf. Hotel india juliet kilo lima mike november.\n\nOscar papa quebec romeo sierra tango uniform. Victor whiskey xray yankee zulu again here.\n\nThe quick brown fox jumps over the lazy dog today.\n"
const editFixtureDiff = "--- v1\n+++ v2\n@@ -6,2 +6,2 @@\n \n-The quick brown fox jumps over the lazy dog today.\n+The quick brown fox jumps over the lazy cat today.\n"

func applyAsDispatch(text string, ops []replayEditOp) (string, string) {
	for _, op := range ops {
		d := scanMarkdown(text)
		switch op.Op {
		case "replace":
			at, code := resolveAsDispatch(d, op.Find)
			if code != "" {
				return "", code
			}
			if op.With == nil || *op.With == "" || strings.Contains(*op.With, "\n") {
				return "", "400 INVALID_OP"
			}
			with := *op.With
			next := text[:at] + with + text[at+len(op.Find):]
			nd := scanMarkdown(next)
			li := lineOf(nd, at)
			if !nd.plainRun(at, at+len(with)) || (at-nd.lines[li].start == blockStart(nd.lines[li].text) && !opensText(with)) {
				return "", "400 INVALID_OP"
			}
			text = next
		case "insert":
			at, code := resolveAsDispatch(d, op.After)
			if code != "" {
				return "", code
			}
			li := lineOf(d, at)
			l := d.lines[li].text
			blank := func(i int) bool { return i < 0 || i >= len(d.lines) || d.lines[i].text == "" }
			if !blank(li-1) || !blank(li+1) || strings.HasPrefix(l, "|") || (blockStart(l) > 0 && !strings.HasPrefix(l, "#")) {
				return "", "unmodelled"
			}
			md := op.Markdown
			if md == "" || strings.TrimSpace(md) != md || strings.Contains(md, ":::") {
				return "", "unmodelled"
			}
			end := d.lines[li].start + len(l)
			text = text[:end] + "\n\n" + md + text[end:]
		default:
			return "", "unmodelled"
		}
	}
	return text, ""
}

func resolveAsDispatch(d *mdDoc, quote string) (int, string) {
	switch n := strings.Count(d.rendered, quote); {
	case strings.TrimSpace(quote) == "":
		return 0, "400 INVALID_OP"
	case strings.Contains(quote, "\n"):
		return 0, "400 TARGET_SPANS_BLOCKS"
	case n == 0:
		return 0, "404 TARGET_NOT_FOUND"
	case n > 1 || strings.Count(d.text, quote) > 1:
		return 0, "409 TARGET_AMBIGUOUS"
	}
	at := strings.Index(d.text, quote)
	if !d.plainRun(at, at+len(quote)) {
		return 0, "404 TARGET_NOT_FOUND"
	}
	return at, ""
}

func lineOf(d *mdDoc, at int) int {
	for i := len(d.lines) - 1; i >= 0; i-- {
		if d.lines[i].start <= at {
			return i
		}
	}
	return 0
}

func TestPlainBytes(t *testing.T) {
	plainOf := func(line string) string {
		_, p := plainBytes(line)
		var b strings.Builder
		for i := range p {
			if p[i] {
				b.WriteByte(line[i])
			} else {
				b.WriteByte('.')
			}
		}
		return b.String()
	}
	for line, want := range map[string]string{
		"- item with `code x` and *em y* end":    "..item with ........ and ...... end",
		"1. see [the link](http://x) or www.a.b": "...see .................... or .......",
		"| cell one | two |":                     "..cell one...two..",
		"## Heading: a=b (c)":                    "...Heading: a=b (c)",
		"Escaped \\_x and a@b.c and ![i](s)":     "Escaped ..x and ..... and .......",
		"|---|:--:|":                             "",
		"    indented code":                      "",
		"[ref]: http://x":                        "",
	} {
		if got := plainOf(line); got != want {
			t.Errorf("%q:\n got %q\nwant %q", line, got, want)
		}
	}
}

func TestPlanEditDiffAndSubstitute(t *testing.T) {
	ops, next, fromDiff, ok := planEdit(editFixtureText, editFixtureDiff, 0, 1, "D1", "e1")
	if !ok || !fromDiff || len(ops) != 1 || ops[0].Find != "dog" || *ops[0].With != "cat" || next != strings.Replace(editFixtureText, "lazy dog", "lazy cat", 1) {
		t.Fatalf("diff edit: ok %v diff %v ops %+v", ok, fromDiff, ops)
	}
	two := "--- a\n+++ b\n@@ -3,3 +3,5 @@\n-Alpha bravo charlie delta echo foxtrot golf. Hotel india juliet kilo lima mike november.\n+Alpha bravo charlie delta echo foxtrot golf. Hotel india juliet kilo lima mike october.\n \n+Inserted paragraph here.\n+\n-Oscar papa quebec romeo sierra tango uniform. Victor whiskey xray yankee zulu again here.\n+Oscar papa quebec romeo sierra tango uniform. Victor whiskey xray yankee zulu again there.\n"
	ops, next, fromDiff, ok = planEdit(editFixtureText, two, 0, 1, "D1", "e2")
	want := strings.NewReplacer("november.", "october.", "again here.", "again there.", "\n\nOscar", "\n\nInserted paragraph here.\n\nOscar").Replace(editFixtureText)
	if !ok || !fromDiff || len(ops) != 3 || ops[1].Op != "insert" || next != want {
		t.Fatalf("lines and insert: ok %v diff %v ops %+v\n%q", ok, fromDiff, ops, next)
	}
	if got, code := applyAsDispatch(editFixtureText, ops); code != "" || got != next {
		t.Fatalf("Dispatch would answer %q", code)
	}
	cut := editFixtureDiff + "… (truncated)\n"
	removed := "--- a\n+++ b\n@@ -6,2 +6,1 @@\n \n-The quick brown fox jumps over the lazy dog today.\n"
	missing := "--- a\n+++ b\n@@ -1,1 +1,1 @@\n-No such line in the text.\n+Another.\n"
	code := "--- a\n+++ b\n@@ -1,1 +1,1 @@\n-# Plan `x`\n+# Plan `y`\n"
	for _, d := range []string{cut, removed, missing, ""} {
		for _, delta := range []int{0, 37, -10, -150} {
			ops, next, fromDiff, ok := planEdit(editFixtureText, d, delta, 1, "D1", "e3")
			if !ok || fromDiff || len(ops) == 0 || (delta > -40 && len(ops) != 1) {
				t.Fatalf("delta %d: ok %v diff %v ops %+v", delta, ok, fromDiff, ops)
			}
			if got := len(next) - len(editFixtureText); got != delta {
				t.Fatalf("delta %d: the text changed by %d bytes", delta, got)
			}
			if got, code := applyAsDispatch(editFixtureText, ops); code != "" || got != next {
				t.Fatalf("delta %d: Dispatch would answer %q", delta, code)
			}
		}
	}
	if _, _, fromDiff, _ := planEdit(strings.Replace(editFixtureText, "# Plan", "# Plan `x`", 1), code, 0, 1, "D1", "e5"); fromDiff {
		t.Fatal("a change inside a code span came from the diff")
	}
	a, _, _, _ := planEdit(editFixtureText, "", 5, 1, "D1", "e4")
	b, _, _, _ := planEdit(editFixtureText, "", 5, 1, "D1", "e4")
	if !reflect.DeepEqual(a, b) {
		t.Fatal("the substitute is not deterministic")
	}
	if !diffCut(strings.Repeat("x", replayDiffCap)) || diffCut(editFixtureDiff) {
		t.Fatal("diffCut")
	}
}

func TestNATSKey(t *testing.T) {
	for id, want := range map[string]bool{
		"01a179a2-7029-707e-943c-e192020b043b": true, "ses-replay-0001": true,
		"legion-daemon:LINUX": false, "": false, ".a": false, "a.": false, "a b": false,
	} {
		if natsKey(id) != want {
			t.Errorf("natsKey(%q) = %v", id, !want)
		}
	}
}

func TestSubstituteAnchorMatchesOnce(t *testing.T) {
	doc := "Alpha bravo charlie delta echo foxtrot.\n\nAlpha **bravo** charlie delta echo foxtrot.\n\nGolf hotel india juliet kilo lima.\n"
	q, _, err := substituteAnchor(doc, nil, "", "", 1, "d", "c1")
	if err != nil || q != "Golf hotel india juliet kilo lima." {
		t.Fatalf("substituteAnchor: %q %v", q, err)
	}
	if q, sub := anchorQuote(doc, nil, "", "Alpha bravo charlie", 1, "d", "c2"); !sub || q != "Golf hotel india juliet kilo lima." {
		t.Fatalf("anchorQuote kept a logged quote matching twice: %q %v", q, sub)
	}
}

// TestScanMarkdownClosesATypedBlockAtAFenceOfFourColons: a typed block that holds another opens and
// closes with four colons, as the server writes it, so the lines inside it stay ones an edit cannot
// change and the paragraph after its close is one it can.
func TestScanMarkdownClosesATypedBlockAtAFenceOfFourColons(t *testing.T) {
	t.Parallel()
	d := scanMarkdown("::::callout{#outer}\nThe outer note.\n\n:::callout{#inner}\nThe inner note.\n:::\n::::\n\nThe service reads the queue.\n")
	if d.lines[1].editable || d.lines[4].editable || !d.lines[8].editable {
		t.Errorf("scanMarkdown reads the outer note editable %t, the inner note %t and the paragraph after the block %t, want false, false and true",
			d.lines[1].editable, d.lines[4].editable, d.lines[8].editable)
	}
}
