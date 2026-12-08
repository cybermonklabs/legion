package store

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// search_items (migration 20261201082431) holds one row for every item today's five keyword
// arms search (api/search.go, buildSearchKeywordLegs), and nothing in this release reads it: a
// later release builds its bm25 indexes on the filled table and moves search onto it.
// The worker drains the queue that 20261201082432's triggers fill inside each person's write
// (DrainSearchItemsQueue). It reads each kind through searchItemSources, computes names in Go,
// and writes through upsertSearchItems.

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

// searchItemSource reads the current rows of one searchable kind from the live tables.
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
	// key is the source's primary key. keyType is text for issues and uuid for other kinds.
	key, keyType string
	// nameParts makes the name from the two parts the statement answers; nil is the empty name
	// of a comment, an ask and a message.
	nameParts func(first, second string) string

	// byIDsQuery reads the items whose keys are in $1. It is built once from the parts above.
	byIDsQuery string
}

// searchItemSources are the five searchable kinds. Each one's from and where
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

// withSearchItemStatements builds each source's read by ids.
func withSearchItemStatements(sources []searchItemSource) []searchItemSource {
	for at := range sources {
		source := &sources[at]
		source.byIDsQuery = source.selected + `
		 where ` + source.where(source.key+` = any($1::`+source.keyType+`[])`)
	}
	return sources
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
// worker that reads an item again after a write that changed none of its values leaves the tuple
// alone. Each rewrite will cost an entry in the bm25 index a later release builds on this table.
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

// lockSearchItemsQuery serialises worker batches, held until the transaction commits.
// A batch reads the live tables only after taking this lock. Without it, one worker could
// read an item before another worker and then overwrite its newer state after it commits.
// Under READ COMMITTED, the second batch reads every change committed before its read.
// A change committed after the read queues its own row for a later batch.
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
// so 500 keeps each transaction short. It also bounds the text and vectors a batch holds
// in memory; a document's text is its whole markdown.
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
	ctx = WithTransactionTracking(ctx)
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

// SettleSeedDocumentSearchFill records completion without rewriting the search index. Use it
// only on a database seeded from empty, where the version trigger indexes every document.
// If the schema has no progress table, there is nothing to mark.
func (s *Store) SettleSeedDocumentSearchFill(ctx context.Context) error {
	var present bool
	if err := s.Pool.QueryRow(ctx, `select to_regclass('document_search_backfill') is not null`).Scan(&present); err != nil {
		return fmt.Errorf("look for the document_search fill record: %w", err)
	}
	if !present {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `
		update document_search_backfill p
		set artifact_id = coalesce(
		        (select v.artifact_id from artifact_versions v
		         where v.markdown is not null and v.artifact_id > p.artifact_id
		         order by v.artifact_id desc limit 1),
		        p.artifact_id),
		    done = true
		where not p.done`); err != nil {
		return fmt.Errorf("mark the document_search fill done: %w", err)
	}
	return nil
}
