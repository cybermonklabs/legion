package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/poolguard"
)

// search_items (migration 20261201082431) holds one row for every item the five keyword arms
// search (api/search.go, buildSearchKeywordLegs), and a search of the present reads it through its
// bm25 and GIN indexes (api/search_bm25.go) once the fill has finished. Two writers keep it, and
// only these two: the worker, which takes the queue 20261201082432's triggers fill inside each
// person's write (DrainSearchItemsQueue), and the fill, which walks every item once
// (FillSearchItems). Both write from the same per-kind read (searchItemSources), compute the
// name in Go (SearchNameOfIssue, SearchNameOfDocument), and write through the same upsert.

// SearchNameWords is the one normalization of the name field: the words of text in lower case,
// with each `-`, `_` and `.` read as a space, each run of white space read as one space, and no
// space at either end. Every stored name goes through it (SearchNameOfIssue,
// SearchNameOfDocument), and so must a query's typed name, so that `Infra_Controller` and
// `infra-controller` are the one name `infra controller`.
func SearchNameWords(text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		switch r {
		case '-', '_', '.':
			return true
		}
		return unicode.IsSpace(r)
	})
	return strings.Join(words, " ")
}

// SearchNameOfIssue is an issue's name field: its key and its title, in SearchNameWords' words.
func SearchNameOfIssue(key, title string) string {
	return SearchNameWords(key + " " + title)
}

// SearchNameOfDocument is a document's name field: the words of its name with the name's
// extension left out, then the words of its slug with that same extension left out of its end,
// and the slug's words left out where they are the name's. A slug model.ArtifactSlug made from
// the name spells the extension as its last word (`infra-controller.md` is
// `infra-controller-md`), so a document named for a file and a document named in words give one
// name: SearchNameOfDocument("infra-controller.md", "infra-controller-md") and
// SearchNameOfDocument("Infra_Controller", "infra-controller") are both `infra controller`.
func SearchNameOfDocument(name, slug string) string {
	stem, extension := documentNameExtension(name)
	nameWords := SearchNameWords(stem)
	slugWords := SearchNameWords(slug)
	if extension != "" {
		slugWords = strings.TrimSuffix(slugWords, " "+extension)
	}
	switch {
	case slugWords == "" || slugWords == nameWords:
		return nameWords
	case nameWords == "":
		return slugWords
	}
	return nameWords + " " + slugWords
}

// documentNameExtension splits a document's name at its extension, answering the name before it
// and the extension in lower case, or the whole name and "" where it has none. An extension is
// what follows the name's last `.`: 1 to 10 ASCII letters or digits, at least one of them a
// letter, after a stem that holds a word. So `report.tar.gz` is `report.tar` and `gz`, while
// `v1.2` keeps its `2` (no letter) and `.env` keeps its `env` (no stem).
func documentNameExtension(name string) (stem, extension string) {
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 {
		return name, ""
	}
	candidate := name[dot+1:]
	if len(candidate) == 0 || len(candidate) > 10 {
		return name, ""
	}
	letter := false
	for i := range len(candidate) {
		switch c := candidate[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
			letter = true
		case '0' <= c && c <= '9':
		default:
			return name, ""
		}
	}
	if !letter || SearchNameWords(name[:dot]) == "" {
		return name, ""
	}
	return name[:dot], strings.ToLower(candidate)
}

// searchItemSource is one kind's source: the statement that reads the current row of each of
// its items from the live tables, exactly the rows today's arm of that kind searches, and the
// key the fill walks it by.
//
// The statement answers, in this order: id, project_key, issue_key, author as text, written_at,
// node_kind, node_id, the two parts the name is made of (nameParts), text, and search as text;
// the item's kind is the source's (readSearchItems). A vector's text form reads back as the same
// vector (`::tsvector`), which is how it crosses Go to the upsert without a codec of its own, and
// an author's jsonb does the same.
type searchItemSource struct {
	kind string
	// selected is the select list and the from clause, with no where.
	selected string
	// filter is the predicate every row of the kind meets, "" where the joins alone decide.
	filter string
	// key is the source's primary key, which the fill's keyset walks and the worker reads by,
	// and keyType the type its values compare as: text for an issue's key, uuid for the others,
	// so that the keyset is the order the primary key's index holds.
	key, keyType string
	// nameParts makes the name from the two parts the statement answers; nil is the empty name
	// of a comment, an ask and a message.
	nameParts func(first, second string) string
	// sized is the select list and the from clause of the size of each item's text, for the
	// worker's byte budget (SearchItemsBatchBytes): the key and the octet_length of each column
	// the text is made of, which Postgres reads from a stored value's header without fetching or
	// decompressing it, and for an ask's options and answer the size pg_column_size reads, an
	// estimate of what their text adds.
	sized string

	// byIDsQuery reads the items of the kind whose key is one of $1, for the worker. firstQuery
	// reads the first $1 items of the kind in key order, and afterQuery the $2 items after $1, for
	// the fill. They are two statements rather than one whose predicate tests whether the cursor
	// is empty or the key is past it, so that each one's plan is a range of the primary key's
	// index: an `or` the planner cannot resolve at plan time is no index condition, and a generic
	// plan of that statement would read the kind from its first key in every batch. sizeQuery reads
	// the size of the items whose key is one of $1 (sized). All four are built once, from the parts
	// above, as searchItemSources is (withSearchItemStatements).
	byIDsQuery, firstQuery, afterQuery, sizeQuery string
}

