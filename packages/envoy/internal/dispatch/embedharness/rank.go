package embedharness

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Row is one row of a query's meaning list: one item, at the cosine similarity of the passage of
// it nearest the query. An item is one row however many passages it is embedded in, as the
// meaning arms of search keep each item's nearest window alone.
type Row struct {
	Item
	// Similarity is the cosine similarity of the query's vector and the item's nearest passage.
	Similarity float64
	// Owner is the issue the item stands under, or the project of a document under no issue, as
	// a saved run names it; "" where the item has neither.
	Owner string
	// BlockID is the first block the nearest passage covers, "" for an issue, which is embedded
	// whole.
	BlockID string
	// UpdatedAt is the time search orders rows of one score by, newest first: set on a row read
	// from search's own arms, and zero on a row the harness ranked from vectors of its own.
	UpdatedAt time.Time
}

// compareRows orders two rows of one meaning list as search's arms order a list's rows: the
// nearest first, then the newest where both carry a time, then by id. The kind is last, so that
// rows of two kinds that tie on everything else still have one order.
func compareRows(a, b Row) int {
	if order := cmp.Compare(b.Similarity, a.Similarity); order != 0 {
		return order
	}
	if !a.UpdatedAt.IsZero() && !b.UpdatedAt.IsZero() {
		if order := b.UpdatedAt.Compare(a.UpdatedAt); order != 0 {
			return order
		}
	}
	return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind))
}

// SortRows orders rows as one meaning list across kinds: the nearest first (compareRows).
func SortRows(rows []Row) {
	slices.SortFunc(rows, compareRows)
}

// Cosine is the cosine similarity of a and b, two vectors of one size, neither all zeros.
func Cosine(a, b []float32) (float64, error) {
	if len(a) != len(b) {
		return 0, fmt.Errorf("a vector of %d floats beside one of %d", len(a), len(b))
	}
	var dot, normA, normB float64
	for index, value := range a {
		x, y := float64(value), float64(b[index])
		dot += x * y
		normA += x * x
		normB += y * y
	}
	if normA == 0 || normB == 0 || math.IsNaN(dot) || math.IsInf(dot, 0) {
		return 0, errors.New("a vector that is all zeros or holds a value that is no number")
	}
	return dot / math.Sqrt(normA*normB), nil
}

// unit is vector scaled to length 1, as float64s.
func unit(vector []float32) ([]float64, error) {
	scaled := make([]float64, len(vector))
	var norm float64
	for index, value := range vector {
		scaled[index] = float64(value)
		norm += scaled[index] * scaled[index]
	}
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, errors.New("a vector that is all zeros or holds a value that is no number")
	}
	norm = math.Sqrt(norm)
	for index := range scaled {
		scaled[index] /= norm
	}
	return scaled, nil
}

// RankedQuery is one query as a Ranking ranks for it: its vector, by the candidate that embeds the
// items it is ranked against, and the project its search is narrowed to, "" for every project.
type RankedQuery struct {
	Vector  []float32
	Project string
}

// RankedItem is one item of the sample as a Ranking takes it: the item, the project it belongs to,
// which a query narrowed to a project is held to, and its owner as a saved run names it.
type RankedItem struct {
	Item
	Project string
	Owner   string
}

// Ranking is each query's meaning list over the items added to it: for each query and each kind,
// the items nearest the query, one row an item, kept to the depth search reads a kind to
// (contracts.SearchKindDepth). A row at or above any floor is among them, since the rows at or
// above a floor are the nearest ones, so one Ranking answers the list at every floor.
//
// Add is safe to call from several goroutines.
type Ranking struct {
	queries  [][]float64
	projects []string
	size     int

	mu   sync.Mutex
	tops [][len(Kinds)]top
	// seen is the items one compaction has kept, which every compaction clears and fills again
	// under mu, so that none allocates a set of its own.
	seen map[Item]struct{}
}

// rankingDepth is how many rows of one kind a Ranking keeps for a query: the depth search reads a
// kind's list to.
const rankingDepth = contracts.SearchKindDepth

// top is the rows of one kind kept for one query: at least the rankingDepth nearest added so far,
// and cut, the similarity below which a row can no longer be among them.
type top struct {
	rows []Row
	cut  float64
}

