package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

type displayProvenanceRow struct {
	Name     string          `json:"name"`
	Markdown []string        `json:"markdown"`
	Latest   json.RawMessage `json:"latest"`
	Version  json.RawMessage `json:"version"`
	Body     json.RawMessage `json:"body"`
}

func checkDisplayProvenanceGroup(t *testing.T, rows []displayProvenanceRow) {
	t.Helper()
	for _, fixture := range rows {
		t.Run(fixture.Name, func(t *testing.T) {
			for spelling, markdown := range fixture.Markdown {
				t.Run(fmt.Sprint(spelling), func(t *testing.T) {
					for _, mode := range []struct {
						name  string
						value DisplayMode
						want  json.RawMessage
					}{
						{"latest", DisplayLatest, fixture.Latest},
						{"version", DisplayVersion, fixture.Version},
						{"body", DisplayBody, fixture.Body},
					} {
						t.Run(mode.name, func(t *testing.T) {
							for _, read := range []struct {
								name string
								got  json.RawMessage
							}{
								{"ReadForDisplay", displayReading(t, markdown, mode.value)},
								{"DisplayJSON", DisplayJSON(markdown, mode.value)},
								{"DisplayTreeToStore", DisplayTreeToStore(markdown, mode.value)},
							} {
								if !sameDisplayJSON(t, read.got, mode.want) {
									t.Errorf("%s(%q) = %s, want %s", read.name, markdown, read.got, mode.want)
								}
							}
						})
					}
				})
			}
		})
	}
}

func TestDisplayKeepsBHTMLTrees(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/display-html-provenance.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		TerminalLF  []displayProvenanceRow `json:"terminalLF"`
		PairedSpans []displayProvenanceRow `json:"pairedSpans"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures.TerminalLF) != 24 {
		t.Fatalf("terminalLF holds %d cases, want 24", len(fixtures.TerminalLF))
	}
	if len(fixtures.PairedSpans) != 8 {
		t.Fatalf("pairedSpans holds %d cases, want 8", len(fixtures.PairedSpans))
	}
	t.Run("terminal-lf", func(t *testing.T) {
		checkDisplayProvenanceGroup(t, fixtures.TerminalLF)
	})
	t.Run("paired-spans-engine-reading", func(t *testing.T) {
		checkDisplayProvenanceGroup(t, fixtures.PairedSpans)
	})
}

func TestDisplayHTMLControlsAndStrictBoundary(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown, wantHTML string
	}{
		{"crlf", "* <pre>\r\n* Charlie\r\n", "<pre>"},
		{"cr-only", "* <pre>\r* Charlie\r", "<pre>"},
		{"trailing-spaces-tabs", "* <pre>  \t\n* Charlie\n", "<pre>  \t"},
		{"multiline-inner-lfs", "<pre>\nline1\n\nline2\n</pre>\n", "<pre>\nline1\n\nline2\n</pre>"},
		{"unclosed-double-lf", "<pre>\nline1\n\n", "<pre>\nline1"},
		{"inline-after-text", "Before <b>\n", "<b>"},
		{"inline-multiline-attr", "Before <span title=\"a\nb\"> after\n", "<span title=\"a\nb\">"},
		{"guarded-inline-pre", "* []()<pre>\n* Charlie\n", "<pre>"},
		{"heading-pre", "# <pre>\n", "<pre>"},
		{"table-pre", "| h |\n| --- |\n| <pre> |\n", "<pre>"},
		{"spread-list", "* <pre>\n\n* Charlie\n", "<pre>"},
		{"nested-after-html", "* <pre>\n\n  > Quoted\n* Charlie\n", "<pre>\n\n> Quoted"},
		{"following-para", "<div>\n</div>\n\nAfter.\n", "<div>\n</div>"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
				var values []string
				var walk func(*Node)
				walk = func(node *Node) {
					if node.Type == "html" {
						values = append(values, attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value())
					}
					for _, child := range node.Children {
						walk(child)
					}
				}
				walk(ReadForDisplay(row.markdown, mode))
				if len(values) != 1 || values[0] != row.wantHTML {
					t.Errorf("mode %d ReadForDisplay(%q) html values = %q, want [%q]", mode, row.markdown, values, row.wantHTML)
				}
			}
		})
	}
	if _, err := Parse("* <pre>\n* Charlie\n"); err == nil {
		t.Error("Parse accepted block HTML")
	}
	if _, _, err := ParseWritten("* <pre>\n* Charlie\n", nil); err == nil {
		t.Error("ParseWritten accepted block HTML")
	}
}
