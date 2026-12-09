package api

import (
	"context"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningWalk is which graph the comment and document arms of a meaning statement of the present
// take their candidate windows from. The issue, ask and message arms walk the float graph of their
// own kind's vectors in either (searchMeaningCandidates), and a search at a past time runs
// statements of its own (search_as_of.go), which walk the float graphs in every arm.
type meaningWalk int

const (
	// meaningWalkFloat: the two arms walk embeddings_cosine, the float graph of every kind's
	// vectors, by `e.embedding <=> $9`. These are the statements of the release before the binary
	// graphs, word for word, under its settings (searchMeaningScans[meaningWalkFloat]), which a
	// process runs until both binary graphs are built.
	meaningWalkFloat meaningWalk = iota
	// meaningWalkBinary: the two arms walk their kind's binary graph (store's meaningIndexes) and
	// rescore the windows it gives by exact cosine (searchMeaningBinaryCandidates), under
	// searchMeaningScans[meaningWalkBinary].
	meaningWalkBinary
)

// meaningWalks is every walk, each of which searchKinds.statements builds the meaning statements
// of.
var meaningWalks = [...]meaningWalk{meaningWalkFloat, meaningWalkBinary}

// searchShapeBinary is what a search's shape (noteShape) carries after its meaning statement's
// name where that statement walked the binary graphs: meaning-every+binary, meaning-scoped+binary
// and meaning-joined+binary. A meaning shape without it ran the float statements, which the
// release before named the same way, so one name in the records means one statement whichever
// release ran it.
const searchShapeBinary = "+binary"

// shape is the search_shape of the meaning statement named shape, run over walk.
func (walk meaningWalk) shape(shape string) string {
	if walk == meaningWalkBinary {
		return shape + searchShapeBinary
	}
	return shape
}

// meaningGraphsRecheck is how long a process waits after a read of the binary graphs before it
// reads the catalog again (meaningWalkNow), and so the bound on how long after both become valid a
// process still starts a float statement, and after one is dropped or turns INVALID a binary one:
// within the minute the build's own tries are apart (SearchIndexBuildRetry), at one read of the
// catalog every 30 s per process (TestTheMeaningArmsFollowTheBinaryGraphsWithinTheRecheck).
const meaningGraphsRecheck = 30 * time.Second

// meaningGraphsRead is what a process last read of the binary graphs: built, whether that read
// found both valid, and readAt, the time of the last read on the server's clock in Unix
// nanoseconds, zero before the first.
type meaningGraphsRead struct {
	built  atomic.Bool
	readAt atomic.Int64
}

// meaningWalkNow is the walk a meaning statement of the present takes: meaningWalkBinary while
// this process's last read found both binary graphs valid (store.MeaningIndexesReady), and
// meaningWalkFloat before its first read and while its last found either missing or not valid.
// The read is the catalog's, cached in the process: pg_index's validity, which CREATE INDEX
// CONCURRENTLY sets as its last step and DROP INDEX CONCURRENTLY clears first, is the one record
// of the graphs every process reads alike, whichever process or stopped process's backend built
// them, where a flag the building process set would reach no other process and a notification
// would hold a listening connection in every process for a change each database sees seldom. A
// process reads it at most once every meaningGraphsRecheck, on the first statement past that time,
// in both directions: a graph that a repair drops, or a REINDEX that fails leaves INVALID, returns
// every process to the float statements within the interval, rather than leave each binary walk to
// sort every window of its kind with no graph to walk. So a search pays one read of the catalog in
// 30 s per process, and none on nearly every statement. A process restarted while the graphs build
// reads at its first meaning statement. Of two statements past the interval at once, the one that
// wins the compare-and-swap reads, and the other keeps the last reading's walk. A read that fails
// is logged, keeps the last reading's walk, the float walk before any, and is tried again after the
// interval. Its connection is the pool's own, so the caller holds none (beginMeaningScan opens the
// statement's transaction after).
func (s *server) meaningWalkNow(ctx context.Context) meaningWalk {
	last := meaningWalkFloat
	if s.meaningGraphs.built.Load() {
		last = meaningWalkBinary
	}
	now := s.clock().Now().UnixNano()
	read := s.meaningGraphs.readAt.Load()
	if read != 0 && now-read < int64(meaningGraphsRecheck) {
		return last
	}
	if !s.meaningGraphs.readAt.CompareAndSwap(read, now) {
		return last
	}
	ready, err := s.deps.Store.MeaningIndexesReady(ctx)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: reading whether the binary meaning graphs are built failed; meaning statements keep the walk of the last reading", "error", err, "binary", last == meaningWalkBinary)
		return last
	}
	s.meaningGraphs.built.Store(ready)
	if ready {
		return meaningWalkBinary
	}
	return meaningWalkFloat
}

