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
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// search_items (migration 20261201082431) holds one row for every item the five keyword arms
// search (api's test oracle searchColumnKeywordLegs), and a search of the present reads it through its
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
	// columns is the statement's select list and from its from clause, with no where.
	columns, from string
	// versions names, as text, each row of from that the item's words, issue and node are made
	// of, by its identity and its version (xmin): an issue's own row and the latest version of its
	// primary document as issue_embedding_spec finds it, or none; a document's artifact, its
	// document_search row and the version that row names; a comment's, an ask's and a message's own
	// row. Every function the words, the issue and the node are made with is stable or immutable,
	// so two reads that answer the same versions for an item answer the same words, issue and node
	// for it, and a committed write of any of those rows gives the row a new version. A change that
	// makes them read another row adds that row here (packages/envoy/ARCHITECTURE.md).
	versions string
	// filter is the predicate every row of the kind meets, "" where the joins alone decide.
	filter string
	// key is the source's primary key, which the fill's keyset walks and the worker reads by,
	// and keyType the type its values compare as: text for an issue's key, uuid for the others,
	// so that the keyset is the order the primary key's index holds.
	key, keyType string
	// nameParts makes the name from the two parts the statement answers; nil is the empty name
	// of a comment, an ask and a message.
	nameParts func(first, second string) string

	// selected is the select list and the from clause, with no where. byIDsQuery reads the items
	// of the kind whose key is one of $1, for the worker. firstQuery reads the first $1 items of
	// the kind in key order, and afterQuery the $2 items after $1, for the fill. They are two
	// statements rather than one whose predicate tests whether the cursor is empty or the key is
	// past it, so that each one's plan is a range of the primary key's index: an `or` the planner
	// cannot resolve at plan time is no index condition, and a generic plan of that statement
	// would read the kind from its first key in every batch. liveQuery reads byIDsQuery's items as
	// SearchItemLiveRows answers them: each one's key, project, issue and node, and the words
	// searchItemWords makes of its search text, and no text, which nothing of that answer needs.
	// All five are built once, from the parts above, as searchItemSources is
	// (withSearchItemStatements).
	selected, byIDsQuery, firstQuery, afterQuery, liveQuery string
}

// newSearchItemSources are the five kinds over a database of form, in the order the fill walks
// them. Each one's from and where are its arm's (api's test oracle searchColumnKeywordLegs,
// searchColumnDocumentKeywordLeg), each text the functions that make the kind's search column
// today, and each vector the vector today's arm of the kind matches, copied as it stands: an
// issue's, a comment's, an ask's and a message's is the item's own search column, and a
// document's is its document_search vector, the whole vector of its latest version's text
// (Form.TextOf). A document's name and slug are in its text and its name, and not in its vector,
// as they are not in the vector today's arm matches: a vector of the two beside the markdown would
// pass Postgres's 1 MB limit where the markdown's alone does not, and search_vector would then
// keep only the markdown's first half. A strict function is never handed a null: a null spec is
// the empty spec, a null markdown the empty markdown, and a null vector the empty vector.
func newSearchItemSources(form versions.Form) []searchItemSource {
	return withSearchItemStatements([]searchItemSource{
		{
			kind: "issue",
			columns: `i.key, i.project_key, i.key, i.created_by::text, i.created_at, 'issue', i.key,
		       i.key, i.title,
		       search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
		         search_document_text(coalesce(issue_embedding_spec(i.key), '')),
		       coalesce(i.search, ''::tsvector)::text`,
			from: `issues i`,
			versions: `i.xmin::text || ' ' || coalesce((
		         select v.artifact_id::text || ':' || v.number || ':' || v.xmin::text
		           from artifacts a join artifact_versions v on v.artifact_id = a.id
		          where a.issue_key = i.key and a.is_primary
		          order by v.number desc
		          limit 1), 'none')`,
			key: "i.key", keyType: "text",
			nameParts: SearchNameOfIssue,
		},
		{
			kind: "document",
			columns: `a.id::text, a.project_key, a.issue_key, a.created_by::text, d.created_at, 'artifact', a.ref_key,
		       a.name, a.slug,
		       search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(coalesce(` + form.TextOf("v") + `, '')),
		       coalesce(d.search, ''::tsvector)::text`,
			from: `artifacts a
		  join projects p on p.key = a.project_key
		  join document_search d on d.artifact_id = a.id
		  join artifact_versions v on v.artifact_id = a.id and v.number = d.number`,
			versions: `a.xmin::text || ' ' || d.xmin::text || ' ' || v.artifact_id::text || ':' || v.number || ':' || v.xmin::text`,
			filter:   `a.kind = 'doc'`,
			key:      "a.id", keyType: "uuid",
			nameParts: SearchNameOfDocument,
		},
		{
			kind: "comment",
			columns: `c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author::text,
		       coalesce(c.edited_at, c.created_at), 'comment', c.id::text,
		       '', '',
		       search_text(c.body),
		       coalesce(c.search, ''::tsvector)::text`,
			from: `comments c
		  left join issues i on i.key = c.issue_key
		  left join artifacts a on a.id = c.artifact_id`,
			versions: `c.xmin::text`,
			key:      "c.id", keyType: "uuid",
		},
		{
			kind: "ask",
			columns: `k.id::text, coalesce(i.project_key, a.project_key), k.issue_key, k.author::text,
		       coalesce(k.edited_at, k.created_at), 'ask', k.id::text,
		       '', '',
		       search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)),
		       coalesce(k.search, ''::tsvector)::text`,
			from: `asks k
		  left join issues i on i.key = k.issue_key
		  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)`,
			versions: `k.xmin::text`,
			key:      "k.id", keyType: "uuid",
		},
		{
			kind: "message",
			columns: `m.id::text, i.project_key, m.issue_key, m.author::text,
		       coalesce(m.edited_at, m.created_at), 'message', m.id::text,
		       '', '',
		       search_text(m.body),
		       coalesce(m.search, ''::tsvector)::text`,
			from: `messages m
		  join issues i on i.key = m.issue_key`,
			versions: `m.xmin::text`,
			key:      "m.id", keyType: "uuid",
		},
	})
}

