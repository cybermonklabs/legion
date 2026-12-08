package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/docnumbers"
)

func TestConnectionSumRequiresAVisibleSentence(t *testing.T) {
	t.Parallel()
	const childDocument = "ENVOY_CONNECTION_SUM_DOCUMENT"
	if file := os.Getenv(childDocument); file != "" {
		sumTerms(t, filepath.Dir(file), filepath.Base(file), docnumbers.Number)
		return
	}
	// The sum has as many terms as sumTerms registers, the count it holds a document's sum to; their
	// values are not read here, and docnumbers.Check holds each term's value separately.
	const sum = "opens at most 1 + 2 + 3 + 4 + 5 + 6 + 7 + 8 + 9 + 10 + 11 = 66 connections to Postgres\n"
	for _, row := range []struct {
		name, document, diagnostic string
	}{
		{name: "visible sum", document: sum},
		{name: "hidden sum", document: "<!--\n" + sum + "-->\n",
			diagnostic: "README.md states no connection sum this row can read, so its terms are unchecked"},
		{name: "a term missing", document: "opens at most 1 + 2 = 3 connections to Postgres\n",
			diagnostic: "README.md writes a sum of 2 terms"},
		{name: "an extra term", document: strings.Replace(sum, "11 =", "11 + 12 =", 1),
			diagnostic: "README.md writes a sum of 12 terms"},
		// GitHub's page shows a heading after a paragraph that a "<!--" leaves unclosed, and the
		// "-->" the heading holds closes nothing, so the heading's sum is the first one read.
		{name: "a wrong sum in a heading after an unclosed opener",
			document: "Shown <!-- hidden\n# " +
				strings.Replace(sum, "11 = 66 connections to Postgres", "11 + 12 = 78 connections to Postgres -->", 1) + "\n" + sum,
			diagnostic: "README.md writes a sum of 12 terms"},
		// GitHub's page keeps a comment that a list item's HTML block leaves open past the item, so
		// the sum after the item is hidden.
		{name: "a sum after a list item's comment", document: "- <!-- open\n# close -->\n" + sum,
			diagnostic: "README.md states no connection sum this row can read, so its terms are unchecked"},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "README.md")
			if err := os.WriteFile(file, []byte(row.document), 0o600); err != nil {
				t.Fatal(err)
			}
			// The check refuses by t.Fatal, so it runs in a copy of this test binary on the file, and an
			// expected refusal fails that copy alone: the row reads the copy's exit and output.
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConnectionSumRequiresAVisibleSentence$", "-test.count=1", "-test.v")
			child.Env = append(os.Environ(), "GOMAXPROCS=1", childDocument+"="+file)
			output, err := child.CombinedOutput()
			if (err != nil) != (row.diagnostic != "") {
				t.Fatalf("sum check error = %v, want diagnostic %q\n%s", err, row.diagnostic, output)
			}
			want := row.diagnostic
			if want == "" {
				want = "\n--- PASS: TestConnectionSumRequiresAVisibleSentence ("
			}
			if !strings.Contains(string(output), want) {
				t.Fatalf("sum check did not report %q:\n%s", want, output)
			}
		})
	}
}
