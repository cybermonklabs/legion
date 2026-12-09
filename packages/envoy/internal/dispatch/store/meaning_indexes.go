package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The binary meaning graphs are two HNSW indexes of embeddings, one for the vectors of the comment
// windows (comment_block) and one for those of the document windows (document_block), each over
// the sign bit of every dimension of its vectors, compared by Hamming distance. The comment and
// document arms of a meaning statement of the present walk them once both are built, and rescore
// the windows a walk takes by exact cosine (api's searchMeaningBinaryCandidates). Those two kinds
// hold most of embeddings' vectors: in production, 1.06 million comment windows and about 2.7
// million document windows, where their arms otherwise read every vector of the kind or walk
// embeddings_cosine, the float graph of every kind's vectors. A key in the graph is 192 bytes
// where a vector is 6,144, but the key is an expression of the vector, so a walk still reads the
// vector of every window it returns, to compute that window's key, and the rescore reads it again
// (api's searchMeaningBinaryCandidates says how). The issue, ask and message arms keep the float
// graph of their own kind's vectors alone (migrations 20261206023335 to 20261206023337), as does a
// search at a past time for every arm.
//
// They are built where the search indexes are, after the boot's migrations (BuildSearchIndexes),
// one at a time after the last of searchIndexes, and not by a migration: each build reads every
// vector of its kind, which at production's size is about 23 GB for the two, and the boot builds
// before it serves only where the table is small (cmd/dispatch/startup_search_indexes.go). A
// search of the present waits for none of them: SearchIndexesReady reads searchIndexes alone, and
// MeaningIndexesReady reads these two, on which api's meaning statements choose their comment and
// document arms (api's meaningWalkNow).

// meaningGraphKey is the value each binary graph indexes for embedding, an expression of a
// vector(1536) (embeddings.embedding, migration 0072): the sign bit of each of its dimensions.
// meaningGraphKey, meaningGraphOps and MeaningGraphOrder are the one definition of the graphs'
// key and distance, which both the indexes (meaningIndex) and every walk of them (api's
// searchMeaningBinaryCandidates) are made from, so a change of the graphs' type is an edit here.
func meaningGraphKey(embedding string) string {
	return "binary_quantize(" + embedding + ")::bit(1536)"
}

// meaningGraphOps is the operator class each binary graph indexes its key with: Hamming distance,
// the `<~>` that MeaningGraphOrder orders by.
const meaningGraphOps = "bit_hamming_ops"

// MeaningGraphOrder is the order a walk of a binary graph sorts by: the Hamming distance between
// the key of embedding, a reference to embeddings.embedding, and the key of vector, the query's
// own vector. A graph serves that order only where vector is one value for the whole scan, a
// bound parameter, and where the walk repeats the graph's partial predicate.
func MeaningGraphOrder(embedding, vector string) string {
	return meaningGraphKey(embedding) + " <~> " + meaningGraphKey(vector)
}

// MeaningGraphPool is how many windows a walk of a binary graph takes, nearest by Hamming
// distance, every one of which the walk's arm rescores by exact cosine before it keeps its window
// depth (api's searchMeaningBinaryCandidates). Measured with Cohere embed v3 vectors as 1,024-bit
// keys, recall@100 against the exact cosine order: a pool of 1,000 windows held 0.942 on a corpus
// of 1.1 million vectors and 0.945 to 0.963 on one of 2.7 million; a pool of 2,000 held 0.973 to
// 0.983, at about 74 ms a walk warm; ef_search changed neither.
const MeaningGraphPool = 2000

// meaningGraphElementBytes is the maintenance_work_mem one row of a binary graph takes while
// pgvector builds the graph in memory, which it does until the graph passes maintenance_work_mem
// and then goes on inserting row by row on disk, far slower: at 1 GB the document windows' graph
// of 1,024-bit keys filled it after 1.27 million of 2.68 million rows, and its build took 39
// minutes. 907 bytes a row for a bit(1536) key, under pgvector's HNSW defaults and no parallel
// maintenance worker, measured on pgvector 0.8.7 by building such a graph over 200,000 random
// unit vectors and reading the NOTICE pgvector raises once the graph outgrows the setting ("hnsw
// graph no longer fits into maintenance_work_mem after N tuples"): under 32 MB it fit 37,011
// rows, under 64 MB 74,017 and under 128 MB 148,057, each 906.5 to 906.7 bytes a row, and the
// setting's growth over the rows' growth is the same, so the graph has no fixed part; under 1 GB
// the 200,000 rows raised no NOTICE. A build of production's size holds the same rate: under 1 GB
// a document windows' graph of 2.7 million bit(1536) keys raised the NOTICE after 1.18 million
// rows, about 910 bytes a row, and took 54 min 49 s, and under 3 GB it fit and took 14 min 9 s;
// the comment windows' 1.06 million fit in 1 GB, in 5 min 52 s (pgvector 0.8.7, PostgreSQL 18.6).
// The 1,024-bit keys' 1.27 million rows a GB are 845 bytes a row, the 64 bytes a key less.
const meaningGraphElementBytes = 907