// searchItemSources are the sources over the head's schema (versions.HeadForm), which the
// server's worker and the fill read, and baseSearchItemSources the sources over the previous
// release's (versions.BaseForm), which dispatch-seed's drain reads on a database it fills with
// --no-migrate. Both are built once.
var (
	searchItemSources     = newSearchItemSources(versions.HeadForm)
	baseSearchItemSources = newSearchItemSources(versions.BaseForm)
)

// searchItemSourcesOf is the sources over a database of form.
func searchItemSourcesOf(form versions.Form) []searchItemSource {
	if form.HasTextForm() {
		return searchItemSources
	}
	return baseSearchItemSources
}

// where joins the kind's own filter to predicate.
func (source searchItemSource) where(predicate string) string {
	if source.filter == "" {
		return predicate
	}
	return source.filter + " and " + predicate
}

// selectOf is the source's statement with extra after its select list, and no where.
func (source searchItemSource) selectOf(extra string) string {
	return `
		select ` + source.columns + extra + `
		  from ` + source.from
}

// withSearchItemStatements sets each source's five statements from its parts and answers the
// sources.
func withSearchItemStatements(sources []searchItemSource) []searchItemSource {
	for at := range sources {
		source := &sources[at]
		source.selected = source.selectOf("")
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
		// The column list names byIDsQuery's answer in the order searchItemSource gives it. Every
		// function the source computes its text with is immutable or stable, so the planner folds
		// the subquery into this one and computes no text that nothing reads.
		source.liveQuery = `
		select r.id, coalesce(r.project_key, ''), coalesce(r.issue_key, ''), r.node_kind, r.node_id,
		       tsvector_to_array(` + searchItemWords("r.search") + `)
		  from (` + source.byIDsQuery + `
		       ) as r ` + searchItemSourceColumns
	}
	return sources
}

// searchItemSourceColumns names the columns of a source's statement in the order searchItemSource
// gives them.
const searchItemSourceColumns = `(id, project_key, issue_key, author, written_at, node_kind, node_id, first, second, text, search)`

// SearchItemQueuedLiveRowsSQL is a select of the row each item of queued would have were the
// worker to take it now, as SearchItemLiveRows answers it, for the items of project alone. queued
// names a relation of the caller's statement with the columns kind and id, as a row of
// search_items_queue names an item, and project is an expression of a project's key. It answers
// kind, id, issue_key (null for none), node_kind, node_id and words: each kind from its source's
// own from and joins (searchItemSources), its key among queued's ids of its kind, its project
// expression equal to project, and its words made by searchItemWords from its search text.
//
// Each kind's select is a subquery of its own fenced by `offset 0`, so the planner pushes none of
// the caller's conditions into it, and makes its select list once for each row it answers, after
// its where has held the row to project: no word is made for another project's item, nor twice
// for one row, whatever the caller tests of the words. Inside the fence the source's statement is
// folded into the select, as liveQuery's is, so no text is computed.
func SearchItemQueuedLiveRowsSQL(queued, project string) string {
	return searchItemQueuedSQL(queued, project, false,
		`r.issue_key, r.node_kind, r.node_id, `+searchItemWords("r.search")+` as words`)
}