// searchItemSources are the five kinds in the order the fill walks them. Each one's from and where
// are its arm's (api/search.go buildSearchKeywordLegs, searchDocumentKeywordLegIn), each text
// the functions that make the kind's search column today, and each vector the vector today's arm
// of the kind matches, copied as it stands: an issue's, a comment's, an ask's and a message's is
// the item's own search column, and a document's is its document_search vector, the whole vector
// of its latest version's markdown. A document's name and slug are in its text and its name, and
// not in its vector, as they are not in the vector today's arm matches: a vector of the two
// beside the markdown would pass Postgres's 1 MB limit where the markdown's alone does not, and
// search_vector would then keep only the markdown's first half. A strict function is never handed
// a null: a null spec is the empty spec, a null markdown the empty markdown, and a null vector
// the empty vector.
var searchItemSources = withSearchItemStatements([]searchItemSource{
	{
		kind: "issue",
		selected: `
		select i.key, i.project_key, i.key, i.created_by::text, i.created_at, 'issue', i.key,
		       i.key, i.title,
		       search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
		         search_document_text(coalesce(issue_embedding_spec(i.key), '')),
		       coalesce(i.search, ''::tsvector)::text
		  from issues i`,
		key: "i.key", keyType: "text",
		nameParts: SearchNameOfIssue,
		sized: `
		select i.key, octet_length(i.key) + octet_length(i.title) +
		       coalesce((select octet_length(v.markdown) from artifacts a join artifact_versions v on v.artifact_id = a.id
		                  where a.issue_key = i.key and a.is_primary order by v.number desc limit 1), 0)
		  from issues i`,
	},
	{
		kind: "document",
		selected: `
		select a.id::text, a.project_key, a.issue_key, a.created_by::text, d.created_at, 'artifact', a.ref_key,
		       a.name, a.slug,
		       search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(coalesce(v.markdown, '')),
		       coalesce(d.search, ''::tsvector)::text
		  from artifacts a
		  join projects p on p.key = a.project_key
		  join document_search d on d.artifact_id = a.id
		  join artifact_versions v on v.artifact_id = a.id and v.number = d.number`,
		filter: `a.kind = 'doc'`,
		key:    "a.id", keyType: "uuid",
		nameParts: SearchNameOfDocument,
		sized: `
		select a.id::text, octet_length(a.name) + octet_length(a.slug) + coalesce(octet_length(v.markdown), 0)
		  from artifacts a
		  join document_search d on d.artifact_id = a.id
		  join artifact_versions v on v.artifact_id = a.id and v.number = d.number`,
	},
	{
		kind: "comment",
		selected: `
		select c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author::text,
		       coalesce(c.edited_at, c.created_at), 'comment', c.id::text,
		       '', '',
		       search_text(c.body),
		       coalesce(c.search, ''::tsvector)::text
		  from comments c
		  left join issues i on i.key = c.issue_key
		  left join artifacts a on a.id = c.artifact_id`,
		key: "c.id", keyType: "uuid",
		sized: `select c.id::text, coalesce(octet_length(c.body), 0) from comments c`,
	},
	{
		kind: "ask",
		selected: `
		select k.id::text, coalesce(i.project_key, a.project_key), k.issue_key, k.author::text,
		       coalesce(k.edited_at, k.created_at), 'ask', k.id::text,
		       '', '',
		       search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)),
		       coalesce(k.search, ''::tsvector)::text
		  from asks k
		  left join issues i on i.key = k.issue_key
		  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)`,
		key: "k.id", keyType: "uuid",
		sized: `
		select k.id::text, octet_length(k.question) + pg_column_size(k.options) + coalesce(pg_column_size(k.answer), 0)
		  from asks k`,
	},
	{
		kind: "message",
		selected: `
		select m.id::text, i.project_key, m.issue_key, m.author::text,
		       coalesce(m.edited_at, m.created_at), 'message', m.id::text,
		       '', '',
		       search_text(m.body),
		       coalesce(m.search, ''::tsvector)::text
		  from messages m
		  join issues i on i.key = m.issue_key`,
		key: "m.id", keyType: "uuid",
		sized: `select m.id::text, coalesce(octet_length(m.body), 0) from messages m`,
	},
})

// where joins the kind's own filter to predicate.
func (source searchItemSource) where(predicate string) string {
	if source.filter == "" {
		return predicate
	}
	return source.filter + " and " + predicate
}

// withSearchItemStatements sets each source's four statements from its parts and answers the
// sources.
func withSearchItemStatements(sources []searchItemSource) []searchItemSource {
	for at := range sources {
		source := &sources[at]
		byIDs := source.where(source.key + ` = any($1::` + source.keyType + `[])`)
		source.byIDsQuery = source.selected + `
		 where ` + byIDs
		source.sizeQuery = source.sized + `
		 where ` + byIDs
		first := source.selected
		if source.filter != "" {
			first += `
		 where ` + source.filter
		}
		source.firstQuery = first + `
		 order by ` + source.key + `
		 limit $1`
		source.afterQuery = source.selected + `
		 where ` + source.where(source.key+` > $1::`+source.keyType) + `
		 order by ` + source.key + `
		 limit $2`
	}
	return sources
}

// searchItemSourceOf is the source of kind and its place in searchItemSources; the empty kind,
// a fill no batch has moved yet, is the first.
func searchItemSourceOf(kind string) (searchItemSource, int, error) {
	if kind == "" {
		return searchItemSources[0], 0, nil
	}
	at := slices.IndexFunc(searchItemSources, func(source searchItemSource) bool { return source.kind == kind })
	if at < 0 {
		return searchItemSource{}, 0, fmt.Errorf("the search items fill's cursor names kind %q, which no source reads", kind)
	}
	return searchItemSources[at], at, nil
}

// searchItem is one row of search_items as a source read it.
type searchItem struct {
	kind, id                     string
	projectKey, issueKey, author *string
	writtenAt                    time.Time
	nodeKind, nodeID, name, text string
	search                       string
}

// readSearchItems runs one of source's statements and answers its rows, each of source's kind and
// with its name made.
func readSearchItems(ctx context.Context, tx pgx.Tx, source searchItemSource, query string, args ...any) ([]searchItem, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the %s items: %w", source.kind, err)
	}
	defer rows.Close()
	var items []searchItem
	for rows.Next() {
		item := searchItem{kind: source.kind}
		var first, second string
		if err := rows.Scan(&item.id, &item.projectKey, &item.issueKey, &item.author, &item.writtenAt,
			&item.nodeKind, &item.nodeID, &first, &second, &item.text, &item.search); err != nil {
			return nil, fmt.Errorf("read a %s item: %w", source.kind, err)
		}
		if source.nameParts != nil {
			item.name = source.nameParts(first, second)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the %s items: %w", source.kind, err)
	}
	return items, nil
}

// upsertSearchItemsQuery writes a batch of items, one array a column, as one statement. An item
// whose row holds every value already writes nothing - the `where` refuses the update - so a
// worker that reads an item again after a write that changed none of its values (an edit
// that left the text as it was, an artifact's write of a column the row does not hold) and a
// fill that passes an item the worker already wrote leave the row's tuple as it is: every
// rewrite of a row costs an entry in the bm25 indexes on the table.
const upsertSearchItemsQuery = `
	insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
	select u.kind, u.id, u.project_key, u.issue_key, u.author::jsonb, u.written_at, u.node_kind, u.node_id, u.name, u.text,
	       u.search::tsvector
	  from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::text[], $8::text[],
	              $9::text[], $10::text[], $11::text[])
	       as u (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
	on conflict (kind, id) do update
	   set project_key = excluded.project_key, issue_key = excluded.issue_key, author = excluded.author,
	       written_at = excluded.written_at, node_kind = excluded.node_kind, node_id = excluded.node_id,
	       name = excluded.name, text = excluded.text, search = excluded.search
	 where (search_items.project_key, search_items.issue_key, search_items.author, search_items.written_at,
	        search_items.node_kind, search_items.node_id, search_items.name, search_items.text, search_items.search)
	       is distinct from
	       (excluded.project_key, excluded.issue_key, excluded.author, excluded.written_at,
	        excluded.node_kind, excluded.node_id, excluded.name, excluded.text, excluded.search)`

