//go:build testhooks

package docs

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	aNewDocument    = "a new document"
	checkedAsk      = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich database?\n\n- Postgres\n- SQLite\n:::\n"
	checkedTask     = ":::plan_task{#t1 steps=\"implementer\" size=\"90\"}\nBuild it.\n:::\n"
	onlyAReading    = "::::decision{#d1 replaced=\"false\"}\n\n\n:::reading{#r1}\nWe read it as Friday.\n:::\n::::\n"
	misreadTaskList = "2. [^N]:\n       12. *\n       --\n"
)

var uploadChecks = map[string]func(markdown string) (string, error){aNewDocument: SeedRendering, "a replacement": ReplacementRendering}

func TestTheCheckOfATextAnswersWhatAnUploadOfItStores(t *testing.T) {
	t.Parallel()
	texts := map[string]string{
		"an ask as an export writes it":        checkedAsk,
		"an ask as Dispatch stores it":         strings.Replace(checkedAsk, ` state="open"`, "", 1),
		"a size in minutes":                    checkedTask,
		"a size with a unit":                   strings.Replace(checkedTask, `"90"`, `"90m"`, 1),
		"a size with a leading zero":           strings.Replace(checkedTask, `"90"`, `"090"`, 1),
		"a decision that holds only a reading": onlyAReading,
		"a rendering that reads otherwise":     misreadTaskList,
		"a byte order mark":                    text.ByteOrderMark + "One.\n",
		"two byte order marks":                 text.ByteOrderMark + text.ByteOrderMark + "One.\n",
		"CR LF line ends":                      "One.\r\n\r\nTwo.\r\n",
		"a lone CR":                            "One\rtwo.\n",
		"a NUL":                                "One\x00two.\n",
		"empty lines at the end":               "One.\n\n\n",
		"a link reference definition":          "[One][a] and [a].\n\n[a]: https://example.com \"T\"\n",
		"a definition nothing uses":            "One.\n\n[a]: https://example.com\n",
		"a linked image":                       "[![a](https://example.com/i)](https://example.com)\n",
		"a table whose cells Dispatch pads":    "|a|b|\n|-|:-:|\n|c|d|\n",
		"no text":                              "",
	}
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		texts[filepath.Base(path)] = string(markdown)
	}
	asStored, refused := 0, 0
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		forms := []string{texts[name]}
		if stored, _, err := seedRendering(texts[name], notInTransaction); err == nil {
			forms = append(forms, stored.markdown, strings.TrimRight(stored.markdown, "\n"))
		}
		for index, markdown := range forms {
			of := fmt.Sprintf("%s, form %d", name, index)
			upload, _, uploadErr := seedRendering(markdown, notInTransaction)
			checked, err := SeedRendering(markdown)
			if doc, read, err := pmdoc.ParseWrittenToCheck(markdown); err == nil {
				input, size, err := checkedInput(markdown, doc, read, nil)
				got, sizeErr := size.size()
				if want := pmdoc.MeasureDocument(input.markdown); err != nil || sizeErr != nil || got != want {
					t.Errorf("the check of %s takes its size as %+v (%v), and a reading of its rendering makes %+v", of, got, err, want)
				}
			}
			sameAnswer(t, "a new document of "+of, markdown, checked, err, upload.markdown, uploadErr)
			held, _ := pmdoc.Parse(markdown)
			over, overErr := readUpload(pmdoc.ParseWritten, held, markdown)
			var refusal *textRefusalError
			if errors.As(overErr, &refusal) {
				overErr = refusal.error
			}
			checked, err = ReplacementRendering(markdown)
			sameAnswer(t, "a replacement of "+of, markdown, checked, err, over.stored.markdown, overErr)
			switch {
			case err != nil:
				refused++
			case checked == markdown:
				asStored++
			}
		}
	}
	if asStored < len(texts)/2 || refused == 0 {
		t.Fatalf("%d texts stand as Dispatch stores them and %d are refused, too few to hold both paths", asStored, refused)
	}
}

//nolint:paralleltest // it counts the readings and the renders of the whole process (pmdoc.CountReadBacksForTest, countRenders).
func TestTheCheckOfATextReadsItAgainOnlyWhereItIsStoredOtherwise(t *testing.T) {
	stored := "# One\n\n- two\n- three\n\n| a | b |\n| --- | --- |\n| c | d |\n"
	blocks, _, err := seedRendering(checkedAsk+"\n"+strings.Replace(checkedTask, ` size="90"`, "", 1), notInTransaction)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, markdown      string
		respelled, stripped bool
	}{
		{name: "a text as Dispatch stores it", markdown: stored},
		{name: "one with no line feed at its end", markdown: strings.TrimRight(stored, "\n")},
		{name: "one with a byte order mark and CR LF line ends", markdown: text.ByteOrderMark + strings.ReplaceAll(stored, "\n", "\r\n")},
		{name: "a stored ask and a stored task", markdown: blocks.markdown},
		{name: "a list that Dispatch spells otherwise", markdown: strings.ReplaceAll(stored, "- t", "* t"), respelled: true},
		{name: "an ask whose state an upload takes out", markdown: checkedAsk, stripped: true},
	} {
		for of, check := range uploadChecks {
			t.Run(test.name+", "+of, func(t *testing.T) {
				var read []int
				testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { read = append(read, bytes) }))
				renders := countRenders(t)
				if _, err := check(test.markdown); err != nil {
					t.Fatal(err)
				}
				readings, rendered := 0, 0
				if test.respelled {
					readings = 1
				}
				if test.stripped {
					rendered = 1
					if of == aNewDocument {
						readings = 1
					}
				}
				if again := len(renders()); len(read) != readings || again != rendered {
					t.Errorf("the check read texts of %v bytes again and rendered %d more times, want %d readings and %d renderings", read, again, readings, rendered)
				}
			})
		}
	}
}

func sameAnswer(t *testing.T, of, markdown, checked string, err error, stored string, uploadErr error) {
	t.Helper()
	if got, want := withoutMintedIDs(fmt.Sprint(err), markdown), withoutMintedIDs(fmt.Sprint(uploadErr), markdown); got != want {
		t.Errorf("the check of %s ends with %s, and its upload with %s", of, got, want)
	}
	if got, want := withoutMintedIDs(checked, markdown), withoutMintedIDs(stored, markdown); got != want {
		t.Errorf("the check of %s answers %q, and its upload stores %q", of, got, want)
	}
}

func withoutMintedIDs(answer, markdown string) string {
	minted := map[string]string{}
	return mintedBlockID.ReplaceAllStringFunc(answer, func(id string) string {
		if strings.Contains(markdown, id) {
			return id
		}
		if minted[id] == "" {
			minted[id] = fmt.Sprintf("minted-%d", len(minted)+1)
		}
		return minted[id]
	})
}
