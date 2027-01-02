//go:build testhooks

package artifacts_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	documentswire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	workGrowthStep  = 8
	workLinearSlack = 3
)

func requirementID(index int) string {
	digits := []byte(fmt.Sprintf("%05d", index))
	slices.Reverse(digits)
	return "r" + string(digits)
}

func requirementsVersion(blocks int, word, last string) string {
	var text strings.Builder
	text.WriteString("# Spec\n")
	for index := range blocks {
		if index == blocks-1 {
			word = last
		}
		fmt.Fprintf(&text, "\n:::requirement{#%s}\n%s\n:::\n", requirementID(index), word)
	}
	return text.String()
}

func TestACutReadsAVersionsBlockIDsInWorkLinearInItsSize(t *testing.T) {
	t.Parallel()
	one := pmdoc.MeasureDocument(requirementsVersion(1, "a", "a"))
	two := pmdoc.MeasureDocument(requirementsVersion(2, "a", "a"))
	elements, bytes := two.Elements-one.Elements, two.Bytes-one.Bytes
	blocks := (pmdoc.MaxDocumentElements - (one.Elements - elements)) / elements
	word := strings.Repeat("a", 1+(pmdoc.MaxDocumentBytes-(one.Bytes-bytes))/blocks-bytes)
	reworded := strings.Repeat("b", len(word))
	if size := pmdoc.MeasureDocument(requirementsVersion(blocks, word, word)); size.TooLong() || size.TooHeavy() {
		t.Fatalf("the version of %d requirements measures %+v, past what one upload may send", blocks, size)
	}
	if cut, err := documents.ReadCutVersionForTest(t.Context(), doctext.Go(), "", versions.Stored{Text: requirementsVersion(blocks, word, word)}, nil); err != nil || len(documents.CutVersionBlocksForTest(&cut)) != blocks {
		t.Fatalf("the cut of a version of %d requirements kept %d of its typed blocks (%v), want every one", blocks, len(documents.CutVersionBlocksForTest(&cut)), err)
	}

	read := func(t *testing.T, blocks int) (text int, reads int64) {
		t.Helper()
		before, after := requirementsVersion(blocks, word, word), requirementsVersion(blocks, word, reworded)
		var total int64
		changes, err := documents.CompareVersionsForTest(t.Context(), doctext.Go(), "", versions.Stored{Text: before}, versions.Stored{Text: after}, func(bytes int) { total += int64(bytes) })
		if err != nil {
			t.Fatalf("compare two versions of %d requirements: %v", blocks, err)
		}
		want := []documentswire.ArtifactBlockChange{{ID: requirementID(blocks - 1), Type: "requirement", Change: documentswire.ChangeChanged}}
		if !reflect.DeepEqual(changes.Blocks, want) {
			t.Fatalf("the change set of %d requirements names the blocks %+v, want %+v", blocks, changes.Blocks, want)
		}
		text = len(before) + len(after)
		if total < int64(text) {
			t.Fatalf("the cut of two versions of %d requirements counted %d bytes read, fewer than the %d bytes of the two texts its scans read: "+
				"a step of the cut does not tell its counter what it reads", blocks, total, text)
		}
		return text, total
	}
	smallText, smallReads := read(t, blocks/workGrowthStep)
	fullText, fullReads := read(t, blocks)
	growth := float64(fullText) / float64(smallText)
	t.Logf("%d requirements in %d bytes of two versions: %d bytes read; %d requirements in %d bytes: %d bytes read, %.1f times as many for %.1f times the text",
		blocks/workGrowthStep, smallText, smallReads, blocks, fullText, fullReads, float64(fullReads)/float64(smallReads), growth)
	if float64(fullReads) > workLinearSlack*growth*float64(smallReads) {
		t.Fatalf("the cut of two versions of %d requirements counted %d bytes read, %.1f times the %d bytes it counted for %d requirements, "+
			"past %d times the text's growth of %.1f: a counted step reads the text once for each block",
			blocks, fullReads, float64(fullReads)/float64(smallReads), smallReads, blocks/workGrowthStep, workLinearSlack, growth)
	}
}

// If this test fails because it is brittle, delete it.
func TestAWrittenIDIsFoundWhereASearchOfTheTextFindsIt(t *testing.T) {
	t.Parallel()
	ids := []string{"r1", "r", "r12", "q:1", "décision", "a b", `x"y`, "a&b", "aid=", "b c", "c", "", "zz"}
	for _, stored := range []string{
		"",
		"# Spec\n\n## Scope\n\nNo block here.\n",
		":::requirement{#r1}\nThe read succeeds.\n:::\n",
		":::requirement{#r12}\nThe read succeeds.\n:::\n\nSee #r and #q:1.",
		":::requirement{#décision}\nOne.\n:::\n\n:::check{id=\"a b\"}\nTwo.\n:::\n",
		"::::callout{id=\"x&#x22;y\"}\nThree.\n::::\n\n%ask{id=\"a&amp;b\"}",
		"id=\"aid=\"b c\" and id=\"c",
		"##zz",
	} {
		written := documents.WrittenIDsInForTest(stored, nil)
		for _, id := range ids {
			if got, want := documents.WrittenIDsNamesForTest(written, id), strings.Contains(stored, pmdoc.TypedBlockIDAttribute(id)); got != want {
				t.Errorf("names(%q) in %q = %t, want %t, what a search of the text for %s answers",
					id, stored, got, want, pmdoc.TypedBlockIDAttribute(id))
			}
		}
	}
}
