package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestTheReplayScannersReadTheFenceCases reads the shared fence cases
// (packages/envoy/internal/dispatch/text/testdata/cases/fences.json) with the replay's three
// scanners of a document's markdown. On a row's line that opens a fence, closes one or is code,
// sectionStarts finds no section start (the text's start, which is always one, aside),
// fallbackCandidates no sentence and scanMarkdown no plain run, and scanMarkdown writes a line of
// code into its rendered text, as Dispatch's find reads a code block's text. A line of prose that
// is no directive line is one scanMarkdown can edit. A line of prose that opens a directive block
// (`:::ask{#q1}`) is read as no code: sectionStarts opens the block on it, so a heading the block
// holds after a blank line starts no section.
func TestTheReplayScannersReadTheFenceCases(t *testing.T) {
	raw, err := os.ReadFile("../internal/dispatch/text/testdata/cases/fences.json")
	if err != nil {
		t.Fatalf("read the fence cases: %v", err)
	}
	var cases []struct {
		Name  string `json:"name"`
		Text  string `json:"text"`
		Line  int    `json:"line"`
		Reads string `json:"reads"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d fence cases: %v", len(cases), err)
	}
	for _, c := range cases {
		lines := strings.Split(c.Text, "\n")
		if c.Line < 0 || c.Line >= len(lines) {
			t.Fatalf("%s: line %d is no line of %q", c.Name, c.Line, c.Text)
		}
		line := lines[c.Line]
		start := 0
		for _, before := range lines[:c.Line] {
			start += len(before) + 1
		}
		end := start + len(line)
		d := scanMarkdown(c.Text)
		if c.Reads == "prose" {
			opener := strings.TrimSpace(line)
			switch {
			case opener == ":::":
				// A line that closes a directive block is no line scanMarkdown edits.
			case strings.HasPrefix(opener, ":::"):
				// A heading after a blank line, put inside the block this line opens, starts a
				// section only if the line opened no block: if it were read as code.
				probed := append(slices.Clone(lines[:c.Line+1]), append([]string{"", "# Probe"}, lines[c.Line+1:]...)...)
				probe := end + len("\n\n")
				if slices.Contains(sectionStarts(strings.Join(probed, "\n")), probe) {
					t.Errorf("%s: sectionStarts(%q) opens no directive block on line %d (%q): a heading the block holds starts a section, as if the line were code", c.Name, c.Text, c.Line, line)
				}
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

// inCodeVerb says what a line that reads as reads does to its code block.
func inCodeVerb(reads string) string {
	if reads == "code" {
		return "stands in"
	}
	return reads
}
