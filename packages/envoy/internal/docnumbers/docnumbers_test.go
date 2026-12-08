package docnumbers

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocumentNumbersRejectHiddenSentences(t *testing.T) {
	t.Parallel()
	const childDocument = "ENVOY_DOCUMENT_NUMBERS_DOCUMENT"
	if file := os.Getenv(childDocument); file != "" {
		Check(t, filepath.Dir(file), []Stated{{
			File: filepath.Base(file), Pattern: `up to ` + Number + ` connections`, Number: 7,
			Says: "the fixture's connections",
		}})
		return
	}
	const sentence = "The server opens up to 7 connections.\n"
	for _, row := range []struct {
		name, file, document, diagnostic string
	}{
		{name: "visible sentence", file: "guide.md", document: sentence},
		{name: "hidden sentence", file: "guide.md", document: "<!--\n" + sentence + "-->\n",
			diagnostic: "guide.md states nothing this pattern reads, so the number it holds is unchecked"},
		// A script is no Markdown: the markers in its comment hide nothing, so its count is read.
		{name: "script comment with comment markers", file: "server.sh",
			document: "#!/bin/sh\n# <!-- The server opens up to 7 connections. -->\n"},
		// GitHub's page shows a heading after a paragraph that a "<!--" leaves unclosed, and the
		// "-->" the heading holds closes nothing, so the wrong number in it is read.
		{name: "a wrong number in a heading after an unclosed opener", file: "guide.md",
			document:   sentence + "\nShown <!-- hidden\n# The server opens up to 9 connections. -->\n",
			diagnostic: `guide.md says "9" of the fixture's connections, want 7 or "seven": up to 9 connections`},
		// GitHub's page keeps a comment that a list item's HTML block leaves open past the item, so
		// the sentence after the item is hidden and the file states nothing.
		{name: "a sentence after a list item's comment", file: "guide.md",
			document:   "- <!-- open\n# close -->\n" + sentence,
			diagnostic: "guide.md states nothing this pattern reads, so the number it holds is unchecked"},
		// GitHub opens no HTML block at `<search>` or at a placeholder such as `<name>`, so the
		// "<!--" after either is text in its paragraph and the wrong number after it is read.
		{name: "a wrong number after a search element and an opener", file: "guide.md",
			document:   sentence + "\nStart\n<search> <!-- hidden\n\nThe server opens up to 9 connections. -->\n",
			diagnostic: `guide.md says "9" of the fixture's connections`},
		{name: "a wrong number after a placeholder and an opener", file: "guide.md",
			document:   sentence + "\n<name> <!-- hidden\n\nThe server opens up to 9 connections. -->\n",
			diagnostic: `guide.md says "9" of the fixture's connections`},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), row.file)
			if err := os.WriteFile(file, []byte(row.document), 0o600); err != nil {
				t.Fatal(err)
			}
			// The check refuses by t.Fatal, so it runs in a copy of this test binary on the file, and an
			// expected refusal fails that copy alone: the row reads the copy's exit and output.
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDocumentNumbersRejectHiddenSentences$", "-test.count=1", "-test.v")
			child.Env = append(os.Environ(), "GOMAXPROCS=1", childDocument+"="+file)
			output, err := child.CombinedOutput()
			if (err != nil) != (row.diagnostic != "") {
				t.Fatalf("number check error = %v, want diagnostic %q\n%s", err, row.diagnostic, output)
			}
			want := row.diagnostic
			if want == "" {
				want = "\n--- PASS: TestDocumentNumbersRejectHiddenSentences ("
			}
			if !strings.Contains(string(output), want) {
				t.Fatalf("number check did not report %q:\n%s", want, output)
			}
		})
	}
}