// upsertSearchItems writes items and answers how many rows it inserted or changed.
func upsertSearchItems(ctx context.Context, tx pgx.Tx, items []searchItem) (int64, error) {
	if len(items) == 0 {
		return 0, nil
	}
	kinds := make([]string, len(items))
	ids := make([]string, len(items))
	projectKeys := make([]*string, len(items))
	issueKeys := make([]*string, len(items))
	authors := make([]*string, len(items))
	writtenAts := make([]time.Time, len(items))
	nodeKinds := make([]string, len(items))
	nodeIDs := make([]string, len(items))
	names := make([]string, len(items))
	texts := make([]string, len(items))
	searches := make([]string, len(items))
	for i, item := range items {
		kinds[i], ids[i] = item.kind, item.id
		projectKeys[i], issueKeys[i], authors[i] = item.projectKey, item.issueKey, item.author
		writtenAts[i], nodeKinds[i], nodeIDs[i] = item.writtenAt, item.nodeKind, item.nodeID
		names[i], texts[i], searches[i] = item.name, item.text, item.search
	}
	tag, err := tx.Exec(ctx, upsertSearchItemsQuery,
		kinds, ids, projectKeys, issueKeys, authors, writtenAts, nodeKinds, nodeIDs, names, texts, searches)
	if err != nil {
		return 0, fmt.Errorf("write %d search items: %w", len(items), err)
	}
	return tag.RowsAffected(), nil
}

