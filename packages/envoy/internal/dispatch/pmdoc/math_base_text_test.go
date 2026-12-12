package pmdoc

import "testing"

// A creating build must take the image and formula even when the image's alternative text holds
// a dollar. Reading the image alone does not reveal that its dollar can pair with the formula's
// opener after it. The first row is the exact text the staged round-trip route refused.
func TestMathCreatingWriteTakesTextTheBaseTakes(t *testing.T) {
	const markdown = "![````\n \\$](dispatch://CORE-1)$x$"
	shared := fixtureNamed(t, "math-base-text")
	if shared.Markdown != markdown {
		t.Fatalf("the shared parse case holds %q, want the refused text %q", shared.Markdown, markdown)
	}

	// Without the staged setting, keep the browser's base-grammar tree and the bytes main stores.
	base, stored, err := ParseWritten(markdown, nil)
	if err != nil || holdsMath(base) {
		t.Fatalf("the build with no setting = %+v, %v", base, err)
	}
	if want, err := FromJSON(shared.PMJSON); err != nil || !base.Equal(want) {
		actual, _ := base.JSON()
		t.Fatalf("the build with no setting reads %s, want the base tree %s (%v)", actual, shared.PMJSON, err)
	}
	if want := "![````\n$](dispatch://CORE-1)$x$\n"; stored.Markdown != want {
		t.Fatalf("the build with no setting stores %q, want main's %q", stored.Markdown, want)
	}

	rows := []struct{ name, markdown string }{
		{"the refused text", markdown},
		{"a label's dollar before another label's", "![\\$](u)![\\$](v)"},
		{"a label's dollar before a code span's", "![\\$](u)`$`"},
		{"a label's dollar in a heading", "# ![\\$](u)$x$"},
		{"a label's dollar in a table cell", "| h |\n| - |\n| ![\\$](u)$x$ |"},
		{"a text's dollar right before a formula", "&#36;$x$"},
		{"a link's dollar right before its formula", "[&#36;$x$](u)"},
	}
	for _, row := range rows {
		if _, err := ParseForWrite(row.markdown, nil); err != nil {
			t.Fatalf("%s: the build with no setting refuses %q: %v", row.name, row.markdown, err)
		}
	}

	restore := CreateStagedForTest()
	defer restore()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatalf("a creating build refuses %q: %v", row.markdown, err)
			}
			if row.markdown == markdown && !holdsMath(got) {
				t.Fatal("the creating build did not read the formula")
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(got) {
				rendered, _ := Render(got)
				t.Fatalf("%q, stored as %q, does not read back: %v", row.markdown, rendered, err)
			}
		})
	}
}