// NewRanking is an empty ranking for queries, whose vectors are all of one size.
func NewRanking(queries []RankedQuery) (*Ranking, error) {
	ranking := &Ranking{
		queries:  make([][]float64, len(queries)),
		projects: make([]string, len(queries)),
		tops:     make([][len(Kinds)]top, len(queries)),
		seen:     make(map[Item]struct{}, 2*rankingDepth),
	}
	for index, query := range queries {
		if index == 0 {
			ranking.size = len(query.Vector)
		}
		if len(query.Vector) != ranking.size || ranking.size == 0 {
			return nil, fmt.Errorf("query %d's vector holds %d floats, and the first query's %d", index, len(query.Vector), ranking.size)
		}
		scaled, err := unit(query.Vector)
		if err != nil {
			return nil, fmt.Errorf("query %d's vector: %w", index, err)
		}
		ranking.queries[index], ranking.projects[index] = scaled, query.Project
		for kind := range ranking.tops[index] {
			ranking.tops[index][kind].cut = math.Inf(-1)
		}
	}
	return ranking, nil
}

// kindIndex is kind's place in Kinds, and false for a kind that is none of them.
func kindIndex(kind string) (int, bool) {
	index := slices.Index(Kinds[:], kind)
	return index, index >= 0
}

// Add ranks item against every query: vectors are the vectors of the item's passages, one for an
// issue and one a window for every other kind, and blocks the first block each passage covers,
// in the same order. For each query, the item's row is at the similarity of its nearest passage.
// A query narrowed to a project takes only the items of that project. An item with no vector is
// in no list. An item added again, as a read of a vector set's rows hands its windows one at a
// time, is still one row, at its nearest passage over every call.
func (r *Ranking) Add(item RankedItem, vectors [][]float32, blocks []string) error {
	kind, known := kindIndex(item.Kind)
	if !known {
		return fmt.Errorf("rank %s %s: not a kind of item", item.Kind, item.ID)
	}
	if len(blocks) != len(vectors) {
		return fmt.Errorf("rank %s %s: %d vectors and %d blocks", item.Kind, item.ID, len(vectors), len(blocks))
	}
	passages := make([][]float64, len(vectors))
	for index, vector := range vectors {
		if len(vector) != r.size {
			return fmt.Errorf("rank %s %s: a vector of %d floats, where the queries' hold %d", item.Kind, item.ID, len(vector), r.size)
		}
		scaled, err := unit(vector)
		if err != nil {
			return fmt.Errorf("rank %s %s: %w", item.Kind, item.ID, err)
		}
		passages[index] = scaled
	}
	if len(passages) == 0 {
		return nil
	}
	type nearest struct {
		query      int
		similarity float64
		passage    int
	}
	found := make([]nearest, 0, len(r.queries))
	for query, vector := range r.queries {
		if project := r.projects[query]; project != "" && project != item.Project {
			continue
		}
		best := nearest{query: query, similarity: math.Inf(-1)}
		for index, passage := range passages {
			var dot float64
			for at, value := range vector {
				dot += value * passage[at]
			}
			if dot > best.similarity {
				best.similarity, best.passage = dot, index
			}
		}
		found = append(found, best)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, best := range found {
		kept := &r.tops[best.query][kind]
		if best.similarity < kept.cut {
			continue
		}
		kept.rows = append(kept.rows, Row{Item: item.Item, Similarity: best.similarity, Owner: item.Owner, BlockID: blocks[best.passage]})
		if len(kept.rows) >= 2*rankingDepth {
			kept.compact(r.seen)
		}
	}
	return nil
}

// compact cuts the kept rows to the rankingDepth nearest items, each at its nearest row, and notes
// the similarity of the last of them, below which no later row can be among the nearest. seen is
// a set of items to work in, which it clears first.
func (t *top) compact(seen map[Item]struct{}) {
	slices.SortFunc(t.rows, compareRows)
	clear(seen)
	t.rows = slices.DeleteFunc(t.rows, func(row Row) bool {
		if _, nearer := seen[row.Item]; nearer {
			return true
		}
		seen[row.Item] = struct{}{}
		return false
	})
	if len(t.rows) > rankingDepth {
		t.rows = t.rows[:rankingDepth]
		t.cut = t.rows[rankingDepth-1].Similarity
	}
}

// Rows is the meaning list of the query at index query: each kind's nearest items, to the depth
// search reads a kind to, as one list across kinds, the nearest first.
func (r *Ranking) Rows(query int) []Row {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rows []Row
	for kind := range r.tops[query] {
		kept := &r.tops[query][kind]
		kept.compact(r.seen)
		rows = append(rows, kept.rows...)
	}
	SortRows(rows)
	return rows
}

// MergeRows is the meaning list that holds the rows of each of lists, the nearest first: the
// list of a setup whose issues one Ranking ranked and whose passages another did.
func MergeRows(lists ...[]Row) []Row {
	var merged []Row
	for _, list := range lists {
		merged = append(merged, list...)
	}
	SortRows(merged)
	return merged
}