// lockSearchItemsQuery is the one lock every writer of search_items takes first, held to its
// transaction's commit: the worker's batch (DrainSearchItemsQueue) and the fill's batch
// (fillSearchItemsBatch) alike, blocking, as a two-int key the way api/issue_parent.go and
// access/store.go key theirs. Each batch waits for it before its transaction begins, in
// session-level tries on the connection the transaction then runs on (searchItemsKey,
// Pool.BeginHolding), and the transaction takes it over as its first lock; an earlier build takes
// lockSearchItemsQuery itself inside its transaction, and the two levels of one key exclude each
// other.
//
// Why. Both writers write a row from a read of the live tables, and a row written from an older
// read must never land over one written from a newer read. Without the lock it could: a fill
// batch reads an item, a person changes the item and commits, the worker reads the new state and
// writes it, and the fill batch then writes the old state it read over it - and the queue row that
// change made is gone, taken by the worker, so nothing would write the item again. Under the lock
// the two batches run one after the other, and each one reads only after it holds the lock. A
// transaction is READ COMMITTED, so each of its statements sees every commit made before that
// statement began: the batch that runs second reads after the first committed, and so reads a
// state at least as new as the one the first wrote. A person's write that commits after a
// batch's read queues its own row (20261201082432), which a later worker batch takes and reads
// again, so the newest state of every item is the last one written.
//
// A person's write never takes this lock: the trigger in its transaction writes at most one queue
// row and waits on nothing of the table's.
const lockSearchItemsQuery = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`

// searchItemsKey is lockSearchItemsQuery as a batch holds it before its transaction begins.
var searchItemsKey = AdvisoryKey{
	What:    "the search items",
	Session: `select pg_advisory_lock(hashtext('dispatch-search-items'), 0)`,
	Xact:    lockSearchItemsQuery,
	Unlock:  `select pg_advisory_unlock(hashtext('dispatch-search-items'), 0)`,
}

// SearchItemsQueueBatch is the most queue rows one batch of DrainSearchItemsQueue reads.
//
// The worker drains every second and drains again at once while a batch leaves rows behind, so the
// size bounds one batch and not the rate: a burst of writes drains in batches of this size within
// the same tick. Each item of a batch is one probe of its table's primary key and of the joins
// its arm makes, and the batch two statements more, the upsert and the delete of what is gone,
// so 500 keeps one batch of short items short, and with it the time a fill batch waits behind it
// on the shared lock. It is a bound and not a measured optimum. What bounds a batch of long items
// is SearchItemsBatchBytes.
const SearchItemsQueueBatch = 500

// SearchItemsBatchBytes is the most text, by searchItemSizes, one batch of DrainSearchItemsQueue
// reads and writes, past its first item, which it writes whatever its size.
//
// Why bytes. The time a batch holds the search items lock, and keeps its transaction open, is set
// by the bytes of text it writes, not by its count of items: each changed text is read and
// normalized again, written into the bm25 indexes, and, past 4096 bytes, tokenized again by the
// BM25 count triggers (20261213152844). The upsert of 500 changed 8 KB documents in one batch,
// with the data in memory, took 6.2 to 7.0 s with the count triggers and 5.3 to 6.1 s without them.
//
// Why this budget. A batch's time on production's storage is its elapsed time plus every page it
// reads from storage at production's 0.687 ms a page. Measured on Postgres 18 with the bm25
// indexes' compaction manual (20261216004846) and compacted before each shape, as the leased
// compaction loop leaves them; shared buffers emptied before each batch (pg_buffercache_evict_all);
// and the pages read counted from the worker connection's backend I/O statistics
// (pg_stat_get_backend_io). The OS page cache was not emptied, so each read is charged at 0.687 ms
// rather than timed at it. At 250 KB, a burst of 500 changed 12 KB documents drained in 25 batches
// of 20 (241 KB), each 0.36 to 0.46 s and 486 to 754 pages, 0.73 to 0.96 s charged; the first
// batch of a queue of 500 changed 8 KB documents (31, 249 KB) took 0.52 to 0.91 s and read 687 to
// 788 pages, 1.00 to 1.45 s charged; and 320 changed comments of 800 bytes took 0.70 to 0.99 s and
// read 559 to 647 pages, 1.13 to 1.42 s charged: 3.0 to 5.8 ms and 2 to 3.2 pages a KB. At 300 KB a
// batch of 8 KB documents took 1.69 s charged (1.12 s elapsed), past 1.5 s, so the budget stops at
// 250 KB. One document of its largest text, contracts.MarkdownDocumentMaxBytes (1 MiB), is a batch
// of its own whatever the budget: it read 268 to 406 pages and took 1.41 to 2.03 s, 1.68 to 2.23 s
// charged, under manual and inline compaction alike (no spill inside its statement), on a machine
// where the comments' batch above took 0.69 to 1.05 s; on a faster one, 0.77 to 0.80 s and 0.92 to
// 1.00 s charged. Either stays well within the 5 s a transaction keeps, and the budget is what
// holds a batch there as a burst of long items grows: 500 changed 8 KB documents in one batch took
// 6.2 to 7.0 s.
const SearchItemsBatchBytes = 250 << 10

// searchItemsQueueChunk is how many queue rows a batch reads and sizes at a time
// (drainSearchItemsQueue): it reads no chunk past the one whose item fills its budget, so a burst
// of long items costs each batch the sizes of at most one chunk it does not write, rather than of
// every row SearchItemsQueueBatch allows.
const searchItemsQueueChunk = 64

// searchItemsQueueQuery reads the oldest $2 queue rows after the row $1, in queue order, and the
// item each names. The shared lock is already held, so no other worker batch reads the same rows
// before this one commits.
const searchItemsQueueQuery = `select id, kind, item_id from search_items_queue where id > $1 order by id limit $2`

// takeSearchItemsQueueQuery deletes the queue rows $1 of the items a batch reads.
const takeSearchItemsQueueQuery = `delete from search_items_queue where id = any($1::bigint[])`

// deleteSearchItemsQuery deletes the rows of the items a batch claimed and no source read:
// items deleted, and items no longer searched (a document turned image, a message whose issue
// went).
const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

// searchItemKey is an item as search_items keys it.
type searchItemKey struct{ kind, id string }

// queuedSearchItem is one row of search_items_queue.
type queuedSearchItem struct {
	id  int64
	key searchItemKey
}

// DrainSearchItemsQueue runs one batch of the worker in a transaction of its own: it holds the
// shared lock (lockSearchItemsQuery) from before it begins, and reads the queue from its oldest row
// in chunks of searchItemsQueueChunk rows, each with the size of the items it names
// (searchItemSizes), keeping the longest run of items from the oldest whose text stays within
// SearchItemsBatchBytes, its first item whatever its size. It reads no chunk past the first item
// that does not fit, and no more than SearchItemsQueueBatch rows in all. It takes the queue rows it
// read of the items it kept, reads the current row of each from its kind's source, writes the items
// a source read and deletes the rows of the ones none did, and commits. It answers how many queue
// rows it took, and whether it left rows for a batch at once: a batch that stopped at an item past
// its budget or read SearchItemsQueueBatch rows, so the loop that calls it drains again at once.
//
// The queue rows are read before the items are read, in the same transaction: a write that
// commits after that read queues a row it did not see, which a later batch takes and reads again,
// and a write whose row it took committed before the read, which sees it. A row of a kept item
// that the batch read past the run's end is taken with it, since its write committed before the
// item's read too. The rows go with the commit, so a batch that fails leaves them for the next one.
func (s *Store) DrainSearchItemsQueue(ctx context.Context) (int, bool, error) {
	batch, err := s.drainSearchItemsQueue(ctx, SearchItemsBatchBytes)
	return batch.taken, batch.more, err
}

// searchItemsDrain is what one batch of the worker did (drainSearchItemsQueue): the queue rows it
// took, the items it read and their size by searchItemSizes, and whether it left queue rows for a
// batch at once.
type searchItemsDrain struct {
	taken, items int
	bytes        int64
	more         bool
}

// drainSearchItemsQueue is DrainSearchItemsQueue with a budget of budget bytes.
func (s *Store) drainSearchItemsQueue(ctx context.Context, budget int64) (searchItemsDrain, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(searchItemsKey))
	if err != nil {
		return searchItemsDrain{}, fmt.Errorf("take the search items lock and begin a worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var batch searchItemsDrain
	kept := map[searchItemKey]bool{}
	claimed := map[string][]string{}
	var taken []int64
	scanned, after := 0, int64(0)
	for !batch.more && scanned < SearchItemsQueueBatch {
		limit := min(searchItemsQueueChunk, SearchItemsQueueBatch-scanned)
		chunk, err := readSearchItemsQueue(ctx, tx, after, limit)
		if err != nil {
			return searchItemsDrain{}, err
		}
		sizes, err := searchItemSizes(ctx, tx, unkeptSearchItems(chunk, kept))
		if err != nil {
			return searchItemsDrain{}, err
		}
		for _, q := range chunk {
			switch {
			case kept[q.key]:
			case batch.more || (len(kept) > 0 && batch.bytes+sizes[q.key] > budget):
				batch.more = true
				continue
			default:
				kept[q.key] = true
				claimed[q.key.kind] = append(claimed[q.key.kind], q.key.id)
				batch.bytes += sizes[q.key]
			}
			taken = append(taken, q.id)
		}
		scanned += len(chunk)
		if len(chunk) < limit {
			break
		}
		after = chunk[len(chunk)-1].id
	}
	if len(taken) == 0 {
		return searchItemsDrain{}, nil
	}
	batch.more = batch.more || scanned == SearchItemsQueueBatch
	batch.items = len(kept)
	if _, err := tx.Exec(ctx, takeSearchItemsQueueQuery, taken); err != nil {
		return searchItemsDrain{}, fmt.Errorf("take the search items queue: %w", err)
	}
	batch.taken = len(taken)
	var items []searchItem
	for _, source := range searchItemSources {
		ids := claimed[source.kind]
		if len(ids) == 0 {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, source.byIDsQuery, ids)
		if err != nil {
			return searchItemsDrain{}, err
		}
		items = append(items, read...)
	}
	for _, item := range items {
		delete(kept, searchItemKey{item.kind, item.id})
	}
	// What is left of kept is the claimed items no source read.
	var goneKinds, goneIDs []string
	for key := range kept {
		goneKinds = append(goneKinds, key.kind)
		goneIDs = append(goneIDs, key.id)
	}
	if _, err := upsertSearchItems(ctx, tx, items); err != nil {
		return searchItemsDrain{}, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return searchItemsDrain{}, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return searchItemsDrain{}, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return batch, nil
}

// readSearchItemsQueue reads the oldest limit queue rows after the row after (searchItemsQueueQuery).
func readSearchItemsQueue(ctx context.Context, tx pgx.Tx, after int64, limit int) ([]queuedSearchItem, error) {
	rows, err := tx.Query(ctx, searchItemsQueueQuery, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read the search items queue: %w", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queuedSearchItem, error) {
		var q queuedSearchItem
		err := row.Scan(&q.id, &q.key.kind, &q.key.id)
		return q, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the search items queue: %w", err)
	}
	return queued, nil
}

// unkeptSearchItems is the ids, by kind, of the items queued names that kept does not hold, each
// once: the items of a chunk whose size the batch has not read.
func unkeptSearchItems(queued []queuedSearchItem, kept map[searchItemKey]bool) map[string][]string {
	named := map[string][]string{}
	seen := map[searchItemKey]bool{}
	for _, q := range queued {
		if !kept[q.key] && !seen[q.key] {
			seen[q.key] = true
			named[q.key.kind] = append(named[q.key.kind], q.key.id)
		}
	}
	return named
}

// searchItemSizes is the size of the text of each item named, by kind, that its source's sizeQuery
// finds; an item it finds none of is absent, and weighs nothing.
func searchItemSizes(ctx context.Context, tx pgx.Tx, named map[string][]string) (map[searchItemKey]int64, error) {
	sizes := map[searchItemKey]int64{}
	for _, source := range searchItemSources {
		ids := named[source.kind]
		if len(ids) == 0 {
			continue
		}
		rows, err := tx.Query(ctx, source.sizeQuery, ids)
		if err != nil {
			return nil, fmt.Errorf("read the size of the %s items: %w", source.kind, err)
		}
		var id string
		var size int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &size}, func() error {
			sizes[searchItemKey{source.kind, id}] = size
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the size of the %s items: %w", source.kind, err)
		}
	}
	return sizes, nil
}

// ErrSearchItemsFillGone is the row 20261201082431 creates for the fill to record its place in
// not being there to read: the row absent from search_items_fill, or the table absent from the
// database. Every read of that row below answers it wrapped around Postgres's own error, as
// ErrEmbeddingProjectKeyProgressGone is answered for its fill, so the loop that keeps taking the
// fill's lease until it is done reads one sentinel rather than a SQLSTATE of its own. Nothing in
// this release deletes either, so a database missing one was repaired by hand or restored from a
// dump taken before 20261201082431, and waiting brings neither back.
var ErrSearchItemsFillGone = errors.New("the search items fill has no progress row to read")

// SearchItemsFillBatch is the most items one transaction of FillSearchItems reads and writes. A
// pass starts at one item, and each kind at one item again, and climbs to it while its batches
// run short of SearchItemsFillBatchTarget (nextSearchItemsFillBatch).
//
// What a batch costs a person is nothing: it reads the live tables and takes no lock of theirs,
// and the rows it writes are search_items' alone, which no person's write touches. What it costs
// is the worker's latency, which SearchItemsFillBatchTarget bounds. 200 is the batch
// EmbeddingProjectKeyBatch settled on for a pass of the same shape, small enough that the worker
// waits for one batch rather than for a stretch of the pass, while each batch's fixed costs - its
// commit, the `for update` of the cursor, one descent of the kind's primary key - are paid once
// for 200 items. It is a bound and not a measured optimum for this table.
const SearchItemsFillBatch = 200

// SearchItemsFillBatchTarget is how long one batch of the fill may hold the search items lock
// before the next batch reads fewer items (nextSearchItemsFillBatch).
//
// Why a time and not a count. The worker and the fill take one lock (lockSearchItemsQuery), so a
// worker batch that comes while a fill batch holds it waits for that batch's commit: the fill
// batch's length is added to the way to the table of every write whose queue row that worker
// batch takes. That way, from a person's commit to the item's row, is bounded at two seconds at
// p95, and the worker's one-second tick takes up to half of it before any batch runs. How long a
// batch holds the lock is set by the size of its items, not by their count - a document's text is
// its whole markdown, read and normalized again - and a count that is short for issues and
// comments is long for documents of hundreds of KB: on a seeded database whose documents run to
// that size, a fill that read 200 items in every batch put the writes' p95 at 1.949 s while it
// ran. 250 ms, an eighth of the two seconds, leaves the tick, the worker's own batch and the one
// fill batch it can wait behind well inside them, and is still long beside the fixed costs each
// batch pays, which a shorter target would pay for fewer items.
const SearchItemsFillBatchTarget = 250 * time.Millisecond

// nextSearchItemsFillBatch is how many items the fill's next batch reads, after a batch that
// read up to size items held the lock for held, and moved the cursor to the next kind where
// newKind says so, in a pass whose batches read at most most: one item where the batch moved to
// the next kind; where the batch held the lock past SearchItemsFillBatchTarget, size scaled down
// by the target over held, and never fewer than one; where it held it for under half of that
// target, twice size, and never more than most; and size again in between. FillSearchItems starts
// every pass at one item, a pass that resumes too, and the size is the running pass's own: it
// stores none.
//
// Why a pass starts at one item and a long batch is corrected at once. A batch's time is set by
// the size of its items, which the pass does not know before it reads them, and a worker batch
// that comes meanwhile waits for the whole of it. Measured on a live envoy-dispatch over a
// database dispatch-seed --scale 0.1 wrote (57,001 items, issue specs and documents of hundreds
// of KB), with a pass that started at SearchItemsFillBatch and halved the size after a long
// batch: the first batch, of 200 issues, held the lock about 8 s, and halving took five long
// batches to get under the target, so the writes made in the first 9 s of the fill waited 2.2 to
// 6.4 s for their rows. Of the 400 writes made while the fill ran, p50 was 903 ms, p95 1,796 ms
// and the slowest 6,366 ms, and the 11 slowest were all in those 9 s.
// Under this rule the first batch costs the worker one item's time; a size doubles only after a
// batch under half the target, so the doubled batch stays under the target unless its items are
// larger than the ones before; and a batch past the target sets the next to the size that would
// have held the lock for the target at that batch's time per item, so a batch of 200 that held
// it 8 s is followed by one of 6, not by a run of long batches. The band between half the target
// and the target keeps a size whose batches run near it from swinging at every batch.
//
// Why each kind starts at one item again. A batch's time per item is that of the kind it read -
// an issue's text is its title and its spec, a document's its whole markdown, a comment's its
// body - so the size one kind's batches reached says nothing of the next kind's items. And the
// batch that ends a kind reads its short end, which is fast and would double the size, so the
// next kind's first batch, documents after issues, would read up to most items of a cost the pass
// has not seen. One item is the first read of each kind, as it is of the pass.
func nextSearchItemsFillBatch(size, most int, held time.Duration, newKind bool) int {
	switch {
	case newKind:
		return 1
	case held > SearchItemsFillBatchTarget:
		return max(int(time.Duration(size)*SearchItemsFillBatchTarget/held), 1)
	case held < SearchItemsFillBatchTarget/2:
		return min(size*2, most)
	}
	return size
}

// searchItemsFillProgressEvery is how often a running fill says where it has got to: often
// enough that a reader of a rolling deploy's log sees the rows climbing, and far short of a line
// for every batch.
const searchItemsFillProgressEvery = 30 * time.Second

// The lines a fill writes, distinct sentences so that a reader of a stopped deployment's log
// tells a fill still running from one that finished.
const (
	searchItemsFillBeganLine    = "dispatch: the search items fill began"
	searchItemsFillWritingLine  = "dispatch: the search items fill is writing"
	searchItemsFillFinishedLine = "dispatch: the search items fill finished"
	searchItemsFillNothingLine  = "dispatch: the search items fill has nothing to do: every searchable item has its row"
)

// SearchItemsFillDone answers whether the fill has recorded itself finished: the one column of
// the cursor row a reader outside the pass needs, the loop that keeps trying for the fill's lease
// among them. It reads one row by its only key and takes no lock.
func (s *Store) SearchItemsFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, "select done from search_items_fill").Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the search items fill is finished: %w", progressRowGone(ErrSearchItemsFillGone, err))
	}
	return done, nil
}

// FillSearchItems writes the row of every item stored before 20261201082432's triggers went
// live, and answers how many rows it inserted or changed. The server runs it in the background
// under a lease, so one process of a roll fills and the server serves while it runs; a search of
// the present reads the table and refuses until the fill has recorded done (api's searchItemsReady).
//
// A pass already finished costs one row: the record 20261201082431 creates says so, and this
// reads nothing else. Otherwise it loops, each iteration one short transaction
// (fillSearchItemsBatch), so the worker waits for one batch at most. Each batch reads up to the
// size the last one's time left (nextSearchItemsFillBatch), from one item at the pass's start and
// at each kind's, and at most SearchItemsFillBatch. A process that stops mid-pass leaves the
// cursor at its last committed batch, and the next pass resumes from it, at one item again.
//
// What it logs, in the shape FillEmbeddingProjectKeys logs: one line that it began and the cursor
// it begins from, one every searchItemsFillProgressEvery while it runs with the rows and batches
// so far and the size of the next batch, and one that it finished with the rows, the batches and
// how long it took; a pass with nothing to do says so in the one line it costs.
func (s *Store) FillSearchItems(ctx context.Context) (int64, error) {
	var fromKind, fromID string
	var done bool
	if err := s.Pool.QueryRow(ctx, "select kind, id, done from search_items_fill").
		Scan(&fromKind, &fromID, &done); err != nil {
		return 0, fmt.Errorf("read the search items fill's progress: %w", progressRowGone(ErrSearchItemsFillGone, err))
	}
	if done {
		slog.Info(searchItemsFillNothingLine)
		return 0, nil
	}
	// One item, not most: the pass cannot tell what its first batch's items cost until it has
	// read some, and a worker batch waits behind the whole of it (nextSearchItemsFillBatch).
	size := 1
	started := time.Now()
	slog.Info(searchItemsFillBeganLine, "from_kind", fromKind, "from_id", fromID, "batch", size)
	var written, batches int64
	said := started
	for {
		batch, err := s.fillSearchItemsBatch(ctx, size)
		if err != nil {
			return written, err
		}
		written += batch.written
		batches++
		if batch.finished {
			slog.Info(searchItemsFillFinishedLine, "rows", written, "batches", batches, "duration", time.Since(started))
			return written, nil
		}
		size = nextSearchItemsFillBatch(size, SearchItemsFillBatch, batch.held, batch.newKind)
		if now := time.Now(); now.Sub(said) >= searchItemsFillProgressEvery {
			said = now
			slog.Info(searchItemsFillWritingLine, "rows", written, "batches", batches, "batch", size, "elapsed", now.Sub(started))
		}
	}
}

// fillSearchItemsCursorQuery reads the cursor the next batch starts from, locked to the batch's
// commit, so the batch and the cursor it moves commit together or not at all.
const fillSearchItemsCursorQuery = `select kind, id, done from search_items_fill for update`

// moveSearchItemsFillQuery moves the cursor, and records the pass finished where $3 says so.
const moveSearchItemsFillQuery = `
	update search_items_fill
	   set kind = $1, id = $2, done = $3, completed_at = case when $3 then now() end`

// searchItemsFillBatchResult is what one batch of the fill answers (fillSearchItemsBatch).
type searchItemsFillBatchResult struct {
	// written is the rows the batch inserted or changed.
	written int64
	// finished is the pass recorded done, and newKind the cursor moved to the start of the next
	// kind, whose items no batch of the pass has read.
	finished, newKind bool
	// held is how long the batch held the shared lock on the store's clock (clk), from the moment
	// it had it to its commit: the time a worker batch that came meanwhile waited behind it.
	held time.Duration
}

// fillSearchItemsBatch runs one batch of the fill in a transaction of its own and commits it,
// answering the rows it inserted or changed, whether the pass is finished, whether it moved the
// cursor to the next kind, and how long it held the shared lock on the store's clock (clk), from
// the moment it had it to its commit: the time a worker batch that came meanwhile waited behind
// it. The last two size the next batch (nextSearchItemsFillBatch).
//
// It holds the shared lock (lockSearchItemsQuery) before it begins and reads anything, then the cursor,
// then up to limit items of the cursor's kind past the cursor's id, in key order, from the kind's
// source: the very read the worker makes, by keyset rather than by id. It writes them and moves
// the cursor to the last id it read. A batch that read fewer than limit has read the kind to its
// end, and moves the cursor to the next kind, at its start; after the message kind, the last, it
// records the pass done and when.
func (s *Store) fillSearchItemsBatch(ctx context.Context, limit int) (searchItemsFillBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(searchItemsKey))
	if err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("take the search items lock and begin a fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	locked := s.clk().Now()
	var kind, id string
	var done bool
	if err := tx.QueryRow(ctx, fillSearchItemsCursorQuery).Scan(&kind, &id, &done); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("take the search items fill's cursor: %w", progressRowGone(ErrSearchItemsFillGone, err))
	}
	if done {
		return searchItemsFillBatchResult{finished: true, held: s.clk().Now().Sub(locked)}, nil
	}
	source, at, err := searchItemSourceOf(kind)
	if err != nil {
		return searchItemsFillBatchResult{}, err
	}
	var items []searchItem
	if id == "" {
		items, err = readSearchItems(ctx, tx, source, source.firstQuery, limit)
	} else {
		items, err = readSearchItems(ctx, tx, source, source.afterQuery, id, limit)
	}
	if err != nil {
		return searchItemsFillBatchResult{}, err
	}
	written, err := upsertSearchItems(ctx, tx, items)
	if err != nil {
		return searchItemsFillBatchResult{}, err
	}
	nextKind, nextID := source.kind, id
	if len(items) > 0 {
		nextID = items[len(items)-1].id
	}
	finished, newKind := false, false
	if len(items) < limit {
		if at+1 < len(searchItemSources) {
			nextKind, nextID, newKind = searchItemSources[at+1].kind, "", true
		} else {
			finished = true
		}
	}
	if _, err := tx.Exec(ctx, moveSearchItemsFillQuery, nextKind, nextID, finished); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("move the search items fill's cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("commit a search items fill batch: %w", err)
	}
	return searchItemsFillBatchResult{written: written, finished: finished, newKind: newKind, held: s.clk().Now().Sub(locked)}, nil
}

// ErrBM25CountsFillGone is the BM25 counts fill's sentinel: the fill's progress row gone, or a
// table or function a statement uses missing, on the three statements that pass through
// progressRowGone, and the fill then stops for good (api's progressRowGone). They are the read of
// done (BM25CountsFillDone), the reopen (ReopenStaleBM25CountsFill), which calls
// search_items_bm25_fingerprint and search_items_bm25_config and reads search_items_bm25_counts,
// and the read of the batch's cursor in search_items_bm25_fill (fillBM25CountsBatch), all from
// migration 20261213152844. The batch's scan and write also call search_items_bm25_min_bytes and
// search_items_bm25_chunks, and the fingerprint again, and their errors do not pass through it: a
// missing search_items_bm25_min_bytes or search_items_bm25_chunks, or a function dropped after the
// reopen, fails the batch, which the fill logs and tries again after its retry, five minutes (api's
// searchItemsFillRetry). A fingerprint already missing at the reopen fails the reopen, which stops
// the fill.
var ErrBM25CountsFillGone = errors.New("the BM25 counts fill cannot read its progress row, or a table or function it uses is missing")

// ErrBM25CountsFillYielded is a batch of the BM25 counts fill (fillBM25CountsBatch), or the boot's
// reopen of a finished fill (ReopenStaleBM25CountsFill), that found the fill's progress row held by
// another transaction: it writes nothing and answers at once rather than wait, the batch's error
// wrapping its statement's SQLSTATE 55P03. The fill tries again after its retry, and the reopen at
// the next boot.
var ErrBM25CountsFillYielded = errors.New("the BM25 counts fill yielded to a writer of its progress row")

// The lines the BM25 counts fill writes. A pass already finished writes none of them
// (FillBM25CountsWhen).
const (
	bm25CountsFillBeganLine    = "dispatch: BM25 count fill began"
	bm25CountsFillWritingLine  = "dispatch: BM25 count fill writing"
	bm25CountsFillFinishedLine = "dispatch: BM25 count fill finished"
	bm25CountsFillReopenedLine = "dispatch: BM25 count fill reopened: stored counts carry another fingerprint"
)

// BM25CountsFillDone reads whether the fill completed.
func (s *Store) BM25CountsFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, `select done from search_items_bm25_fill`).Scan(&done); err != nil {
		return false, fmt.Errorf("read BM25 count fill progress: %w", progressRowGone(ErrBM25CountsFillGone, err))
	}
	return done, nil
}

// reopenStaleBM25CountsFillQuery records a finished fill unfinished, from the first key, when a
// stored row of search_items_bm25_counts carries a stamp other than the current fingerprint. The
// smallest and the largest stamp are each one read of the stamp index's end
// (search_items_bm25_counts_stamp), so a database whose rows all carry the current stamp pays two
// index reads rather than a scan. An empty table has no smallest stamp, and reopens nothing.
const reopenStaleBM25CountsFillQuery = `
	with current_stamp as (select search_items_bm25_fingerprint(search_items_bm25_config()) as stamp)
	update search_items_bm25_fill f
	   set kind = '', id = '', done = false, completed_at = null
	  from current_stamp
	 where f.done
	   and ((select min(c.stamp) from search_items_bm25_counts c) <> current_stamp.stamp
	     or (select max(c.stamp) from search_items_bm25_counts c) <> current_stamp.stamp)`

// ReopenStaleBM25CountsFill reopens a finished fill when the stored counts were computed under
// another fingerprint: a server major version, a pg_textsearch version, a collation version or a
// text-search configuration that changed since they were written. The boot calls it before it
// reads whether the fill is done (api.RunBM25CountsFill), so a fingerprint change repairs itself
// on the next boot rather than waiting for an operator to reset the record. The ordinary fill
// then rewrites each long row whose stamp differs (fillBM25CountsBatch); force stays as it was.
// It answers whether it reopened the fill.
//
// It tries the progress row once and waits for no lock: its transaction holds no key, and its
// update is a try (TryWrite). A fill batch takes the same row before it reads or moves the cursor,
// so the row alone orders the two. Where another transaction holds the row, an operator's statement
// or another process's reopen of this build or an earlier one, it writes nothing and answers
// ErrBM25CountsFillYielded at once, and the next boot tries again.
func (s *Store) ReopenStaleBM25CountsFill(ctx context.Context) (bool, error) {
	var reopened bool
	err := s.Pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		tag, err := TryWrite(ctx, tx, reopenStaleBM25CountsFillQuery)
		if errors.Is(err, ErrRowsBusy) {
			// Not the busy itself, which RunHolding would wait for and try again.
			return ErrBM25CountsFillYielded
		}
		reopened = tag.RowsAffected() > 0
		return err
	})
	if err != nil {
		return false, fmt.Errorf("reopen the BM25 count fill for counts of another fingerprint: %w", progressRowGone(ErrBM25CountsFillGone, err))
	}
	if !reopened {
		return false, nil
	}
	slog.Info(bm25CountsFillReopenedLine)
	return true, nil
}

// FillBM25CountsWhen writes the counts of every long search item that has none or whose stamp
// differs from the current fingerprint (every long one when the record says force), and deletes
// those of every item at or below the threshold, in keyset batches that share the worker's lock
// and commit the cursor with their writes. It calls pause before each batch, which waits while the
// serving process is busy; an error from pause ends the pass. A pass already finished costs one
// read of the record and writes no line.
func (s *Store) FillBM25CountsWhen(ctx context.Context, pause func(context.Context) error) (int64, error) {
	done, err := s.BM25CountsFillDone(ctx)
	if err != nil {
		return 0, err
	}
	if done {
		return 0, nil
	}
	started, said := time.Now(), time.Now()
	size := 1
	var written, batches int64
	slog.Info(bm25CountsFillBeganLine)
	for {
		if pause != nil {
			if err := pause(ctx); err != nil {
				return written, err
			}
		}
		batchStarted := time.Now()
		batch, err := s.fillBM25CountsBatch(ctx, size)
		if err != nil {
			return written, err
		}
		written += batch.written
		batches++
		if batch.finished {
			slog.Info(bm25CountsFillFinishedLine, "rows", written, "batches", batches, "duration", time.Since(started))
			return written, nil
		}
		size = nextBM25CountsFillBatch(size, batch)
		if now := time.Now(); now.Sub(said) >= searchItemsFillProgressEvery {
			said = now
			slog.Info(bm25CountsFillWritingLine, "rows", written, "batches", batches, "batch", size, "elapsed", now.Sub(started))
		}
		if err := clock.Real().Sleep(ctx, time.Since(batchStarted)); err != nil {
			return written, err
		}
	}
}

// A batch sizes the next one by the rows it actually wrote, not by short or current rows.
func nextBM25CountsFillBatch(size int, batch searchItemsFillBatchResult) int {
	if batch.newKind || batch.written == 0 {
		return 1
	}
	return nextSearchItemsFillBatch(min(size, int(batch.written)), SearchItemsFillBatch, batch.held, false)
}

// bm25CountsFillScanQuery reads up to $4 search items past the cursor ($1, $2), in key order, and
// whether each needs work: a long text whose counts are missing, carry another stamp, or are to
// be rewritten anyway ($3, force); or a text at or below the threshold that still has counts.
const bm25CountsFillScanQuery = `
	select s.kind, s.id,
	       case when octet_length(s.text) > search_items_bm25_min_bytes()
	            then $3 or c.kind is null
	              or c.stamp is distinct from (select search_items_bm25_fingerprint(search_items_bm25_config()))
	            else c.kind is not null end
	  from search_items s
	  left join search_items_bm25_counts c on (c.kind, c.id) = (s.kind, s.id)
	 where (s.kind, s.id) > ($1, $2)
	 order by s.kind, s.id
	 limit $4`

// bm25CountsFillWriteQuery writes the counts of the named items whose text is long. FOR SHARE
// holds each such item's row until the batch commits, and reads its newest committed text: a
// writer that holds no search items lock and changes the text meanwhile either committed first,
// and its text is the one tokenized here, or waits for this commit, and its own trigger then
// replaces these counts. Without it, a text changed between this read and this write would keep
// the old text's counts under the current stamp, which no later fill repairs.
const bm25CountsFillWriteQuery = `
	insert into search_items_bm25_counts (kind, id, chunks, lens, stamp)
	select s.kind, s.id, t.vecs, t.lens, (select search_items_bm25_fingerprint(search_items_bm25_config()))
	  from search_items s
	  join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	 cross join lateral search_items_bm25_chunks(s.text) t
	 where octet_length(s.text) > search_items_bm25_min_bytes()
	   for share of s
	on conflict (kind, id) do update
	   set chunks = excluded.chunks, lens = excluded.lens, stamp = excluded.stamp`

// bm25CountsFillClearQuery deletes the counts of the named items whose text is at or below the
// threshold, holding those items' rows FOR SHARE for the reason bm25CountsFillWriteQuery gives.
const bm25CountsFillClearQuery = `
	delete from search_items_bm25_counts c
	 using (select s.kind, s.id
	          from search_items s
	          join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	         where octet_length(s.text) <= search_items_bm25_min_bytes()
	           for share of s) short
	 where (c.kind, c.id) = (short.kind, short.id)`

// moveBM25CountsFillQuery moves the cursor, and records the pass finished, its force cleared,
// where $3 says so.
const moveBM25CountsFillQuery = `
	update search_items_bm25_fill
	   set kind = $1, id = $2, done = $3,
	       force = case when $3 then false else force end,
	       completed_at = case when $3 then now() end`

// fillBM25CountsBatch runs one batch of the BM25 counts fill in a transaction of its own: under
// the search items lock it reads the cursor, scans up to SearchItemsFillBatch items past it
// (bm25CountsFillScanQuery), and writes or clears the counts of at most limit of those that need
// work, stopping at the end of a kind. Only the first item of a new kind is written in the batch
// that reaches it, so a run of cheap rows does not make the next kind's first batch tokenize a
// full batch of long texts.
//
// It holds the search items lock before it begins, as fillSearchItemsBatch does, and takes the
// cursor NOWAIT. A fill batch of this build or an earlier one takes that lock before the row, so the
// other writers of the row are an operator's statement and the boot's reopen of either build
// (ReopenStaleBM25CountsFill), which holds it for one statement: a batch that finds the row held
// answers ErrBM25CountsFillYielded at once and the fill tries again later.
func (s *Store) fillBM25CountsBatch(ctx context.Context, limit int) (searchItemsFillBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(searchItemsKey))
	if err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("take the search items lock and begin a BM25 count fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	locked := s.clk().Now()
	var kind, id string
	var done, force bool
	if err := tx.QueryRow(ctx, `select kind, id, done, force from search_items_bm25_fill for update nowait`).Scan(&kind, &id, &done, &force); err != nil {
		if IsLockNotAvailable(err) {
			return searchItemsFillBatchResult{}, fmt.Errorf("%w: %w", ErrBM25CountsFillYielded, err)
		}
		return searchItemsFillBatchResult{}, fmt.Errorf("read BM25 fill cursor: %w", progressRowGone(ErrBM25CountsFillGone, err))
	}
	if done {
		return searchItemsFillBatchResult{finished: true, held: s.clk().Now().Sub(locked)}, nil
	}
	rows, err := tx.Query(ctx, bm25CountsFillScanQuery, kind, id, force, SearchItemsFillBatch)
	if err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("read BM25 fill batch: %w", err)
	}
	var kinds, ids []string
	lastKind, lastID := kind, id
	seen, maxWrites := 0, max(1, limit)
	stopped, newKind := false, false
	for rows.Next() {
		var k, i string
		var needsWork bool
		if err := rows.Scan(&k, &i, &needsWork); err != nil {
			rows.Close()
			return searchItemsFillBatchResult{}, fmt.Errorf("scan BM25 fill batch: %w", err)
		}
		if seen == 0 {
			if kind != "" && k != kind {
				newKind, maxWrites = true, 1
			}
		} else if k != lastKind {
			newKind, stopped = true, true
			break
		}
		if needsWork && len(ids) >= maxWrites {
			stopped = true
			break
		}
		if needsWork {
			kinds, ids = append(kinds, k), append(ids, i)
		}
		lastKind, lastID = k, i
		seen++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("read BM25 fill batch: %w", err)
	}
	var written int64
	if len(ids) > 0 {
		tag, err := tx.Exec(ctx, bm25CountsFillWriteQuery, kinds, ids)
		if err != nil {
			return searchItemsFillBatchResult{}, fmt.Errorf("write BM25 counts: %w", err)
		}
		written = tag.RowsAffected()
		if tag, err = tx.Exec(ctx, bm25CountsFillClearQuery, kinds, ids); err != nil {
			return searchItemsFillBatchResult{}, fmt.Errorf("clear BM25 counts of short texts: %w", err)
		}
		written += tag.RowsAffected()
	}
	if seen > 0 {
		kind, id = lastKind, lastID
	}
	finished := !stopped && seen < SearchItemsFillBatch
	if _, err := tx.Exec(ctx, moveBM25CountsFillQuery, kind, id, finished); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("advance BM25 fill cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("commit BM25 fill: %w", err)
	}
	return searchItemsFillBatchResult{written: written, finished: finished, newKind: newKind, held: s.clk().Now().Sub(locked)}, nil
}
