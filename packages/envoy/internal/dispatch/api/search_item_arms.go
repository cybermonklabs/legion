package api

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The arms by which a reader of search_items finds the rows whose vector matches a tsquery through
// an index (search's count and condition words, the related-item check's posts). A row's vector is
// read from the row, a GIN of search_items, or from its owner's search chunks
// (migrations 20261221070000, 20261223041226, 20261223061500): a document's row and an item's over
// store.SearchItemsRowLexemeBound hold an empty search, and their lexemes are matched from their
// chunks. Exactly one arm takes each row:
//
//   - the row arm, an item whose row's vector is not empty, and an item whose row holds no word and
//     that has neither a chunk state nor an owed row. Until store.SearchItemsSmallForm holds it
//     reads search_items_search, as the release before does; once it holds, the small items'
//     partial GIN, which holds an item's row within the bound alone.
//   - D1's reader, a document whatever its row holds (documentSearchMatching): from its complete
//     chunk state, and from its document_search row while it has no state as new as that row, as a
//     document the release before wrote whole and D1's fill has not reached.
//   - the chunk arm, an item with a complete state and no owed row whose row is empty, or over the
//     bound once the partial GIN serves: its state's chunks hold its vector (itemSearchMatching).
//   - the owed arm, an item with an owed row whose row is empty, or over the bound once the partial
//     GIN serves: it is tested on the vector its row is read by (store.SearchItemVector), its latest
//     owed row's.
//
// An item over the bound has a state or an owed row from its first write by this release or the
// one before (search_items_chunk_owed), and the item fill owes the ones stored before; that is
// why the partial GIN serves only once the fill is done, and why an item whose row the release
// before wrote whole is the row arm's until then.

// searchItemsRowBound is store.SearchItemsRowLexemeBound as a literal of a statement's text: the
// planner reads the partial GIN only where the statement's own predicate implies the index's.
var searchItemsRowBound = strconv.Itoa(store.SearchItemsRowLexemeBound)

// searchItemKinds is the kinds of search_items but documents, written out so that a read of their
// owed rows or states by kind reads those tables' keys: no index answers `kind <> 'document'`.
const searchItemKinds = `('issue', 'comment', 'ask', 'message')`

// searchItemUnowed is the test that the search_items row s's item has neither an owed row nor a
// chunk state, so its row's own vector is its vector.
const searchItemUnowed = `not exists (select from search_chunk_owed o where o.kind = s.kind and o.id = s.id)
     and not exists (select from search_chunk_state st where st.kind = s.kind and st.id = s.id)`

// searchItemsOwed is the relation (kind, id) of each item of kinds, a list of SQL literals, that
// has an owed row, once: its latest owed row, so that no sort of every owed row picks the owners
// out.
func searchItemsOwed(kinds string) string {
	return `(select o.kind, o.id from search_chunk_owed o
     where o.kind in ` + kinds + `
       and not exists (select from search_chunk_owed n where n.kind = o.kind and n.id = o.id and n.seq > o.seq))`
}

// searchItemByKey is the FROM item of the search_items row, aliased s, of the owner the relation
// owner names (its kind and id), read by its key once for each owner: a lateral with an offset,
// which the planner never makes a hash or a merge join, so no reader reads search_items whole to
// join it to its owners. Its ctid is the row's own.
func searchItemByKey(owner string) string {
	return `cross join lateral (select s.*, s.ctid from search_items s where s.kind = ` + owner + `.kind and s.id = ` + owner + `.id offset 0) s`
}

// searchItemRowArm is the row arm's test of a row s of search_items against the tsquery q, an
// expression of no column of the statement's FROM list: through search_items_search where small
// is false, through the small items' partial GIN where it holds, its predicate written out. A query
// whose querytree is T matches a row that holds no word, which the row arm takes only for an item
// none of the other arms takes; any other query matches no such row.
func searchItemRowArm(q string, small bool) string {
	within := ""
	if small {
		within = ` and length(s.search) <= ` + searchItemsRowBound
	}
	return `s.kind <> 'document'` + within + ` and s.search @@ ` + q + `
     and (querytree(` + q + `) <> 'T' or length(s.search) > 0 or ` + searchItemUnowed + `)`
}

// searchItemChunkedRow is the test that the item row s is read from its chunks or its owed rows:
// its search is empty, or, once the partial GIN serves, over the bound.
func searchItemChunkedRow() string {
	return `(length(s.search) = 0 or ` + store.SearchItemsSmallForm + ` and length(s.search) > ` + searchItemsRowBound + `)`
}

