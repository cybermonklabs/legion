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

// meaningGraphsRecheck is how long a process that read the binary graphs not built yet waits
// before it reads the catalog again (meaningWalkNow), and so the bound on how long after both
// become valid a process still starts a float statement: within the minute the build's own
// tries are apart (SearchIndexBuildRetry), at one read of the catalog every 30 s per process
// while the build runs (TestTheMeaningArmsWalkTheBinaryGraphsWithinTheRecheckOfTheirBuild).
const meaningGraphsRecheck = 30 * time.Second

// meaningGraphsRead is what a process last read of the binary graphs: built, set once a read finds
// both valid and never cleared, and readAt, the time of the last read on the server's clock in
// Unix nanoseconds, zero before the first.
type meaningGraphsRead struct {
	built  atomic.Bool
	readAt atomic.Int64
}

// meaningWalkNow is the walk a meaning statement of the present takes: meaningWalkBinary once this
// process has read both binary graphs valid (store.MeaningIndexesReady), and meaningWalkFloat
// until then. The read is the catalog's, cached in the process: pg_index's validity, which CREATE
// INDEX CONCURRENTLY sets as its last step, is the one record of the graphs every process reads
// alike, whichever process or killed process's backend built them, where a flag the building
// process set would reach no other process and a notification would hold a listening connection
// in every process for a change each database sees once. While the graphs are not built a process
// reads it at most once every meaningGraphsRecheck, on the first statement past that time, so the
// build, which takes far longer at production's size, adds no statement to nearly every search;
// once they are built it reads it no more, since nothing drops a graph at run time, as
// searchIndexesReady holds of the search indexes. A process restarted while they build reads at
// its first meaning statement. Of two statements past the interval at once, the one that wins the
// compare-and-swap reads, and the other keeps the float walk for itself. A read that fails is
// logged, takes the float walk and is tried again after the interval. Its connection is the pool's
// own, so the caller holds none (beginMeaningScan opens the statement's transaction after).
func (s *server) meaningWalkNow(ctx context.Context) meaningWalk {
	if s.meaningGraphs.built.Load() {
		return meaningWalkBinary
	}
	now := s.clock().Now().UnixNano()
	last := s.meaningGraphs.readAt.Load()
	if last != 0 && now-last < int64(meaningGraphsRecheck) {
		return meaningWalkFloat
	}
	if !s.meaningGraphs.readAt.CompareAndSwap(last, now) {
		return meaningWalkFloat
	}
	ready, err := s.deps.Store.MeaningIndexesReady(ctx)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: reading whether the binary meaning graphs are built failed; this meaning statement walks the float graph", "error", err)
		return meaningWalkFloat
	}
	if !ready {
		return meaningWalkFloat
	}
	s.meaningGraphs.built.Store(true)
	return meaningWalkBinary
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
// it scores every one of them by exact cosine. The candidates are the depth nearest of them by
// that cosine, so the floor, the item fold and the arm's rank read the cosine as the float walk
// gave it. The pool is wider than the depth because the binary key's order is not the cosine's:
// store.MeaningGraphPool gives the recall each pool measured, and the fixed real-model recall test
// holds it (TestMeaningRecallOnFixedRealModelVectors).
//
// A walk can stop short of the pool: filters reject windows as it reads, and windows whose bits
// are equal can leave the graph's walk exhausted before it. name_walk_full counts the walk once,
// and a walk that stopped short gives its place to an exact sort of the same eligible windows by
// cosine, `+ 0` keeping any index from serving that order. Each branch is gated by that count, an
// uncorrelated subquery Postgres runs once, so a full walk reads nothing of the exact branch
// (TestMeaningFullBinaryWalkRescoresByExactCosine).
func searchMeaningBinaryCandidates(name, columns, source string, pool, depth int, vector string) string {
	walk, full, rescored := name+"_walk", name+"_walk_full", name+"_rescored"
	walked, kept := strconv.Itoa(pool), strconv.Itoa(depth)
	return walk + ` as materialized (
  select ` + columns + `, e.ctid as embedding_row` + source + `
   order by ` + store.MeaningGraphOrder("e.embedding", vector) + `
   limit ` + walked + `
),
` + full + ` as materialized (
  select count(*) = ` + walked + ` as complete from ` + walk + `
),
` + rescored + ` as materialized (
  select w.*, (select v.embedding <=> ` + vector + ` from embeddings v where v.ctid = w.embedding_row) as distance
    from ` + walk + ` w
   where (select complete from ` + full + `)
),
` + name + `_candidates as (
 (select * from ` + rescored + ` order by distance + 0 limit ` + kept + `)
  union all
 (select ` + columns + `, e.ctid as embedding_row, e.embedding <=> ` + vector + ` as distance` + source + `
     and not (select complete from ` + full + `)
   order by (e.embedding <=> ` + vector + `) + 0
   limit ` + kept + `)
),
`
}
