package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text/fencecases"
)

func TestTheReplayScannersReadTheFenceCases(t *testing.T) {
	for _, c := range fencecases.Read(t, "../internal/dispatch/text/testdata/cases/fences.json") {
		lines := c.Lines
		line := lines[c.Line]
		start := 0
		for _, before := range lines[:c.Line] {
			start += len(before) + 1
		}
		end := start + len(line)
		d := scanMarkdown(c.Text)
		if c.Reads == "prose" {
			opener := strings.TrimSpace(line)
			_, _, opens := pmdoc.ParseTypedDirectiveOpen(opener)
			switch {
			case opens:
				probed := append(slices.Clone(lines[:c.Line+1]), append([]string{"", "# Probe"}, lines[c.Line+1:]...)...)
				probe := end + len("\n\n")
				if slices.Contains(sectionStarts(strings.Join(probed, "\n")), probe) {
					t.Errorf("%s: sectionStarts(%q) opens no directive block on line %d (%q), which the server opens one at: a heading the block holds starts a section", c.Name, c.Text, c.Line, line)
				}
			case len(opener) >= 3 && strings.Trim(opener, ":") == "":
			case !d.lines[c.Line].editable:
				t.Errorf("%s: scanMarkdown(%q) reads line %d (%q) as one it cannot edit, want it prose", c.Name, c.Text, c.Line, line)
			}
			continue
		}
		if start > 0 && slices.Contains(sectionStarts(c.Text), start) {
			t.Errorf("%s: sectionStarts(%q) starts a section at line %d (%q), which %s a code block", c.Name, c.Text, c.Line, line, inCodeVerb(c.Reads))
		}
		for _, candidate := range fallbackCandidates(c.Text) {
			if at := strings.Index(c.Text, candidate); at >= start && at < end {
				t.Errorf("%s: fallbackCandidates(%q) holds %q on line %d (%q), which %s a code block", c.Name, c.Text, candidate, c.Line, line, inCodeVerb(c.Reads))
			}
		}
		if slices.Contains(d.plain(c.Line), true) {
			t.Errorf("%s: scanMarkdown(%q) reads a plain run on line %d (%q), which %s a code block", c.Name, c.Text, c.Line, line, inCodeVerb(c.Reads))
		}
		if c.Reads == "code" && !strings.Contains(d.rendered, line) {
			t.Errorf("%s: scanMarkdown(%q) renders %q, without line %d (%q) of the code", c.Name, c.Text, d.rendered, c.Line, line)
		}
	}
}

func inCodeVerb(reads string) string {
	if reads == "code" {
		return "stands in"
	}
	return reads
}