// searchItemsChunkedMatching is the relation (kind, id, owed) of the owners that D1's reader, the
// chunk arm or the owed arm may take for the tsquery q: each document whose read vector q matches,
// each item whose complete state's chunks match q and that has no owed row, and each item that has
// an owed row (owed). A reader joins each to its search_items row s and keeps it where
// searchItemChunkedArm holds.
func searchItemsChunkedMatching(q string) string {
	return `(select 'document'::text as kind, d.artifact_id::text as id, false as owed from ` + documentSearchMatching(q) + ` d
  union all
  select c.kind, c.id, false from ` + itemSearchMatching(q) + ` c
   where not exists (select from search_chunk_owed o where o.kind = c.kind and o.id = c.id)
  union all
  select o.kind, o.id, true from ` + searchItemsOwed(searchItemKinds) + ` o)`
}

// searchItemChunkedArm is the test of an owner m of searchItemsChunkedMatching, joined to its row
// s, that its arm takes it and its vector matches q: a document always, D1's reader having matched
// it; an item only where its row is read from its chunks (searchItemChunkedRow), and an owed one
// where the vector its row is read by matches q.
func searchItemChunkedArm(q string) string {
	return `(m.kind = 'document' or ` + searchItemChunkedRow() + ` and (not m.owed or ` + store.SearchItemVector("s") + ` @@ ` + q + `))`
}

// searchItemArms is the rows of search_items, aliased s, that match the tsquery q, an expression of
// no column of the statement's FROM list, by the arms above, each answering columns of s where its
// match holds between first, conditions on s tested before it (each followed by " and "), and rest,
// conditions on s tested after it (each led by " and "): the row arm in each form, each read only
// where store.SearchItemsSmallForm says so, then D1's reader, the chunk arm and the owed arm.
func searchItemArms(columns, q, first, rest string) string {
	return `select ` + columns + ` from search_items s
   where not ` + store.SearchItemsSmallForm + ` and ` + first + searchItemRowArm(q, false) + rest + `
  union all
  select ` + columns + ` from search_items s
   where ` + store.SearchItemsSmallForm + ` and ` + first + searchItemRowArm(q, true) + rest + `
  union all
  select ` + columns + ` from ` + searchItemsChunkedMatching(q) + ` m
    ` + searchItemByKey("m") + `
   where ` + first + searchItemChunkedArm(q) + rest
}

// searchItemsWordsArms is the statement search_items_words runs for a condition's words
// (searchBM25ConditionCandidates): the kind and ctid of each row of search_items whose vector
// matches $1, by searchItemArms, the count's own arms, to $2 rows; the limit is the union's. It is
// built once, from constants alone: the words function runs the text it is handed, and no request
// value is ever part of it, only bound as $1 and $2.
var searchItemsWordsArms = searchItemArms("s.kind, s.ctid", "$1", "", "") + `
  limit $2`

// searchItemPostHits is the related-item check's post arms (relatedCoordination's post_hits): the
// kind and id of each comment, ask and message of the check's project ($2) whose vector holds the
// lexeme of a row w of term_weights, with that row's order and weight and whether the query holds
// it, once store.SearchItemsSmallForm holds (relatedPostsIndexed). The row arm probes the small
// items' partial GIN once a lexeme inside the project. The chunk arm probes the item chunk GIN once
// a lexeme inside the project: a lexeme lies in one bucket, so a chunk its owner's complete state
// names by digest holds it exactly when the state's vector does. The owed arm tests each post of
// the project with an owed row on the vector its row is read by.
func searchItemPostHits() string {
	const posts = `('comment', 'ask', 'message')`
	inQuery := `(select q.tsq from q) @> w.tq`
	return `select s.kind, s.id, w.ord, w.idf, ` + inQuery + ` as in_q
    from term_weights w
    join search_items s on s.kind in ` + posts + ` and s.kind <> 'document' and length(s.search) <= ` + searchItemsRowBound + `
     and s.search @@ w.tq and ` + searchOneProject.of("s.project_key") + `
  union all
  select c.kind, c.id, w.ord, w.idf, ` + inQuery + `
    from term_weights w
    join search_chunks c on c.kind in ` + posts + ` and c.kind <> 'document' and ` + searchOneProject.of("c.project_key") + `
     and c.lexemes @@ w.tq
    join search_chunk_state st on st.kind = c.kind and st.id = c.id and st.buckets = c.buckets and st.digests[c.bucket + 1] = c.digest
    ` + searchItemByKey("c") + `
   where not exists (select from search_chunk_owed o where o.kind = c.kind and o.id = c.id)
     and ` + searchItemChunkedRow() + `
  union all
  select s.kind, s.id, w.ord, w.idf, ` + inQuery + `
    from ` + searchItemsOwed(posts) + ` o
    ` + searchItemByKey("o") + `
    cross join lateral (select ` + store.SearchItemVector("s") + ` as vector offset 0) v
    join term_weights w on v.vector @@ w.tq
   where ` + searchOneProject.of("s.project_key") + ` and ` + searchItemChunkedRow()
}
