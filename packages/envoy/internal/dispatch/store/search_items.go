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
// person's write (DrainSearchItemsQueue), and the walk over every item, made once as the fill
// (FillSearchItems) and again as the refresh after a change to what a row holds
// (RefreshSearchItemsWhen). Both write from the same per-kind read (searchItemSources), compute
// the name in Go (SearchNameOfIssue, SearchNameOfDocument), and write through the same upsert.

// SearchNameWords is the one normalization of the name field: the words of text in lower case,
// with each `-`, `_`, `.` and `/` read as a space, each run of white space read as one space, and
// no space at either end. Every stored name goes through it (SearchNameOfIssue,
// SearchNameOfDocument), and so must a query's typed name, so that `Infra_Controller` and
// `infra-controller` are the one name `infra controller`, and `Dispatch/Legion/Envoy` holds the
// word `legion`. Migration 20261217015906's search_items_name_of_the_release_before reads `/` as a
// space in SQL too, for a name the release before wrote, so the two must read it alike.
func SearchNameWords(text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		switch r {
		case '-', '_', '.', '/':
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
// search_items_name_of_the_release_before (migration 20261217015906) repeats its rule for a slug
// that spells the extension, to store a name the release before wrote as this function's.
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
// `v1.2` keeps its `2` (no letter) and `.env` keeps its `env` (no stem). Migration
// 20261217015906's search_items_name_of_the_release_before reads an extension by the same rule.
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

	// byIDsQuery reads the items of the kind whose key is one of $1, for the worker. firstQuery
	// reads the first $1 items of the kind in key order, and afterQuery the $2 items after $1, for
	// the fill. They are two statements rather than one whose predicate tests whether the cursor
	// is empty or the key is past it, so that each one's plan is a range of the primary key's
	// index: an `or` the planner cannot resolve at plan time is no index condition, and a generic
	// plan of that statement would read the kind from its first key in every batch. All three are
	// built once, from the parts above, as searchItemSources is (withSearchItemStatements).
	byIDsQuery, firstQuery, afterQuery string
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
// the empty vector. The insert then adds the words of the text's slash-joined tokens to both, a
// document's name and slug among them (search_items' trigger, upsertSearchItemsQuery).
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
	},
	{
		kind: "document",
		// The text's first line is the name and then the slug, the line from which
		// search_items_name_of_the_release_before (migration 20261217015906) reads both.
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
	},
})

// where joins the kind's own filter to predicate.
func (source searchItemSource) where(predicate string) string {
	if source.filter == "" {
		return predicate
	}
	return source.filter + " and " + predicate
}

