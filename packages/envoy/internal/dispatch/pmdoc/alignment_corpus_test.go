//go:build corpus

// The corpus tag keeps this file's test out of CI: it reads documents from outside the
// repository, named by UPLOAD_CORPUS_DIR, which holds each version n of each document as
// <doc>/<n>.md. It is run as
//
//	UPLOAD_CORPUS_DIR=<dir> go test -tags corpus ./internal/dispatch/pmdoc -run '^TestEachUploadOfACorpusAlignsWithinTheBudget$' -count=1 -v

package pmdoc

import (
	"fmt"
	"math"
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
// such documents spend. So are the edits in place whose stand-in the loose pass took away for
// another candidate (refused), split into leaves and containers, and among them each one the
// search path stands in when it reads every reading of the block's part (corpusRefusals): a
// stand-in the pass takes where every reading edits the block in place in order.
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
	var refusals corpusRefusals
	uploads, fellBack, degraded := 0, 0, 0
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
				live = StripAnchorMarks(live)
				aligned := time.Now()
				a := newAligner(live, next, written, alignBudget)
				r := a.align(live, next)
				this := upload{doc: document.Name(), from: earlier.number, to: later.number, charged: a.charged,
					took: time.Since(aligned), degraded: r.degraded, fellBack: a.fellBack, seen: true}
				uploads++
				refusals.read(r, live, next, written, fmt.Sprintf("%s v%d over v%d", document.Name(), later.number, earlier.number))
				if this.degraded > 0 {
					degraded += this.degraded
					t.Errorf("the upload of v%d over v%d left the free orders of %d parts unread past their share", later.number, earlier.number, this.degraded)
				}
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
	t.Logf("the loose pass took the stand-in from %d edits in place for another candidate, in %d of the %d uploads: %d leaves and %d containers",
		refusals.leaves+refusals.containers, refusals.uploads, uploads, refusals.leaves, refusals.containers)
	t.Logf("the search path, reading every reading of their parts within %d each, stands in %d of those leaves and %d of those containers; %d refused edits lie in %d parts it did not read within that, which it decides nothing of",
		exactShare, refusals.keptLeaves, refusals.keptContainers, refusals.unread, refusals.unreadParts)
	for _, shape := range refusals.shapes {
		t.Logf("stood in by the search path: %s", shape)
	}
	t.Logf("fallbacks: %d uploads of %d", fellBack, uploads)
	t.Logf("degraded parts: %d, whose free orders the moves path left unread past their share", degraded)
	if fellBack > 0 {
		t.Errorf("%d of %d uploads fell back", fellBack, uploads)
	}
}

// exactShare is the work the search path may spend on one part of an upload's free blocks where
// corpusRefusals reads it, far above an upload's whole budget.
const exactShare = 1 << 26

// corpusRefusals counts the refused edits in place of the uploads it reads, by whether the live
// block holds blocks, and those the search path stands in: it reads the readings of each part that
// holds one, strict, loose and edited, within exactShare, with no faster path (sorted, cut), and
// decides them as decide does (agreeOn), and counts apart the refused edits of the parts it does not
// read within exactShare, and those parts. shapes holds the first of those it stands in.
type corpusRefusals struct {
	uploads, leaves, containers int
	keptLeaves, keptContainers  int
	unread, unreadParts         int
	shapes                      []string
}

func (c *corpusRefusals) read(r *readings, live, next *Node, written map[string]string, upload string) {
	if len(r.refused) == 0 {
		return
	}
	c.uploads++
	exact := newAligner(live, next, written, math.MaxInt).newReadings(live, next)
	exact.force()
	partOf := map[int]*readingPart{}
	for _, part := range exact.parts() {
		for _, i := range part.live {
			partOf[i] = part
		}
	}
	read := map[*readingPart]bool{}
	for _, x := range r.refused {
		container := len(r.live.children[x]) > 0
		if container {
			c.containers++
		} else {
			c.leaves++
		}
		part := partOf[x]
		done, seen := read[part]
		if !seen {
			strict, loose, edited, ok := exact.search(part, exactShare)
			if ok {
				exact.agreeOn(part, strict, loose, edited)
			}
			read[part], done = ok, ok
			if !ok {
				c.unreadParts++
			}
		}
		switch {
		case !done:
			c.unread++
		case exact.standing[x] && exact.chosen[x] == r.chosen[x]:
			if container {
				c.keptContainers++
			} else {
				c.keptLeaves++
			}
			if len(c.shapes) < 20 {
				held, uploaded := r.live.blocks[x], r.next.blocks[r.chosen[x]]
				c.shapes = append(c.shapes, fmt.Sprintf("%s: live %s %q at uploaded %s %q", upload, held.Type,
					corpusExcerpt(TextContent(held)), uploaded.Type, corpusExcerpt(TextContent(uploaded))))
			}
		}
	}
}

// corpusExcerpt is the first 80 bytes of a block's text, for a log line.
func corpusExcerpt(text string) string {
	if len(text) > 80 {
		return text[:80] + "..."
	}
	return text
}
