package store

import (
	"context"
	"fmt"
	"slices"
)

// The binary meaning graphs are two HNSW indexes of embeddings, one for the vectors of the comment
// windows (comment_block) and one for those of the document windows (document_block), each over
// the sign bit of every dimension of its vectors, compared by Hamming distance. The comment and
// document arms of a meaning statement of the present walk them once both are built, and rescore
// the windows a walk takes by exact cosine (api's searchMeaningBinaryCandidates). Those two kinds
// hold most of embeddings' vectors: in production, 1.06 million comment windows and about 2.7
// million document windows, where their arms otherwise read every vector of the kind or walk
// embeddings_cosine, the float graph of every kind's vectors. A key is 192 bytes where a vector is
// 6,144. The issue, ask and message arms keep the float graph of their own kind's vectors alone
// (migrations 20261206023335 to 20261206023337), as does a search at a past time for every arm.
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
// key and distance, which both the indexes (meaningIndexDefinition) and every walk of them (api's
// searchMeaningBinaryCandidatesFor) are made from, so a change of the graphs' type is an edit
// here.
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

// meaningIndexMaintenanceWorkMem is the maintenance_work_mem each binary graph builds under, in
// place of pgmigrate.IndexBuildMaintenanceWorkMem's 1 GB, which every other build keeps. pgvector
// builds an HNSW graph in memory and goes on inserting row by row on disk once the graph passes
// maintenance_work_mem: at 1 GB the document windows' graph of 1,024-bit keys filled it after
// 1.27 million of 2.68 million rows, and the build took 39 minutes. The session's own setting
// raises the runner's (pgmigrate.Locking.ExecNonTransactional takes the larger of the two), so
// BuildSearchIndexes sets it on its connection for these builds alone.
const meaningIndexMaintenanceWorkMem = "2GB"

// meaningIndexes are the two binary graphs, in the order BuildSearchIndexes builds them after
// searchIndexes: the comment windows' first, the smaller kind.
var meaningIndexes = []SearchIndex{
	meaningIndex("comment_block"),
	meaningIndex("document_block"),
}

// meaningIndex is the binary graph of kind's vectors, embeddings_hamming_<kind>, partial on kind
// and on a vector being there, the predicate each walk of it repeats as literals so a generic plan
// proves it too. Its build is CREATE INDEX CONCURRENTLY, as every one of searchIndexes is, with
// pgvector's HNSW defaults (m 16, ef_construction 64).
func meaningIndex(kind string) SearchIndex {
	name := "embeddings_hamming_" + kind
	return SearchIndex{Name: name, Statement: concurrentCreate + name + "\n    " + meaningIndexDefinition(kind) + ";"}
}

// meaningIndexDefinition is what follows a binary graph's name in its CREATE INDEX: its table, its
// method, its key and operator class, and its partial predicate.
func meaningIndexDefinition(kind string) string {
	return "on embeddings using hnsw ((" + meaningGraphKey("embedding") + ") " + meaningGraphOps + ")\n    where kind = '" + kind + "' and embedding is not null"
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