// withSearchItemStatements sets each source's three statements from its parts and answers the
// sources.
func withSearchItemStatements(sources []searchItemSource) []searchItemSource {
	for at := range sources {
		source := &sources[at]
		source.byIDsQuery = source.selected + `
		 where ` + source.where(source.key+` = any($1::`+source.keyType+`[])`)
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
//
// Each source's text, vector and name go as read: the table's trigger adds the words and this
// build's name to each row it inserts, before the `where` compares it (search_items_add_words,
// migration 20261217015906), so that every writer's row holds them, the release before's too.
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
// transaction's commit: the worker's batch (DrainSearchItemsQueue) and the fill's and the
// refresh's batches (walkSearchItemsBatch) alike, blocking, as a two-int key the way
// api/issue_parent.go and access/store.go key theirs.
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

// SearchItemsQueueBatch is how many queue rows one batch of DrainSearchItemsQueue takes.
//
// The worker drains every second and drains again at once while a batch comes back full, so the
// size bounds one batch and not the rate: a burst of writes drains in batches of this size within
// the same tick. Each item of a batch is one probe of its table's primary key and of the joins
// its arm makes, and the batch two statements more, the upsert and the delete of what is gone,
// so 500 keeps one batch's transaction short, and with it the time a fill batch waits behind it
// on the shared lock. It is a bound and not a measured optimum. It also bounds what a batch holds
// in memory: each item's text and vector, which for a document is its whole markdown.
const SearchItemsQueueBatch = 500

// drainSearchItemsQueueQuery takes the oldest $1 queue rows and answers the item each names.
// The shared lock is already held, so no other worker batch takes the same rows.
const drainSearchItemsQueueQuery = `
	delete from search_items_queue
	 where id in (select id from search_items_queue order by id limit $1)
	returning kind, item_id`

// deleteSearchItemsQuery deletes the rows of the items a batch claimed and no source read:
// items deleted, and items no longer searched (a document turned image, a message whose issue
// went).
const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

// searchItemKey is an item as search_items keys it.
type searchItemKey struct{ kind, id string }

// DrainSearchItemsQueue runs one batch of the worker in a transaction of its own: it takes the
// shared lock (lockSearchItemsQuery), takes the oldest SearchItemsQueueBatch queue rows, reads the
// current row of each distinct item they name from its kind's source, writes the items a source
// read and deletes the rows of the ones none did, and commits. It answers how many queue rows it
// took, so the loop that calls it drains again at once while a batch comes back full
// (SearchItemsQueueBatch).
//
// The queue rows are taken before the items are read, in the same transaction: a write that
// commits after the take queues a row the take did not see, which the next batch takes and reads
// again, and a write whose row was taken committed before the read, which sees it. The rows go
// with the commit, so a batch that fails leaves them for the next one.
func (s *Store) DrainSearchItemsQueue(ctx context.Context) (int, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin a search items worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return 0, fmt.Errorf("take the search items lock: %w", err)
	}
	rows, err := tx.Query(ctx, drainSearchItemsQueueQuery, SearchItemsQueueBatch)
	if err != nil {
		return 0, fmt.Errorf("take the search items queue: %w", err)
	}
	claimed := map[string][]string{}
	seen := map[searchItemKey]bool{}
	taken := 0
	for rows.Next() {
		var key searchItemKey
		if err := rows.Scan(&key.kind, &key.id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read a search items queue row: %w", err)
		}
		taken++
		if seen[key] {
			continue
		}
		seen[key] = true
		claimed[key.kind] = append(claimed[key.kind], key.id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("take the search items queue: %w", err)
	}
	if taken == 0 {
		return 0, nil
	}
	var items []searchItem
	for _, source := range searchItemSources {
		ids := claimed[source.kind]
		if len(ids) == 0 {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, source.byIDsQuery, ids)
		if err != nil {
			return 0, err
		}
		items = append(items, read...)
	}
	for _, item := range items {
		delete(seen, searchItemKey{item.kind, item.id})
	}
	// What is left of seen is the claimed items no source read.
	var goneKinds, goneIDs []string
	for key := range seen {
		goneKinds = append(goneKinds, key.kind)
		goneIDs = append(goneIDs, key.id)
	}
	if _, err := upsertSearchItems(ctx, tx, items); err != nil {
		return 0, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return 0, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return taken, nil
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

// searchItemsFillProgressEvery is how often a running walk says where it has got to: often
// enough that a reader of a rolling deploy's log sees the rows climbing, and far short of a line
// for every batch.
const searchItemsFillProgressEvery = 30 * time.Second

// ErrSearchItemsRefreshGone is ErrSearchItemsFillGone for the refresh's record, the row
// 20261217015906 creates in search_items_refresh.
var ErrSearchItemsRefreshGone = errors.New("the search items refresh has no progress row to read")

// searchItemsWalk is one of the two walks over every item through searchItemSources and the
// upsert: the fill, whose record a search of the present waits on (api's searchItemsReady), and
// the refresh, which writes every row again after a change to what a row holds and gates no
// search, so a row it has not reached yet answers in the form it was written in. Each keeps its
// cursor in a one-row table of the same shape, and the queries are that table's.
type searchItemsWalk struct {
	// gone is the walk's sentinel for its record not being there to read (progressRowGone).
	gone error
	// what names the walk in its errors.
	what string
	// The lines the walk writes, distinct sentences so that a reader of a stopped deployment's
	// log tells a walk still running from one that finished. nothingLine is "" for a walk whose
	// finished record writes no line.
	beganLine, writingLine, finishedLine, nothingLine string
	// recordQuery reads the cursor and whether the walk is done, doneQuery whether it is done,
	// cursorQuery the cursor the next batch starts from, locked to the batch's commit, so the
	// batch and the cursor it moves commit together or not at all, and moveQuery moves the
	// cursor and records the walk finished where $3 says so.
	recordQuery, doneQuery, cursorQuery, moveQuery string
	// paced is a walk that asks its pause before each batch and rests after each as long as the
	// batch took, on the store's clock (clk), since each row it rewrites costs an entry in every
	// index on the table: the refresh. The fill, whose record every search of the present waits
	// on, runs at once.
	paced bool
}

// Each walk's queries are written out whole, not built from its table's name, so the source
// guards that read every statement's table (api's item-writer census among them) read these too.
var (
	searchItemsFill = searchItemsWalk{
		gone: ErrSearchItemsFillGone, what: "search items fill",
		beganLine:    "dispatch: the search items fill began",
		writingLine:  "dispatch: the search items fill is writing",
		finishedLine: "dispatch: the search items fill finished",
		nothingLine:  "dispatch: the search items fill has nothing to do: every searchable item has its row",
		recordQuery:  `select kind, id, done from search_items_fill`,
		doneQuery:    `select done from search_items_fill`,
		cursorQuery:  `select kind, id, done from search_items_fill for update`,
		moveQuery: `
	update search_items_fill
	   set kind = $1, id = $2, done = $3, completed_at = case when $3 then now() end`,
	}
	searchItemsRefresh = searchItemsWalk{
		gone: ErrSearchItemsRefreshGone, what: "search items refresh", paced: true,
		beganLine:    "dispatch: the search items refresh began",
		writingLine:  "dispatch: the search items refresh is writing",
		finishedLine: "dispatch: the search items refresh finished",
		recordQuery:  `select kind, id, done from search_items_refresh`,
		doneQuery:    `select done from search_items_refresh`,
		cursorQuery:  `select kind, id, done from search_items_refresh for update`,
		moveQuery: `
	update search_items_refresh
	   set kind = $1, id = $2, done = $3, completed_at = case when $3 then now() end`,
	}
)

// SearchItemsFillDone answers whether the fill has recorded itself finished: the one column of
// the cursor row a reader outside the pass needs, the loop that keeps trying for the fill's lease
// among them. It reads one row by its only key and takes no lock.
func (s *Store) SearchItemsFillDone(ctx context.Context) (bool, error) {
	return s.searchItemsWalkDone(ctx, searchItemsFill)
}

// SearchItemsRefreshDone answers whether the refresh has recorded itself finished, as
// SearchItemsFillDone answers it of the fill.
func (s *Store) SearchItemsRefreshDone(ctx context.Context) (bool, error) {
	return s.searchItemsWalkDone(ctx, searchItemsRefresh)
}

func (s *Store) searchItemsWalkDone(ctx context.Context, walk searchItemsWalk) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, walk.doneQuery).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the %s is finished: %w", walk.what, progressRowGone(walk.gone, err))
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
// (walkSearchItemsBatch), so the worker waits for one batch at most. Each batch reads up to the
// size the last one's time left (nextSearchItemsFillBatch), from one item at the pass's start and
// at each kind's, and at most SearchItemsFillBatch. A process that stops mid-pass leaves the
// cursor at its last committed batch, and the next pass resumes from it, at one item again.
//
// What it logs, in the shape FillEmbeddingProjectKeys logs: one line that it began and the cursor
// it begins from, one every searchItemsFillProgressEvery while it runs with the rows and batches
// so far and the size of the next batch, and one that it finished with the rows, the batches and
// how long it took; a pass with nothing to do says so in the one line it costs.
func (s *Store) FillSearchItems(ctx context.Context) (int64, error) {
	return s.walkSearchItems(ctx, searchItemsFill, nil)
}

// RefreshSearchItemsWhen writes every item's row again, as FillSearchItems writes it, where the
// refresh's record (20261217015906) says a change to what a row holds left rows written in an
// older form, and answers how many rows it changed. The upsert leaves a row that already holds
// the current form as it is, so only the rows the change touched are rewritten, each one an entry
// in the bm25 and GIN indexes and, for a long text, a tokenization by the counts trigger. So it
// paces itself as the BM25 counts fill does: it calls pause before each batch, which waits while
// the serving process is busy, and rests after each batch as long as the batch took. A nil pause
// waits for nothing, and the refresh still rests. A refresh already finished costs one read of its
// record and writes no line.
func (s *Store) RefreshSearchItemsWhen(ctx context.Context, pause func(context.Context) error) (int64, error) {
	if pause == nil {
		pause = func(context.Context) error { return nil }
	}
	return s.walkSearchItems(ctx, searchItemsRefresh, pause)
}

// walkSearchItems is FillSearchItems' loop over walk's record; a paced walk calls pause before
// each batch and rests after it as long as it took.
func (s *Store) walkSearchItems(ctx context.Context, walk searchItemsWalk, pause func(context.Context) error) (int64, error) {
	var fromKind, fromID string
	var done bool
	if err := s.Pool.QueryRow(ctx, walk.recordQuery).Scan(&fromKind, &fromID, &done); err != nil {
		return 0, fmt.Errorf("read the %s's progress: %w", walk.what, progressRowGone(walk.gone, err))
	}
	if done {
		if walk.nothingLine != "" {
			slog.Info(walk.nothingLine)
		}
		return 0, nil
	}
	// One item, not most: the pass cannot tell what its first batch's items cost until it has
	// read some, and a worker batch waits behind the whole of it (nextSearchItemsFillBatch).
	size := 1
	started := time.Now()
	slog.Info(walk.beganLine, "from_kind", fromKind, "from_id", fromID, "batch", size)
	var written, batches int64
	said := started
	for {
		if walk.paced {
			if err := pause(ctx); err != nil {
				return written, err
			}
		}
		batchStarted := s.clk().Now()
		batch, err := s.walkSearchItemsBatch(ctx, walk, size)
		if err != nil {
			return written, err
		}
		written += batch.written
		batches++
		if batch.finished {
			slog.Info(walk.finishedLine, "rows", written, "batches", batches, "duration", time.Since(started))
			return written, nil
		}
		size = nextSearchItemsFillBatch(size, SearchItemsFillBatch, batch.held, batch.newKind)
		if now := time.Now(); now.Sub(said) >= searchItemsFillProgressEvery {
			said = now
			slog.Info(walk.writingLine, "rows", written, "batches", batches, "batch", size, "elapsed", now.Sub(started))
		}
		if walk.paced {
			if err := s.clk().Sleep(ctx, s.clk().Now().Sub(batchStarted)); err != nil {
				return written, err
			}
		}
	}
}

// searchItemsFillBatchResult is what one batch of a walk answers (walkSearchItemsBatch).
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

// walkSearchItemsBatch runs one batch of walk in a transaction of its own and commits it,
// answering the rows it inserted or changed, whether the pass is finished, whether it moved the
// cursor to the next kind, and how long it held the shared lock on the store's clock (clk), from
// the moment it had it to its commit: the time a worker batch that came meanwhile waited behind
// it. The last two size the next batch (nextSearchItemsFillBatch).
//
// It takes the shared lock (lockSearchItemsQuery) before it reads anything, then the cursor,
// then up to limit items of the cursor's kind past the cursor's id, in key order, from the kind's
// source: the very read the worker makes, by keyset rather than by id. It writes them and moves
// the cursor to the last id it read. A batch that read fewer than limit has read the kind to its
// end, and moves the cursor to the next kind, at its start; after the message kind, the last, it
// records the pass done and when.
func (s *Store) walkSearchItemsBatch(ctx context.Context, walk searchItemsWalk, limit int) (searchItemsFillBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("begin a %s batch: %w", walk.what, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("take the search items lock: %w", err)
	}
	locked := s.clk().Now()
	var kind, id string
	var done bool
	if err := tx.QueryRow(ctx, walk.cursorQuery).Scan(&kind, &id, &done); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("take the %s's cursor: %w", walk.what, progressRowGone(walk.gone, err))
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
	if _, err := tx.Exec(ctx, walk.moveQuery, nextKind, nextID, finished); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("move the %s's cursor: %w", walk.what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("commit a %s batch: %w", walk.what, err)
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
func (s *Store) ReopenStaleBM25CountsFill(ctx context.Context) (bool, error) {
	tag, err := s.Pool.Exec(ctx, reopenStaleBM25CountsFillQuery)
	if err != nil {
		return false, fmt.Errorf("reopen the BM25 count fill for counts of another fingerprint: %w", progressRowGone(ErrBM25CountsFillGone, err))
	}
	if tag.RowsAffected() == 0 {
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
func (s *Store) fillBM25CountsBatch(ctx context.Context, limit int) (searchItemsFillBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("begin BM25 count fill: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("lock search items for BM25 fill: %w", err)
	}
	locked := s.clk().Now()
	var kind, id string
	var done, force bool
	if err := tx.QueryRow(ctx, `select kind, id, done, force from search_items_bm25_fill for update`).Scan(&kind, &id, &done, &force); err != nil {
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
