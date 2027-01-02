package compare_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const comparedAtOnce = 25

type generatedText struct{ ID, MD string }

func numberFrom(t *testing.T, variable string, otherwise int) int {
	t.Helper()
	given := os.Getenv(variable)
	if given == "" {
		return otherwise
	}
	number, err := strconv.Atoi(given)
	if err != nil || number < 0 {
		t.Fatalf("%s is %q, want a number from 0", variable, given)
	}
	return number
}

type examples struct {
	count int
	texts []string
}

func (e *examples) add(id, markdown, detail string) {
	e.count++
	e.texts = append(e.texts, fmt.Sprintf("%s\n      text:   %q\n      detail: %s", id, markdown, cut(detail, 1500)))
	slices.SortStableFunc(e.texts, func(a, b string) int { return len(a) - len(b) })
	e.texts = e.texts[:min(len(e.texts), 4)]
}

func cut(text string, most int) string {
	if len(text) <= most {
		return text
	}
	return strings.ToValidUTF8(text[:most], "") + "…"
}

func TestBothCopiesAgreeOnGeneratedDocuments(t *testing.T) {
	t.Parallel()
	peer := doctexttest.StartPeer(t)
	corpus, err := filepath.Abs("../../pmdoc/testdata/corpus")
	if err != nil {
		t.Fatal(err)
	}
	seed, from, count := numberFrom(t, "COMPARED_SEED", 20270102), numberFrom(t, "COMPARED_FROM", 0), numberFrom(t, "COMPARED_TEXTS", 100)
	documents := compare.Documents{Pmdoc: doctext.Go(), Editor: editorcode.New(editorUnder(t, peer), pmdoc.ServedSchema)}
	sourceNames := map[doctext.Source]string{doctext.Sent: "sent", doctext.Stored: "stored"}
	faults, spellings, refused := map[string]*examples{}, map[string]int{}, map[string]int{}
	written, different := 0, 0
	for start := from; start < from+count; start += comparedAtOnce {
		request := fmt.Sprintf(`{"compared": {"seed": %d, "from": %d, "count": %d, "corpus": %q}}`, seed, start, min(comparedAtOnce, from+count-start), corpus)
		answer, err := peer.Call(t.Context(), []byte(request))
		if err != nil {
			t.Fatal(err)
		}
		var texts []generatedText
		if err := json.Unmarshal([]byte(answer), &texts); err != nil {
			t.Fatal(err)
		}
		for _, one := range texts {
			found, err := documents.Compare(t.Context(), one.MD)
			if err != nil {
				found.Faults = append(found.Faults, compare.Fault{Kind: "no answer", Detail: err.Error()})
			}
			if found.Written {
				written++
			}
			if len(found.Faults) > 0 {
				different++
			}
			for source, kind := range found.Refused {
				refused[fmt.Sprintf("%s as a %s text", kind, sourceNames[source])]++
			}
			for _, name := range found.Spellings {
				spellings[name]++
			}
			for _, fault := range found.Faults {
				kind := strings.TrimSpace(sourceNames[fault.Source] + " " + causeOf(fault))
				if faults[kind] == nil {
					faults[kind] = &examples{}
				}
				faults[kind].add(one.ID, one.MD, fault.Detail)
			}
		}
	}
	t.Logf("seed %d, %d texts from %d: both copies wrote %d, and %d differ\nrefused by both: %v\nspelled otherwise: %v",
		seed, count, from, written, different, refused, spellings)
	for _, kind := range sortedKeys(faults) {
		t.Errorf("%d × %s\n  - %s", faults[kind].count, kind, strings.Join(faults[kind].texts, "\n  - "))
	}
}

func sortedKeys(faults map[string]*examples) []string {
	var kinds []string
	for kind := range faults {
		kinds = append(kinds, kind)
	}
	slices.SortFunc(kinds, func(a, b string) int { return faults[b].count - faults[a].count })
	return kinds
}
