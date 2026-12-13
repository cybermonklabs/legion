//go:build testhooks

package graphcensus

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The census reads one snapshot: every kind it reports is read in the one repeatable-read
// transaction it opens, so a write another connection commits while it runs reaches none of
// its reads after the first.
//
// The write is placed between two of its reads rather than raced against them. The census's
// own hook (censusHooks' afterKind) runs once the comment kind has been read, which is after
// the census's first statement, the one its snapshot is taken at, and there the test commits, on
// a connection of its own, a live block node no document_blocks row projects. The block kind is
// read next, and a read under a fresh snapshot would count that node as a live node no row
// projects. The census reads zero differences, because its block read answers the snapshot its
// first statement took; a census taken afterwards reads the node, which is what says the write
// committed and the census would have counted it.
func TestTheStoreCensusReadsOneSnapshot(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seeded := seedAgreeingStore(t, database)
	ghost := seeded.document.refKey + "#ghost"
	committedAfter := ""
	report, err := storeCensus(ctx, database.Pool.Config().ConnString(), false, nil, censusHooks{afterKind: func(ctx context.Context, kind string) error {
		if committedAfter != "" {
			return nil
		}
		committedAfter = kind
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := graphstore.Write(ctx, tx, []graphstore.Node{{
			Kind: refs.BlockNodeKind, ID: ghost, Supertag: refs.BlockSupertag,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: time.Now().UTC(), MadeBy: censusWriter, SourceEvent: graphstore.NoEvent,
		}}, nil); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}})
	if err != nil {
		t.Fatalf("take the store census with a write committed between its reads: %v", err)
	}
	if committedAfter != "comment" {
		t.Fatalf("the census's hook first ran after kind %q, want after comment, its first read", committedAfter)
	}
	t.Logf("a live block node %s no row projects was committed on another connection after the census read kind %s and before it read kind block",
		ghost, committedAfter)
	blocks := censusKind(t, report, "block")
	if blocks.NodeDifferences != 0 || report.Differences() != 0 {
		t.Fatalf("the census read %d block node difference(s) (%+v) and %d in all after a write committed between its read of comment and its read of block: its reads did not all answer one snapshot",
			blocks.NodeDifferences, blocks.ReportedNodes, report.Differences())
	}
	requireTheCensusAgrees(t, "the census with a write committed between its reads", report)

	// The positive control: the same census taken afterwards reads the node the write committed,
	// so the zero above is the snapshot's and not a census blind to such a node.
	after := censusKind(t, storeCensusOf(t, database), "block")
	wantAt := "block " + ghost
	if after.NodeDifferences != 1 || len(after.ReportedNodes) != 1 || after.ReportedNodes[0].At != wantAt ||
		!strings.HasPrefix(after.ReportedNodes[0].Cause, "a live node no row projects") {
		t.Fatalf("the census taken after the write read block node differences %d %+v, want the one at %s: a live node no row projects",
			after.NodeDifferences, after.ReportedNodes, wantAt)
	}
	t.Logf("the census taken after the write reads it: kind block, %s: %s", after.ReportedNodes[0].At, after.ReportedNodes[0].Cause)
}

// The census records the read sequence its snapshot saw (R29 of the parent change's
// specification): ReadSeq is the highest graph_tuples.seq the census's own snapshot holds, and
// not the highest one when the census ends.
//
// The write is placed as TestTheStoreCensusReadsOneSnapshot places it: once the census has read
// its first kind, which is after the statement its snapshot is taken at, the test commits on a
// connection of its own a block node with its part_of tuple to the document, which appends to
// graph_tuples. The census must record the highest seq the log held before that write, which is
// below the seq the write appended, read after it. A census that read the sequence on any
// snapshot but its own, after its kinds or after its transaction, would record the write's.
func TestTheStoreCensusRecordsTheReadSequenceOfItsSnapshot(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seeded := seedAgreeingStore(t, database)
	before := highestTuple(t, database)
	if before == 0 {
		t.Fatalf("the agreeing store holds no tuple, so a read sequence of 0 would prove nothing")
	}
	ghost := seeded.document.refKey + "#ghost"
	committedAfter := ""
	report, err := storeCensus(ctx, database.Pool.Config().ConnString(), false, nil, censusHooks{afterKind: func(ctx context.Context, kind string) error {
		if committedAfter != "" {
			return nil
		}
		committedAfter = kind
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		now := time.Now().UTC()
		if err := graphstore.Write(ctx, tx, []graphstore.Node{{
			Kind: refs.BlockNodeKind, ID: ghost, Supertag: refs.BlockSupertag,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: now, MadeBy: censusWriter, SourceEvent: graphstore.NoEvent,
		}}, []graphstore.Tuple{{
			FromKind: refs.BlockNodeKind, FromID: ghost, Kind: graphstore.TuplePartOf,
			ToKind: "artifact", ToID: seeded.document.refKey, At: now, Who: censusWriter,
			SourceEvent: graphstore.NoEvent, Asserted: true,
		}}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}})
	if err != nil {
		t.Fatalf("take the store census with a tuple appended between its reads: %v", err)
	}
	if committedAfter != "comment" {
		t.Fatalf("the census's hook first ran after kind %q, want after comment, its first read", committedAfter)
	}
	after := highestTuple(t, database)
	if after <= before {
		t.Fatalf("the tuple log ends at %d after the write and ended at %d before it: the write appended no tuple, so it proves nothing", after, before)
	}
	t.Logf("the log ended at seq %d when the census began, and a write committed after the census read kind %s appended up to seq %d",
		before, committedAfter, after)
	if report.ReadSeq != before {
		t.Fatalf("the census records read sequence %d, want %d, the end of the log its snapshot held, below the %d the write committed during it appended",
			report.ReadSeq, before, after)
	}
	var printed strings.Builder
	report.Write(&printed)
	summary := "census: store rows_checked=" + pgmigrate.Thousands(report.Rows()) + " differences=" +
		pgmigrate.Thousands(report.Differences()) + " read_seq=" + strconv.FormatInt(before, 10) + "\n"
	if !strings.Contains(printed.String(), summary) {
		t.Fatalf("the census printed no line %q:\n%s", summary, printed.String())
	}
	t.Logf("the census records read sequence %d and prints %q", report.ReadSeq, strings.TrimSuffix(summary, "\n"))
}

// highestTuple is the last sequence the tuple log holds, read on the pool outside any census.
func highestTuple(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var highest int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(seq), 0) from graph_tuples`).Scan(&highest); err != nil {
		t.Fatalf("read the end of the tuple log: %v", err)
	}
	return highest
}