// SearchItemQueuedVersionsSQL is SearchItemQueuedLiveRowsSQL answering, in place of each item's
// issue, node and words, the versions of the rows they are made of (searchItemSource.versions):
// kind, id and versions, for the items of queued that would have a row of project were the worker
// to take them now, read through the same from, joins and filter, and with no word made.
func SearchItemQueuedVersionsSQL(queued, project string) string {
	return searchItemQueuedSQL(queued, project, true, `r.versions`)
}

// searchItemQueuedSQL is the select SearchItemQueuedLiveRowsSQL describes, answering the kind and
// then columns, a select list over each kind's row r, which holds the source's versions where
// versions says so.
func searchItemQueuedSQL(queued, project string, versions bool, columns string) string {
	selects := make([]string, len(searchItemSources))
	for at, source := range searchItemSources {
		kind := QuoteLiteral(source.kind)
		ids := `array(select q.id from ` + queued + ` q where q.kind = ` + kind + `)::` + source.keyType + `[]`
		selected, named := source.selected, searchItemSourceColumns
		if versions {
			selected = source.selectOf(`,
		       ` + source.versions)
			named = strings.TrimSuffix(searchItemSourceColumns, ")") + `, versions)`
		}
		selects[at] = `(
		select ` + kind + `::text as kind, r.id, ` + columns + `
		  from (` + selected + `
		 where ` + source.where(source.key+` = any(`+ids+`)`) + `
		       ) as r ` + named + `
		 where r.project_key = ` + project + `
		offset 0)`
	}
	return strings.Join(selects, `
		union all `)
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

// searchItemWords is the one expression that makes a row's stored words out of the search text
// its source answers (searchItemSource): the upsert stores what it makes, and the pick's rebuild
// of a queued item (SearchItemQueuedLiveRowsSQL) and SearchItemLiveRows read its words through
// it, so an item holds the same words before the worker takes it as after.
func searchItemWords(search string) string { return search + "::tsvector" }

// upsertSearchItemsQuery writes a batch of items, one array a column, as one statement. An item
// whose row holds every value already writes nothing - the `where` refuses the update - so a
// worker that reads an item again after a write that changed none of its values (an edit
// that left the text as it was, an artifact's write of a column the row does not hold) and a
// fill that passes an item the worker already wrote leave the row's tuple as it is: every
// rewrite of a row costs an entry in the bm25 indexes on the table.
var upsertSearchItemsQuery = `
	insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
	select u.kind, u.id, u.project_key, u.issue_key, u.author::jsonb, u.written_at, u.node_kind, u.node_id, u.name, u.text,
	       ` + searchItemWords("u.search") + `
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
// access/store.go key theirs.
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
// with the commit, so a batch that fails leaves them for the next one. form is the database's
// (searchItemSourcesOf): versions.HeadForm for the server's worker, and the form dispatch-seed
// read (versions.ReadForm) for its drain of a database it may fill with the previous release's
// schema.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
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
	for _, source := range searchItemSourcesOf(form) {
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

// SearchItemKey is an item as search_items keys it and as a row of search_items_queue names it:
// its kind and its id.
type SearchItemKey struct{ Kind, ID string }

// SearchItemLiveRow is the row of search_items the worker would write for an item now, as much
// of it as a count of its words reads: its key, its project and its issue ("" for none), the node
// refs.VisibleEnd reads for it, and its words.
type SearchItemLiveRow struct {
	Kind, ID, ProjectKey, IssueKey, NodeKind, NodeID string
	Words                                            []string
}

// SearchItemLiveRows answers the row each of keys would have were the worker to take it now: read
// from the worker's own source of its kind (searchItemSources) and with the words searchItemWords
// makes, which is what the upsert stores, on q, the caller's transaction, so in its snapshot. A
// key whose item is gone or no longer searched (a document turned image, a message whose issue
// went) has no row, as the worker deletes that item's row, and so does a key of a kind no source
// reads. Each item is answered once, however many of keys name it.
//
// Only tests call it: it is their oracle of the worker's source and word function, read in Go one
// kind at a time, which the pick's rebuild (SearchItemQueuedLiveRowsSQL) is held to.
func SearchItemLiveRows(ctx context.Context, q Queryer, keys []SearchItemKey) ([]SearchItemLiveRow, error) {
	ids := map[string][]string{}
	for _, key := range keys {
		ids[key.Kind] = append(ids[key.Kind], key.ID)
	}
	var live []SearchItemLiveRow
	for _, source := range searchItemSources {
		if len(ids[source.kind]) == 0 {
			continue
		}
		read, err := readSearchItemLiveRows(ctx, q, source, ids[source.kind])
		if err != nil {
			return nil, err
		}
		live = append(live, read...)
	}
	return live, nil
}

// readSearchItemLiveRows runs source's liveQuery over ids and answers its rows.
func readSearchItemLiveRows(ctx context.Context, q Queryer, source searchItemSource, ids []string) ([]SearchItemLiveRow, error) {
	rows, err := q.Query(ctx, source.liveQuery, ids)
	if err != nil {
		return nil, fmt.Errorf("read the live %s items: %w", source.kind, err)
	}
	defer rows.Close()
	var live []SearchItemLiveRow
	for rows.Next() {
		row := SearchItemLiveRow{Kind: source.kind}
		if err := rows.Scan(&row.ID, &row.ProjectKey, &row.IssueKey, &row.NodeKind, &row.NodeID, &row.Words); err != nil {
			return nil, fmt.Errorf("read a live %s item: %w", source.kind, err)
		}
		live = append(live, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live %s items: %w", source.kind, err)
	}
	return live, nil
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
// newKind says so, in a pass whose batches read at most most and should hold the lock for target
// at most (SearchItemsFillBatchTarget for the fill): one item where the batch moved to the next
// kind; where the batch held the lock past target, size scaled down by target over held, and
// never fewer than one; where it held it for under half of target, twice size, and never more
// than most; and size again in between. FillSearchItems starts every pass at one item, a pass
// that resumes too, and the size is the running pass's own: it stores none.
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
func nextSearchItemsFillBatch(size, most int, target, held time.Duration, newKind bool) int {
	switch {
	case newKind:
		return 1
	case held > target:
		return max(int(time.Duration(size)*target/held), 1)
	case held < target/2:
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
		size = nextSearchItemsFillBatch(size, SearchItemsFillBatch, SearchItemsFillBatchTarget, batch.held, batch.newKind)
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
// It takes the shared lock (lockSearchItemsQuery) before it reads anything, then the cursor,
// then up to limit items of the cursor's kind past the cursor's id, in key order, from the kind's
// source: the very read the worker makes, by keyset rather than by id. It writes them and moves
// the cursor to the last id it read. A batch that read fewer than limit has read the kind to its
// end, and moves the cursor to the next kind, at its start; after the message kind, the last, it
// records the pass done and when.
func (s *Store) fillSearchItemsBatch(ctx context.Context, limit int) (searchItemsFillBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("begin a search items fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return searchItemsFillBatchResult{}, fmt.Errorf("take the search items lock: %w", err)
	}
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
// search_items_bm25_fingerprint and search_items_bm25_config and reads search_items_bm25_terms,
// and the read of the batch's cursor in search_items_bm25_terms_fill (fillBM25CountsBatch), all from
// migration 20261222224943. The batch's scan and write also call search_items_bm25_min_bytes and
// search_items_bm25_terms_of, and the fingerprint again, and their errors do not pass through it: a
// missing search_items_bm25_min_bytes or search_items_bm25_terms_of, or a function dropped after
// the reopen, fails the batch, which the fill logs and tries again after its retry, five minutes
// (api's searchItemsFillRetry). A fingerprint already missing at the reopen fails the reopen, which
// stops the fill.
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
	if err := s.Pool.QueryRow(ctx, `select done from search_items_bm25_terms_fill`).Scan(&done); err != nil {
		return false, fmt.Errorf("read BM25 count fill progress: %w", progressRowGone(ErrBM25CountsFillGone, err))
	}
	return done, nil
}

// reopenStaleBM25CountsFillQuery records a finished fill unfinished, from the first key, when a
// stored row of search_items_bm25_terms carries a stamp other than the current fingerprint. The
// smallest and the largest stamp are each one read of the stamp index's end
// (search_items_bm25_terms_stamp), so a database whose rows all carry the current stamp pays two
// index reads rather than a scan. An empty table has no smallest stamp, and reopens nothing.
const reopenStaleBM25CountsFillQuery = `
	with current_stamp as (select search_items_bm25_fingerprint(search_items_bm25_config()) as stamp)
	update search_items_bm25_terms_fill f
	   set kind = '', id = '', done = false, completed_at = null
	  from current_stamp
	 where f.done
	   and ((select min(c.stamp) from search_items_bm25_terms c) <> current_stamp.stamp
	     or (select max(c.stamp) from search_items_bm25_terms c) <> current_stamp.stamp)`

// ReopenStaleBM25CountsFill reopens a finished fill when the stored counts were computed under
// another fingerprint: a server major version, a pg_textsearch version, a collation version or a
// text-search configuration that changed since they were written. The boot calls it before it
// reads whether the fill is done (api.RunBM25CountsFill), so a fingerprint change repairs itself
// on the next boot rather than waiting for an operator to reset the record. The ordinary fill
// then rewrites each long row whose stamp differs (fillBM25CountsBatch); force stays as it was. A
// fill still running is left as it is: rows before its cursor that a fingerprint change made stale
// keep the old stamp until the first boot after the fill finishes, and the read scores them from
// their text until then, which costs time and changes no answer.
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
	return nextSearchItemsFillBatch(min(size, int(batch.written)), SearchItemsFillBatch, SearchItemsFillBatchTarget, batch.held, false)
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
	  left join search_items_bm25_terms c on (c.kind, c.id) = (s.kind, s.id)
	 where (s.kind, s.id) > ($1, $2)
	 order by s.kind, s.id
	 limit $4`

// bm25CountsFillLockQuery holds the named items' rows FOR SHARE until the batch commits, in a
// statement of its own before the batch counts any text. A writer that holds no search items lock
// and changes a text meanwhile either committed before this lock, or waits for the batch's commit
// and its own trigger then replaces the batch's counts. The counting statements after it run in new
// snapshots of the batch's READ COMMITTED transaction, so they read the text this lock holds, the
// newest committed. Counting in the statement that takes the lock would not: PostgreSQL re-checks a
// row it waited on at its newest version but keeps what a function of the row already computed, so
// a text changed while the statement waited kept the old text's counts under the current stamp,
// which no later fill repairs (TestBM25CountsFillCountsTheTextAWriterCommittedWhileItWaited).
const bm25CountsFillLockQuery = `
	select 1
	  from search_items s
	  join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	   for share of s`

// bm25CountsFillWriteQuery writes the counts of the named items whose text is long, after
// bm25CountsFillLockQuery holds their rows.
const bm25CountsFillWriteQuery = `
	insert into search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
	select s.kind, s.id, t.lexemes, t.counts, t.length, (select search_items_bm25_fingerprint(search_items_bm25_config()))
	  from search_items s
	  join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	 cross join lateral search_items_bm25_terms_of(s.text) t
	 where octet_length(s.text) > search_items_bm25_min_bytes()
	on conflict (kind, id) do update
	   set lexemes = excluded.lexemes, counts = excluded.counts, length = excluded.length, stamp = excluded.stamp`

// bm25CountsFillClearQuery deletes the counts of the named items whose text is at or below the
// threshold, after bm25CountsFillLockQuery holds their rows.
const bm25CountsFillClearQuery = `
	delete from search_items_bm25_terms c
	 using search_items s
	  join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	 where (c.kind, c.id) = (s.kind, s.id)
	   and octet_length(s.text) <= search_items_bm25_min_bytes()`

// moveBM25CountsFillQuery moves the cursor, and records the pass finished, its force cleared,
// where $3 says so.
const moveBM25CountsFillQuery = `
	update search_items_bm25_terms_fill
	   set kind = $1, id = $2, done = $3,
	       force = case when $3 then false else force end,
	       completed_at = case when $3 then now() end`

// fillBM25CountsBatch runs one batch of the BM25 counts fill in a READ COMMITTED transaction of its
// own: under the search items lock it reads the cursor, scans up to SearchItemsFillBatch items past
// it (bm25CountsFillScanQuery), and writes or clears the counts of at most limit of those that need
// work, stopping at the end of a kind, having first held those items' rows
// (bm25CountsFillLockQuery). Only the first item of a new kind is written in the batch that reaches
// it, so a run of cheap rows does not make the next kind's first batch tokenize a full batch of
// long texts.
func (s *Store) fillBM25CountsBatch(ctx context.Context, limit int) (searchItemsFillBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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
	if err := tx.QueryRow(ctx, `select kind, id, done, force from search_items_bm25_terms_fill for update`).Scan(&kind, &id, &done, &force); err != nil {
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
		return searchItemsFillBatchResult{}, fmt.Errorf("finish reading BM25 fill batch: %w", err)
	}
	var written int64
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, bm25CountsFillLockQuery, kinds, ids); err != nil {
			return searchItemsFillBatchResult{}, fmt.Errorf("hold the BM25 fill batch's rows: %w", err)
		}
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
