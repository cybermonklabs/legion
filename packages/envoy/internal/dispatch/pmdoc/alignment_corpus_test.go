//go:build corpus

// The corpus tag keeps this file's test out of CI: it reads documents from outside the
// repository, named by UPLOAD_CORPUS_DIR, which holds each version n of each document as
// <doc>/<n>.md. It is run as
//
//	UPLOAD_CORPUS_DIR=<dir> go test -tags corpus ./internal/dispatch/pmdoc -run '^TestEachUploadOfACorpusAlignsWithinTheBudget$' -count=1 -v

package pmdoc

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// corpusVersion is one version of a corpus document: its number and its markdown.
type corpusVersion struct {
	number int
	text   string
}

// corpusVersions is each version dir holds as <n>.md, by its number.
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

// Each version of a corpus of documents, uploaded whole over the version before it, aligns with
// it within the alignment's budget (alignBudget): no step falls back, so no upload of documents
// shaped as these are gives a repeated block a fresh id for want of work. The live document is
// the earlier version as a room holds it, its ids minted; the upload is the later one as an
// upload parses it, before any id is carried. The largest charge is logged with its document and
// its versions, and its share of the budget, which says how far the budget stands above what
// such documents spend.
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
		fellBack, seen bool
	}
	var largest, slowest upload
	uploads, fellBack := 0, 0
	started := time.Now()
	for _, document := range documents {
		if !document.IsDir() {
			continue
		}
		t.Run(document.Name(), func(t *testing.T) {
			versions := corpusVersions(t, filepath.Join(dir, document.Name()))
			var most upload
			for index := 1; index < len(versions); index++ {
				earlier, later := versions[index-1], versions[index]
				parsed, err := Parse(earlier.text)
				if err != nil {
					t.Errorf("v%d, as the live document: %v", earlier.number, err)
					continue
				}
				_, _, live := writeLiveDocument(t, parsed)
				next, err := parseUnstamped(LineFeeds(later.text), NewWriteBudget())
				if err != nil {
					t.Errorf("v%d, as the upload: %v", later.number, err)
					continue
				}
				written := writtenBlockIDs(next)
				aligned := time.Now()
				alignment := alignUploadWithin(StripAnchorMarks(live), next, written, alignBudget)
				this := upload{doc: document.Name(), from: earlier.number, to: later.number, charged: alignment.charged,
					took: time.Since(aligned), fellBack: alignment.fellBack, seen: true}
				uploads++
				if this.fellBack {
					fellBack++
					t.Errorf("the upload of v%d over v%d fell back, charged %d of the budget of %d", later.number, earlier.number, this.charged, alignBudget)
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
	if fellBack > 0 {
		t.Errorf("%d of %d uploads fell back", fellBack, uploads)
	}
}
