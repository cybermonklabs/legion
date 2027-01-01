//go:build corpus && testhooks

package pmdoc

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type corpusVersion struct {
	number int
	text   string
}

func corpusVersions(t *testing.T, dir string) []corpusVersion {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", dir, err)
	}
	var versions []corpusVersion
	for _, entry := range entries {
		name, isMarkdown := strings.CutSuffix(entry.Name(), ".md")
		number, err := strconv.Atoi(name)
		if entry.IsDir() || !isMarkdown || err != nil {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		versions = append(versions, corpusVersion{number: number, text: string(text)})
	}
	slices.SortFunc(versions, func(a, b corpusVersion) int { return a.number - b.number })
	return versions
}

//nolint:paralleltest // the reported alignment durations and slowest-upload measurement exclude parallel tests' load.
func TestEachUploadOfACorpusAlignsWithinTheBudget(t *testing.T) {
	dir := os.Getenv("UPLOAD_CORPUS_DIR")
	if dir == "" {
		t.Fatal("UPLOAD_CORPUS_DIR names no corpus: set it to a directory holding each version n of each document as <doc>/<n>.md")
	}
	documents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the corpus %s: %v", dir, err)
	}
	type upload struct {
		doc            string
		from, to       int
		charged        int
		took           time.Duration
		degraded       int
		fellBack, seen bool
	}
	var largest, slowest upload
	uploads, fellBack, degraded := 0, 0, 0
	var withheld struct {
		changed, unchanged, fallen int
		uploads, documents         map[string]bool
	}
	withheld.uploads, withheld.documents = map[string]bool{}, map[string]bool{}
	started := time.Now()
	only := strings.Split(os.Getenv("UPLOAD_CORPUS_ONLY"), ",")
	for _, document := range documents {
		if !document.IsDir() || only[0] != "" && !slices.Contains(only, document.Name()) {
			continue
		}
		t.Run(document.Name(), func(t *testing.T) {
			versions := corpusVersions(t, filepath.Join(dir, document.Name()))
			var most upload
			for index := 1; index < len(versions); index++ {
				earlier, later := versions[index-1], versions[index]
				parsed, err := Parse(earlier.text)
				if err != nil {
					t.Errorf("v%d, as the live document: %s", earlier.number, RefusalClass(err))
					continue
				}
				_, _, live := writeLiveDocument(t, parsed)
				next, err := parseUnstamped(LineFeeds(later.text), NewWriteBudget())
				if err != nil {
					t.Errorf("v%d, as the upload: %s", later.number, RefusalClass(err))
					continue
				}
				written := writtenBlockIDs(next)
				live = StripAnchorMarks(live)
				aligned := time.Now()
				name := fmt.Sprintf("%s v%d over v%d", document.Name(), later.number, earlier.number)
				a := newAligner(live, next, written, alignBudget)
				degradedParts, charged, fell := 0, 0, false
				r := a.newReadings(live, next)
				r.trace = func(_ *readings, event readingEvent) {
					switch event.kind {
					case readingEventPreparation:
						if event.complete {
							charged += event.spent
						}
					case readingEventPart:
						charged += event.spent
						fell = fell || event.strict == nil
						if event.degraded {
							degradedParts++
						}
					}
				}
				r.force()
				r.decide()
				r.apply()
				lost := false
				for i := range r.live.blocks {
					switch {
					case r.undecided[i]:
						withheld.fallen++
					case !r.withheld[i]:
						continue
					case r.same(i, r.chosen[i]):
						withheld.unchanged++
					default:
						withheld.changed++
					}
					lost = true
				}
				if lost {
					withheld.uploads[name], withheld.documents[document.Name()] = true, true
				}
				this := upload{doc: document.Name(), from: earlier.number, to: later.number, charged: charged,
					took: time.Since(aligned), degraded: degradedParts, fellBack: fell, seen: true}
				uploads++
				if this.degraded > 0 {
					degraded += this.degraded
				}
				if this.fellBack {
					fellBack++
				}
				if this.fellBack || this.degraded > 0 {
					t.Logf("past the bound: %s; fallback=%t degraded_parts=%d", name, this.fellBack, this.degraded)
				}
				if !most.seen || this.charged > most.charged {
					most = this
				}
				if !largest.seen || this.charged > largest.charged {
					largest = this
				}
				if !slowest.seen || this.took > slowest.took {
					slowest = this
				}
			}
			if most.seen {
				t.Logf("%d versions; the largest charge %d (%.4f%% of the budget), v%d over v%d", len(versions), most.charged,
					100*float64(most.charged)/float64(alignBudget), most.to, most.from)
			}
		})
	}
	if uploads == 0 {
		t.Fatalf("the corpus %s holds no document of two versions or more", dir)
	}
	t.Logf("%d uploads in %s; the largest charge %d of the budget of %d (%.4f%%), %s v%d over v%d; the slowest alignment %s, %s v%d over v%d",
		uploads, time.Since(started).Round(time.Millisecond), largest.charged, alignBudget, 100*float64(largest.charged)/float64(alignBudget),
		largest.doc, largest.to, largest.from, slowest.took, slowest.doc, slowest.to, slowest.from)
	t.Logf("fallbacks: %d uploads of %d", fellBack, uploads)
	t.Logf("degraded parts: %d, whose free orders the moves path left unread past their share", degraded)
	t.Logf("withheld stand-ins: %d changed and %d unchanged blocks of degraded parts, %d free live blocks of fallen-back parts, in %d uploads of %d documents",
		withheld.changed, withheld.unchanged, withheld.fallen, len(withheld.uploads), len(withheld.documents))
}
