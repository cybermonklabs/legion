package uploadtest_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

var oddLines = []string{
	"```", "````", "~~~", "---", "===", "***", ":::", "::::", ":::callout{#c9 kind=\"note\" title=\"N\"}", "::::callout{#c9 kind=\"note\" title=\"N\"}", "- item", "* item", "+ item", "1. item", "1) item", "7. item",
	"  more", "    code", "\tcode", "[^n]: another note", "[^m]: new note", "[x]: https://example.com/x", "<div>", "</div>", "<!-- remark", "-->", "<pre>", "| a | b |", "| --- | --- |", "> quoted", "", "# Heading", "text",
	"a [x] and [^n]", "- [ ] task", "\ufefftext", "a\\", "<b>x", "-", "1.", ">", "$$",
}

func TestCensus(t *testing.T) {
	blocks := strings.Split(os.Getenv("CENSUS"), "%%")
	if len(blocks) < 2 {
		t.Skip()
	}
	stored := readStored(t, strings.ReplaceAll(strings.Join(blocks, "\n\n"), `\n`, "\n")+"\n")
	lines := strings.Split(strings.TrimSuffix(strings.Join(stored.lines, ""), "\n"), "\n")
	seen := map[string]int{}
	try := func(what string, at int, next []string) {
		uploaded := strings.Join(next, "\n") + "\n"
		want, document, wholeErr := readWhole(stored.tree, uploaded)
		needs, why := uploadtest.More, ""
		for _, known := range uploadtest.Needs[:3] {
			tree, text, err := stored.readParts(uploaded, known)
			if wholeErr == nil && err == nil && text == document && tree.Equal(want) {
				needs = known
				break
			}
			switch {
			case wholeErr != nil && err == nil:
				why = "the whole is refused: " + wholeErr.Error()
			case wholeErr != nil:
				why = "both are refused"
				if wholeErr.Error() != err.Error() {
					why += " in other words"
				}
			case err != nil:
				why = "the part is refused: " + err.Error()
			case text != document:
				why = "another text"
			default:
				why = "another tree, the same text"
			}
		}
		seen[string(needs)+" "+why]++
		if needs != uploadtest.Nothing && why != "both are refused" {
			fmt.Printf("%-9s| %-9s| %2d %-28q | %s\n", needs, what, at, lines[min(at, len(lines)-1)], why)
		}
	}
	for at := range lines {
		try("delete", at, slices.Delete(slices.Clone(lines), at, at+1))
		for _, odd := range oddLines {
			try(fmt.Sprintf("set %q", odd), at, slices.Replace(slices.Clone(lines), at, at+1, odd))
			try(fmt.Sprintf("insert %q", odd), at, slices.Insert(slices.Clone(lines), at, odd))
		}
	}
	for what, count := range seen {
		fmt.Printf("SEEN %5d %s\n", count, what)
	}
}
