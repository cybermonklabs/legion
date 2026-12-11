package api

import (
	"context"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// The vector set each meaning read names (dispatch://INFRA-5538, RC4 and RC7, the plan's
// "Readers"). A search and a related-item check take one snapshot of the process's sets
// (searchSnapshot) before they embed their query, and that snapshot decides the embedder, the
// statement and the floor, so no request mixes two sets. A blocks read takes a snapshot of its
// own (blockEmbeddingStates), so a block reads embedded in the set a search would read now.
// The embeddings store's set is read by main's statements, byte for byte; a set of the new store
// is read by the same builders, rendered for it here.

// searchEmbeddingsStore is the embeddings store's set as the meaning statements render it: main's
// texts, which name no set, whatever the id of the set's catalog row.
var searchEmbeddingsStore = vectorsets.Set{Store: vectorsets.EmbeddingsStore}

// searchSnapshot is one request's snapshot of the process's vector sets (vectorsets.Sets.Snapshot):
// the set its meaning statements read, the embedder that embeds its query, and the set's floor.
// ok is false where no embedder is configured for the set search reads, or the process registered
// no set, and the request then searches by keywords alone.
func (s *server) searchSnapshot() (read vectorsets.Snapshot, ok bool) {
	if s.deps.VectorSets == nil {
		return vectorsets.Snapshot{}, false
	}
	read = s.deps.VectorSets.Snapshot()
	return read, read.Embedder != nil
}

// blockEmbeddingStates is refs.BlockEmbeddingStates over the set search reads now (searchSnapshot),
// so a block reads embedded in the set a search of it reads: the embeddings store's set, read in
// main's words, for a process with no set of the new store to read, or none at all. It reads
// through q: the pool, or the transaction a read takes its item's other rows in (itemBlocks).
func (s *server) blockEmbeddingStates(ctx context.Context, q store.Queryer, kind, ownerKey string) (map[string]string, error) {
	// The snapshot's ok is left aside: a block reads embedded in the set search reads whether or
	// not that set has an embedder to embed a query with.
	var setID int64
	if read, _ := s.searchSnapshot(); read.Set.Store == vectorsets.SetRowsStore {
		setID = read.Set.ID
	}
	return refs.BlockEmbeddingStates(ctx, q, setID, kind, ownerKey)
}

// meaningSetFrom is the from item of a meaning arm's read of set's rows under alias: main's
// `from embeddings e` for the embeddings store's set, and `from embedding_set_rows e` for a set of
// the new store, whose rows meaningSetMatch holds to the set.
func meaningSetFrom(set vectorsets.Set, alias string) string {
	if set.Store == vectorsets.SetRowsStore {
		return "from embedding_set_rows " + alias
	}
	return "from embeddings " + alias
}

// meaningSetMatch is the predicate that holds a meaning arm's read under alias to set's vectors of
// the query's embedder, whose identity the statement binds at the parameter identity (`$11`).
// For the embeddings store's set, whose rows hold the vectors of every model, it is main's
// `e.model = $11`. For a set of the new store it is the set's id as a literal, from which the
// planner proves the predicate of each of the set's partial indexes (vectorsets.IndexStatements),
// and the parameter compared with the set's identity as a literal in place of a model column the
// set's rows do not have: the parameter keeps its type and its number, so the statement binds what
// main's binds, and a query that another embedder embedded matches no row of the set.
//
// The set's predicate also holds `embedded_hash is not null`, which selects no other row: every
// caller reads beside `embedding is not null`, and no writer gives a row of embedding_set_rows a
// vector without its hash (embedqueue's set-row write sets both; settledSetRowNothingToEmbed sets a
// hash with no vector). It gives the planner main's estimate. main's `e.model = $11` is null on
// the same rows as the vector, and the planner multiplies the two; without a second such column,
// a set's estimate of a kind's rows with a vector is that factor higher, and on a set as covered
// as dispatch-seed's (28% of its rows) the planner read every artifact before the set's rows,
// 1,200 buffers of document_search where main's statement read 222
// (TestSearchReadsNoMoreBuffersThanMain, cc-reads).
func meaningSetMatch(set vectorsets.Set, alias, identity string) string {
	if set.Store == vectorsets.SetRowsStore {
		return alias + ".set_id = " + strconv.FormatInt(set.ID, 10) + " and " + alias + ".embedded_hash is not null and " +
			identity + "::text = " + store.QuoteLiteral(set.Identity)
	}
	return alias + ".model = " + identity
}

// meaningSetRows is the predicate, with the `and` that opens it, that holds a read under alias of
// set's window rows that reads no vector (the own-window count of searchOwnWindowLeg) to set's
// rows: none for the embeddings store's set, whose count main writes over the windows of every
// model, and for a set of the new store the set's id as a literal, which beside the window's kind
// and owner key completes embedding_set_rows_window_owner's key. A count of windows counts each
// one whatever its vector, as main's counts every model's, so it holds no other part of
// meaningSetMatch's predicate.
func meaningSetRows(set vectorsets.Set, alias string) string {
	if set.Store == vectorsets.SetRowsStore {
		return " and " + alias + ".set_id = " + strconv.FormatInt(set.ID, 10)
	}
	return ""
}

// meaningSetDistance is the cosine distance from the stored vector under alias to the query vector
// query (`$9::vector`), by which every meaning arm orders its candidates: main's
// `e.embedding <=> $9::vector` for the embeddings store's set, and for a set of the new store the
// expression the set's HNSW index holds, which the planner reads that index by
// (vectorsets.OrderExpression).
func meaningSetDistance(set vectorsets.Set, alias, query string) string {
	return vectorsets.OrderExpression(set, alias+".embedding", query)
}

// searchSetStatements is the meaning statements of one set of the new store: each set of kinds'
// (searchKinds.statementsOf) and the related-item check's (relatedMeaningStatementsOf). Each is
// built once, on the first search or check that reads the set and asks for it, and kept for the
// life of the process, as the embeddings store's statements are (searchStatementsByKinds, and the
// check's statements over the embeddings store's set): a catalog row never changes the id, the
// identity or the size its statements name.
type searchSetStatements struct {
	kinds       [int(searchNoKind) + 1]searchStatements
	relatedOnce sync.Once
	related     relatedMeaningStatements
}

// searchSetStatementsBySet is the statements of every set of the new store this process has read,
// keyed by the whole catalog row rather than its id alone, since a test binary reads the sets of
// many databases, whose ids repeat. It is a sync.Map, whose load takes no lock: every search and
// every related-item check of a set of the new store reads it, and only the first of them writes.
var searchSetStatementsBySet sync.Map // map[vectorsets.Set]*searchSetStatements

// searchSetStatementsOf is set's entry of searchSetStatementsBySet, made empty the first time it is
// asked for; each statement of it is built on its own first ask.
func searchSetStatementsOf(set vectorsets.Set) *searchSetStatements {
	if own, held := searchSetStatementsBySet.Load(set); held {
		return own.(*searchSetStatements)
	}
	own, _ := searchSetStatementsBySet.LoadOrStore(set, &searchSetStatements{})
	return own.(*searchSetStatements)
}
