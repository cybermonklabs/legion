//go:build testhooks

package issuelists_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	listCorpusIssues      = speedcorpus.ListIssues
	listCorpusProjects    = speedcorpus.ListProjects
	listCorpusPriorities  = speedcorpus.ListPriorities
	listCorpusAdvancing   = speedcorpus.ListAdvancing
	listCorpusLargest     = speedcorpus.ListLargest
	listCorpusLargestOpen = speedcorpus.ListLargestOpen

	listCorpusHeapPagesLeast   = 3300
	listCorpusHeapPagesMost    = 3750
	listCorpusToastPagesLeast  = 11000
	listCorpusToastedRowsLeast = 12000
	listCorpusRowBytesLeast    = 6500
	listCorpusSearchBytesLeast = 5800
)

func (c listCorpus) Hold(t *testing.T) {
	t.Helper()
	cc := c.census
	if cc.Issues != listCorpusIssues {
		t.Fatalf("the list corpus holds %d issues, want %d (%s)", cc.Issues, listCorpusIssues, c.String())
	}
	if cc.PrimaryArtifacts != listCorpusIssues {
		t.Fatalf("the list corpus holds %d primary artifacts, want %d (%s)", cc.PrimaryArtifacts, listCorpusIssues, c.String())
	}
	if cc.HeapPages < listCorpusHeapPagesLeast || cc.HeapPages > listCorpusHeapPagesMost {
		t.Fatalf("the list corpus issues table holds %d heap pages, want %d..%d (production 3,512; %s)",
			cc.HeapPages, listCorpusHeapPagesLeast, listCorpusHeapPagesMost, c.String())
	}
	if cc.ToastPages < listCorpusToastPagesLeast {
		t.Fatalf("the list corpus issues table holds %d TOAST pages, want at least %d (%s)", cc.ToastPages, listCorpusToastPagesLeast, c.String())
	}
	if cc.SearchOver2000 < listCorpusToastedRowsLeast {
		t.Fatalf("the list corpus holds %d search vectors over 2,000 bytes, want at least %d (%s)", cc.SearchOver2000, listCorpusToastedRowsLeast, c.String())
	}
	if cc.RowAvg < listCorpusRowBytesLeast {
		t.Fatalf("the list corpus average whole row is %.0f bytes, want at least %d (production 7,244; %s)", cc.RowAvg, listCorpusRowBytesLeast, c.String())
	}
	if cc.SearchAvg < listCorpusSearchBytesLeast {
		t.Fatalf("the list corpus average search vector is %.0f bytes, want at least %d (production 6,418; %s)", cc.SearchAvg, listCorpusSearchBytesLeast, c.String())
	}
}

// listCorpus is a database cloned from the list corpus's template, with what the corpus's write
// wrote into it (speedcorpus.ReadList).
type listCorpus struct {
	database   *store.Store
	written    time.Time
	priorities []string
	gone       string
	done       int
	parented   int
	stating    int
	trees      int
	depth      int
	census     speedcorpus.ListCensus
}

func (c listCorpus) String() string {
	return fmt.Sprintf("corpus: %d issues over %d projects, %d done and %d with a parent; %d live priorities and 1 gone; "+
		"%d issues advancing a live priority, %d of them stating one of their own over %d trees at most %d levels deep; "+
		"%d under %s, the largest, %d of them open; %d primary artifacts; "+
		"issues %d heap pages and %d TOAST pages, whole row avg %.0f (p50 %d, p90 %d, p99 %d) B, "+
		"search avg %.0f (p50 %d, p90 %d, p99 %d, max %d; %d/%d > 2000 B), "+
		"title_lexemes %.0f, title %.0f, labels %.0f, created_by %.0f, claimed_by %.0f B; "+
		"written at %s",
		listCorpusIssues, listCorpusProjects, c.done, c.parented, listCorpusPriorities,
		listCorpusAdvancing, c.stating, c.trees, c.depth, listCorpusLargest, c.priorities[0], listCorpusLargestOpen,
		c.census.PrimaryArtifacts, c.census.HeapPages, c.census.ToastPages,
		c.census.RowAvg, c.census.RowP50, c.census.RowP90, c.census.RowP99,
		c.census.SearchAvg, c.census.SearchP50, c.census.SearchP90, c.census.SearchP99, c.census.SearchMax,
		c.census.SearchOver2000, c.census.Issues,
		c.census.TitleLexemesAvg, c.census.TitleAvg, c.census.LabelsAvg, c.census.CreatedByAvg, c.census.ClaimedByAvg,
		c.written.Format(time.RFC3339))
}

// seedListCorpus clones the list corpus's template (speedcorpus.ListFilled): on a server restored
// from //bazel/postgres:speed_corpus_snapshot it is the archive's, and anywhere else the first test
// that asks fills it, dated from now. It reads what the write wrote from the clone, requires the
// clone to be as settled as the write left the template, and holds its census.
func seedListCorpus(t *testing.T) listCorpus {
	t.Helper()
	database := storetest.OpenFilled(t, speedcorpus.ListFilled(time.Now, testwait.InHelper))
	written, err := speedcorpus.ReadList(context.Background(), database)
	if err != nil {
		t.Fatalf("read the list corpus the template holds: %v", err)
	}
	// The write settled the template (speedcorpus.Settle), maybe in another process; the counts read
	// this clone. A clone starts with no table statistics, so this reads its visibility map and its
	// pages (heap fetches, TOAST pages all-visible), and its dead rows read 0.
	if unsettled, reading, err := speedcorpus.Unsettled(context.Background(), database); err != nil || len(unsettled) != 0 {
		t.Fatalf("the list corpus's clone is not settled as its write left it: unsettled %v (%s), err %v", unsettled, reading, err)
	}
	corpus := listCorpus{
		database: database, written: written.Written, priorities: written.Priorities, gone: written.Gone,
		done: written.Done, parented: written.Parented, stating: written.Stating, trees: written.Trees,
		depth: written.Depth, census: written.Census,
	}
	corpus.Hold(t)
	return corpus
}