// meaningGraphMemoryFloor and meaningGraphMemoryCeiling bound the maintenance_work_mem a binary
// graph builds under (meaningGraphBuildMemory). The floor is pgmigrate.IndexBuildMaintenanceWorkMem,
// 1 GB, which the runner gives any build that asks for less (pgmigrate.Locking.ExecNonTransactional
// takes the larger of the two). The ceiling, 8 GB, is what one build may take of the database
// server's memory: BuildSearchIndexes runs one build at a time under SearchIndexLockKey. It holds
// 6.3 million rows with meaningGraphBuildMemory's headroom, more than twice production's document
// windows, and 9.5 million without it; a kind past that builds its last rows on disk.
const (
	meaningGraphMemoryFloor   = 1 << 30
	meaningGraphMemoryCeiling = 8 << 30
)

// meaningGraphBuildMemory is the maintenance_work_mem a binary graph of rows rows builds under, at
// elementBytes a row: the rows' bytes and half as much again, for the rows written between the
// count and the build's scan and for a measurement off by a little, floored at
// meaningGraphMemoryFloor and capped at meaningGraphMemoryCeiling, in whole megabytes. At
// meaningGraphElementBytes, production's 1.06 million comment windows build under 1376 MB and its
// 2.68 million document windows under 3478 MB, where 2 GB holds 2.37 million rows.
func meaningGraphBuildMemory(rows, elementBytes int64) string {
	bytes := min(max(rows*elementBytes*3/2, meaningGraphMemoryFloor), meaningGraphMemoryCeiling)
	return strconv.FormatInt((bytes+1<<20-1)>>20, 10) + "MB"
}

// meaningGraphBuildMemoryOf is how BuildSearchIndexes sizes the build of each binary graph
// (meaningIndexGroup), at elementBytes a row: it counts the rows the graph will hold, those of its
// kind that have a vector, on the build's connection, and sizes the build from them
// (meaningGraphBuildMemory). The count reads the kind's rows and none of their vectors, which the
// build then reads every one of.
func meaningGraphBuildMemoryOf(elementBytes int64) func(context.Context, *pgx.Conn, SearchIndex) (string, int64, error) {
	return func(ctx context.Context, conn *pgx.Conn, index SearchIndex) (string, int64, error) {
		var rows int64
		if err := conn.QueryRow(ctx, `select count(*) from embeddings where kind = $1 and embedding is not null`,
			strings.TrimPrefix(index.Name, meaningIndexPrefix)).Scan(&rows); err != nil {
			return "", 0, fmt.Errorf("count the rows of %s: %w", index.Name, err)
		}
		return meaningGraphBuildMemory(rows, elementBytes), rows, nil
	}
}

// meaningIndexes are the two binary graphs, in the order BuildSearchIndexes builds them after
// searchIndexes: the comment windows' first, the smaller kind.
var meaningIndexes = []SearchIndex{
	meaningIndex("comment_block"),
	meaningIndex("document_block"),
}

// meaningIndexPrefix is how the name of each binary graph begins, before the kind of the vectors
// it holds (meaningIndex), which its build's count reads off the name (meaningGraphBuildMemoryOf).
const meaningIndexPrefix = "embeddings_hamming_"

// meaningIndex is the binary graph of kind's vectors, embeddings_hamming_<kind>, partial on kind
// and on a vector being there, the predicate each walk of it repeats as literals so a generic plan
// proves it too. Its definition is its table, its method, its key and operator class, and that
// predicate. Its build is CREATE INDEX CONCURRENTLY, as every one of searchIndexes is, with
// pgvector's HNSW defaults (m 16, ef_construction 64).
func meaningIndex(kind string) SearchIndex {
	return SearchIndex{Name: meaningIndexPrefix + kind,
		definition: "on embeddings using hnsw ((" + meaningGraphKey("embedding") + ") " + meaningGraphOps + ")\n    where kind = '" + kind + "' and embedding is not null"}
}

// MeaningIndexes is every binary graph BuildSearchIndexes builds, in the order it builds them, for
// dispatch-seed, which drops them before its writes of vectors and builds them after
// (SearchIndex.InTransaction), and for the harnesses and tests that name them (storetest's
// template, which a change to one of them must move).
func MeaningIndexes() []SearchIndex {
	return slices.Clone(meaningIndexes)
}

// MeaningIndexesReady reads, in one statement of the catalog, whether both binary graphs exist on
// embeddings, valid, ready and live, which is when a meaning statement of the present walks them
// (api's meaningWalkNow).
func (s *Store) MeaningIndexesReady(ctx context.Context) (bool, error) {
	return s.indexesReady(ctx, meaningIndexGroup, "the binary meaning graphs")
}

// EmbeddingsSize is pg_total_relation_size of embeddings: its heap, its TOAST and every index it
// has, in bytes, which the boot reads beside SearchItemsSize to decide whether it builds the
// binary graphs before it serves (cmd/dispatch's searchIndexSyncLimit).
func (s *Store) EmbeddingsSize(ctx context.Context) (int64, error) {
	var size int64
	if err := s.Pool.QueryRow(ctx, `select pg_total_relation_size('embeddings')`).Scan(&size); err != nil {
		return 0, fmt.Errorf("read the size of embeddings: %w", err)
	}
	return size, nil
}