// searchMeaningBinaryCandidates is a window arm's candidate CTEs over its kind's binary graph,
// ending in name_candidates, the windows the arm then folds to their items. columns and source are
// a select over embeddings e without its distance: source holds the arm's partial-index predicate
// as literals (`e.kind = '<kind>' and e.embedding is not null`, as store's meaningIndexes define
// it), the model, project and visibility tests, and any join they need, all below the walk's
// limit, so another model's, another project's or a hidden item's window takes no place in it.
// vector is the query's vector, a bound parameter, which the graph serves the order of only
// because it is one value for the whole scan. pool is the windows the walk takes,
// store.MeaningGraphPool, and depth the windows the arm keeps of them, searchWindowCandidates.
//
// The walk (name_walk) takes the pool nearest windows by Hamming distance between the keys
// (store.MeaningGraphOrder), materialized, with each window's tuple address (e.ctid) and none of
// its float vector. The graph holds the keys alone, and a key is an expression of the vector, so
// the walk's index scan computes its ORDER BY key for each window it returns and reads that
// window's vector out of TOAST to do so. name_rescored reads each kept window's vector again, by
// its address, which stays valid for the statement's snapshot, so the rescore probes no index of
// embeddings to find the row, and its read of the vector's TOAST finds the pages the walk read;
// it scores every one of them by exact cosine and keeps the depth nearest by that cosine, the
// candidates of a full walk, so the floor, the item fold and the arm's rank read the cosine as the
// float walk gave it. The pool is wider than the depth because the binary key's order is not the
// cosine's: store.MeaningGraphPool gives the recall each pool measured, and the fixed real-model
// recall test holds it (TestMeaningRecallOnFixedRealModelVectors).
//
// A walk can stop short of the pool, and then gives its place to an exact sort by cosine of exact,
// a select of the same eligible windows as source (searchMeaningShortWalk, which counts the walk
// once and gates both the rescored windows and the exact sort on that count), so a full walk reads
// nothing of the exact branch and a short one rescores nothing
// (TestMeaningFullBinaryWalkRescoresByExactCosine). exact is source itself where source's tests on
// the window row narrow the windows, and the arm's joins where source's tests stand in a probe of
// the window's owner, which the sort would run once for each window of the kind
// (searchMeaningDocumentArm).
func searchMeaningBinaryCandidates(name, columns, source, exact string, pool, depth int, vector string) string {
	walk, rescored := name+"_walk", name+"_rescored"
	kept := strconv.Itoa(depth)
	return walk + ` as materialized (
  select ` + columns + `, e.ctid as embedding_row` + source + `
   order by ` + store.MeaningGraphOrder("e.embedding", vector) + `
   limit ` + strconv.Itoa(pool) + `
),
` + rescored + ` as materialized (
  select w.*, (select v.embedding <=> ` + vector + ` from embeddings v where v.ctid = w.embedding_row) as distance
    from ` + walk + ` w
   order by distance
   limit ` + kept + `
),
` + searchMeaningShortWalk{
		name:     name,
		walked:   strconv.Itoa(pool),
		full:     rescored,
		exact:    `select ` + columns + `, e.ctid as embedding_row, e.embedding <=> ` + vector + ` as distance` + exact,
		distance: `e.embedding <=> ` + vector,
		depth:    kept,
	}.ctes()
}
