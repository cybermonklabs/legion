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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// SearchNameWords is the one normalization of the name field: the words of text in lower case,
// with each `-`, `_`, `.` and `/` read as a space, each run of white space read as one space, and
// no space at either end. Every stored name goes through it (SearchNameOfIssue,
// SearchNameOfDocument), and so must a query's typed name, so that `Infra_Controller` and
// `infra-controller` are the one name `infra controller`. PostgreSQL's parser reads
// "dispatch/legion" or "main.go" as one token, so a name left whole there would match none of its
// words.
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

func SearchNameOfIssue(key, title string) string {
	return SearchNameWords(key + " " + title)
}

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

var searchDocumentNameEndings = []string{"md", "markdown"}

// SearchDocumentNameWords reads a search's words as SearchNameOfDocument stores a document's name,
// for the endings of searchDocumentNameEndings: each word, between white space and quotes and
// without the punctuation at its end, loses such an ending where documentNameExtension reads it as
// the ending of the word together with the word before it, so `Quokka .md` loses its `.md` as
// `Quokka.md` does. Every other ending stays, so `go.mod` and `package.json` keep their meaning.
func SearchDocumentNameWords(text string) string {
	words := strings.FieldsFunc(text, func(r rune) bool { return r == '"' || unicode.IsSpace(r) })
	for i, word := range words {
		word = strings.TrimRightFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		before := ""
		if i > 0 {
			before = words[i-1] + " "
		}
		if stem, extension := documentNameExtension(before + word); slices.Contains(searchDocumentNameEndings, extension) {
			words[i] = stem[len(before):]
		}
	}
	return SearchNameWords(strings.Join(words, " "))
}

func searchDocumentText(body string) string {
	return "search_text(a.name) || ' ' || search_text(a.slug) || E'\\n' || " + body
}

// SearchDocumentHeadIn is the SQL expression that cuts the head, a document's name and slug, out of
// the text that searchDocumentText wrote. text and nodeID are the expressions of the row's columns.
// The `search` column holds the words of the body alone, so the words of the head are counted apart.
// A name can hold line breaks, so the head ends at a line break behind the slug and not at the first
// one. The answer is null where the text has none or more than one of those, since it then does not
// tell where the head ends.
//
// Without the two `offset 0`, PostgreSQL writes the slug and the parts out at each place that names
// them, and works them out again there.
func SearchDocumentHeadIn(text, nodeID string) string {
	return `(select case when cardinality(cut.parts) = 2 then cut.parts[1] || ' ' || cut.slug end
	          from (select string_to_array(` + text + `, ' ' || named.slug || E'\n') as parts, named.slug
	                  from (select search_text(split_part(` + nodeID + `, '/', -1)) as slug offset 0) named offset 0) cut)`
}

// SearchDocumentNameStemSQL is the SQL of the text name without an ending of
// searchDocumentNameEndings, in any case, and of name itself where it has none.
func SearchDocumentNameStemSQL(name string) string {
	return `regexp_replace(` + name + `, '\.(` + strings.Join(searchDocumentNameEndings, "|") + `)$', '', 'i')`
}

type searchItemSource struct {
	kind         string
	selected     string
	filter       string
	key, keyType string
	fileText     bool
	nameParts    func(first, second string) string

	byIDsQuery string
}

func newSearchItemSources(form versions.Form) []searchItemSource {
	return withSearchItemStatements([]searchItemSource{
		{
			kind: "issue",
			selected: `
		select i.key, i.project_key, i.key, i.created_by::text, i.created_at, 'issue', i.key,
		       i.key, i.title,
		       search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
		         search_document_text(coalesce(issue_embedding_spec(i.key), '')),
		       issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))::text
		  from issues i`,
			key: "i.key", keyType: "text",
			nameParts: SearchNameOfIssue,
		},
		{
			kind: "document",
			selected: `
		select a.id::text, a.project_key, a.issue_key, a.created_by::text, d.created_at, 'artifact', a.ref_key,
		       a.name, a.slug,
		       ` + searchDocumentText("search_document_text(coalesce("+form.TextOf("v")+", ''))") + `,
		       search_vector('', search_document_text(coalesce(` + form.TextOf("v") + `, '')))::text
		  from artifacts a
		  join projects p on p.key = a.project_key
		  join document_search d on d.artifact_id = a.id
		  join artifact_versions v on v.artifact_id = a.id and v.number = d.number`,
			filter: `a.kind = 'doc'`,
			key:    "a.id", keyType: "uuid",
			nameParts: SearchNameOfDocument,
		},
		{
			kind: "document",
			selected: `
		select a.id::text, a.project_key, a.issue_key, a.created_by::text, v.created_at, 'artifact', a.ref_key,
		       a.name, a.slug,
		       ` + searchDocumentText("t.text") + `,
		       search_vector('', t.text)::text
		  from artifacts a
		  join projects p on p.key = a.project_key
		  join file_text f on f.artifact_id = a.id and f.state = 'text'
		  join artifact_versions v on v.artifact_id = a.id and v.number = f.number
		  -- A left join, since Postgres copies a cross join's expression into both columns that
		  -- read it and so converts the text twice.
		  left join lateral (select search_document_text(f.text) as text) t on true`,
			filter: `a.kind = 'file'`,
			key:    "a.id", keyType: "uuid",
			fileText:  true,
			nameParts: SearchNameOfDocument,
		},
		{
			kind: "comment",
			selected: `
		select c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author::text,
		       coalesce(c.edited_at, c.created_at), 'comment', c.id::text,
		       '', '',
		       search_text(c.body),
		       search_vector('', search_text(c.body))::text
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
		       search_vector('', search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)))::text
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
		       search_vector('', search_text(m.body))::text
		  from messages m
		  join issues i on i.key = m.issue_key`,
			key: "m.id", keyType: "uuid",
		},
	})
}

var (
	searchItemSources     = newSearchItemSources(versions.HeadForm)
	baseSearchItemSources = newSearchItemSources(versions.BaseForm)
)

func searchItemSourcesOf(form versions.Form) []searchItemSource {
	if form.HasTextForm() {
		return searchItemSources
	}
	return baseSearchItemSources
}

func (source searchItemSource) where(predicate string) string {
	if source.filter == "" {
		return predicate
	}
	return source.filter + " and " + predicate
}

func withSearchItemStatements(sources []searchItemSource) []searchItemSource {
	for at := range sources {
		source := &sources[at]
		source.byIDsQuery = source.selected + `
		 where ` + source.where(source.key+` = any($1::`+source.keyType+`[])`)
	}
	return sources
}

type searchItem struct {
	kind, id                     string
	projectKey, issueKey, author *string
	writtenAt                    time.Time
	nodeKind, nodeID, name, text string
	search                       string
}

func readSearchItems(ctx context.Context, tx pgx.Tx, source searchItemSource, ids []string) ([]searchItem, error) {
	rows, err := tx.Query(ctx, source.byIDsQuery, ids)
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

func upsertSearchItems(ctx context.Context, tx pgx.Tx, items []searchItem) (int64, error) {
	if len(items) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, upsertSearchItemsQuery, searchItemColumnsOf(items)...)
	if err != nil {
		return 0, fmt.Errorf("write %d search items: %w", len(items), err)
	}
	return tag.RowsAffected(), nil
}

func searchItemColumnsOf(items []searchItem) []any {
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
	return []any{kinds, ids, projectKeys, issueKeys, authors, writtenAts, nodeKinds, nodeIDs, names, texts, searches}
}

const lockSearchItemsQuery = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`

// SearchItemKey is an item as search_items keys it and as a row of search_items_queue names it:
// its kind and its id.
type SearchItemKey struct{ Kind, ID string }

func lockSearchItems(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, lockSearchItemsQuery); err != nil {
		return fmt.Errorf("take the search items lock: %w", err)
	}
	return nil
}

// BM25CountsFillBatch is the most items one transaction of FillBM25CountsWhen reads and writes. A
// pass starts at one item, and each kind at one item again, and climbs to it while its batches
// run short of BM25CountsFillBatchTarget (NextTimedBatch). 200 is small enough that the worker
// waits for one batch rather than for a stretch of the pass, while each batch's fixed costs - its
// commit, the `for update` of the cursor, one descent of the primary key - are paid once for 200
// items. It is a bound and not a measured optimum for this table.
const BM25CountsFillBatch = 200

// BM25CountsFillBatchTarget is how long one batch of the fill may hold the search items lock
// before the next batch reads fewer items (NextTimedBatch).
//
// Why a time and not a count. The worker and the fill take one lock (lockSearchItemsQuery), so a
// worker batch that comes while a fill batch holds it waits for that batch's commit: the fill
// batch's length is added to the way to the table of every write whose queue row that worker
// batch takes. That way, from a person's commit to the item's row, is bounded at two seconds at
// p95, and the worker's one-second tick takes up to half of it before any batch runs. How long a
// batch holds the lock is set by the size of its items, not by their count - a document's text is
// its whole markdown - and a count that is short for issues and comments is long for documents of
// hundreds of KB. 250 ms, an eighth of the two seconds, leaves the tick, a worker batch of ordinary
// items and the one fill batch it can wait behind well inside them, and is still long beside the
// fixed costs each batch pays, which a shorter target would pay for fewer items. A worker batch of
// long items can hold the lock for the two seconds by itself (SearchItemsQueueBatchTarget).
const BM25CountsFillBatchTarget = 250 * time.Millisecond

const bm25CountsFillProgressEvery = 30 * time.Second

const bm25CountsFillBlockedRest = 100 * time.Millisecond

type bm25CountsFillBatchResult struct {
	written           int64
	finished, newKind bool
	blocked           bool
	held              time.Duration
}

// ErrBM25CountsFillGone is the BM25 counts fill's sentinel: the fill's progress row gone, or a
// table or function a statement uses missing, on the three statements that pass through
// ProgressRowGone, and the fill then stops for good (api's ProgressRowGone). They are the read of
// done (BM25CountsFillDone), the reopen (ReopenStaleBM25CountsFill), which calls
// search_items_bm25_fingerprint and search_items_bm25_config and reads search_items_bm25_terms,
// and the read of the batch's cursor in search_items_bm25_terms_fill (fillBM25CountsBatch), all from
// migration 20261218160046. The batch's scan and write also call search_items_bm25_min_bytes and
// search_items_bm25_terms_of, and the fingerprint again, and their errors do not pass through it: a
// missing search_items_bm25_min_bytes or search_items_bm25_terms_of, or a function dropped after
// the reopen, fails the batch, which the fill logs and tries again at its next look, about a
// minute later (search.RunSearchCounts). A fingerprint already missing at the reopen fails the reopen,
// which stops the fill.
var ErrBM25CountsFillGone = errors.New("the BM25 counts fill cannot read its progress row, or a table or function it uses is missing")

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
		return false, fmt.Errorf("read BM25 count fill progress: %w", ProgressRowGone(ErrBM25CountsFillGone, err))
	}
	return done, nil
}

// KeywordListReady reads whether the one keyword list has what it reads: the finished fill of the
// BM25 counts, and search_items_unwritten, which no boot makes again once its down file has run.
func (s *Store) KeywordListReady(ctx context.Context) (bool, error) {
	var ready bool
	if err := s.Pool.QueryRow(ctx, `select done and to_regclass('public.search_items_unwritten') is not null from search_items_bm25_terms_fill`).Scan(&ready); err != nil {
		return false, fmt.Errorf("read whether the one keyword list has its tables: %w", err)
	}
	return ready, nil
}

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
// text-search configuration that changed since they were written. The boot of a process that runs the
// BM25 counts fill calls it before it reads whether the fill is done (search.RunSearchCounts), so a
// fingerprint change repairs itself on the next such boot rather than waiting for an operator to reset
// the record. The ordinary fill
// then rewrites each long row whose stamp differs (fillBM25CountsBatch); force stays as it was. A
// fill still running is left as it is: rows before its cursor that a fingerprint change made stale
// keep the old stamp until the first boot after the fill finishes, and the read scores them from
// their text until then, which costs time and changes no answer.
// It answers whether it reopened the fill.
func (s *Store) ReopenStaleBM25CountsFill(ctx context.Context) (bool, error) {
	tag, err := s.Pool.Exec(ctx, reopenStaleBM25CountsFillQuery)
	if err != nil {
		return false, fmt.Errorf("reopen the BM25 count fill for counts of another fingerprint: %w", ProgressRowGone(ErrBM25CountsFillGone, err))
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
// and commit the cursor with their writes. Where several writers share that lock
// (NewSearchItemsWriters), a batch locks its items as they do and stops before the first one that a
// writer holds. It calls pause before each batch; an error from pause
// ends the pass. A pass already finished costs one read of the record and writes no line.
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
		if now := time.Now(); now.Sub(said) >= bm25CountsFillProgressEvery {
			said = now
			slog.Info(bm25CountsFillWritingLine, "rows", written, "batches", batches, "batch", size, "elapsed", now.Sub(started))
		}
		rest := time.Since(batchStarted)
		if batch.blocked {
			rest = max(rest, bm25CountsFillBlockedRest)
		}
		if err := clock.Real().Sleep(ctx, rest); err != nil {
			return written, err
		}
	}
}

func nextBM25CountsFillBatch(size int, batch bm25CountsFillBatchResult) int {
	if batch.newKind || batch.written == 0 {
		return 1
	}
	return NextTimedBatch(min(size, int(batch.written)), BM25CountsFillBatch, batch.held, BM25CountsFillBatchTarget, false)
}

const bm25CountsFillScanQuery = `
	select s.kind, s.id,
	       case when octet_length(s.text) > search_items_bm25_min_bytes()
	            then $3 or counted.stamp is distinct from (select search_items_bm25_fingerprint(search_items_bm25_config()))
	            else counted.stamp is not null end
	  from search_items s
	 cross join lateral (select (select c.stamp from search_items_bm25_terms c where (c.kind, c.id) = (s.kind, s.id)) as stamp) counted
	 where (s.kind, s.id) > ($1, $2)
	 order by s.kind, s.id
	 limit $4`

const bm25CountsFillLockQuery = `
	select 1
	  from search_items s
	  join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	   for share of s`

func lockBM25CountsFillRows(ctx context.Context, tx pgx.Tx, kinds, ids []string) error {
	if err := ExecLockWait(ctx, tx, bm25CountsFillLockQuery, kinds, ids); err != nil {
		return fmt.Errorf("hold the BM25 fill batch's rows: %w", err)
	}
	return nil
}

const bm25CountsFillWriteQuery = `
	insert into search_items_bm25_terms (kind, id, lexemes, counts, length, stamp)
	select s.kind, s.id, t.lexemes, t.counts, t.length, (select search_items_bm25_fingerprint(search_items_bm25_config()))
	  from search_items s
	  join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	 cross join lateral search_items_bm25_terms_of(s.text) t
	 where octet_length(s.text) > search_items_bm25_min_bytes()
	on conflict (kind, id) do update
	   set lexemes = excluded.lexemes, counts = excluded.counts, length = excluded.length, stamp = excluded.stamp`

const bm25CountsFillClearQuery = `
	delete from search_items_bm25_terms c
	 using search_items s
	  join unnest($1::text[], $2::text[]) k(kind, id) on (s.kind, s.id) = (k.kind, k.id)
	 where (c.kind, c.id) = (s.kind, s.id)
	   and octet_length(s.text) <= search_items_bm25_min_bytes()`

const moveBM25CountsFillQuery = `
	update search_items_bm25_terms_fill
	   set kind = $1, id = $2, done = $3,
	       force = case when $3 then false else force end,
	       completed_at = case when $3 then now() end`

func (s *Store) fillBM25CountsBatch(ctx context.Context, limit int) (bm25CountsFillBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("begin BM25 count fill: %w", err)
	}
	defer tx.Rollback(ctx)
	shared := s.searchItemsShared()
	lock := lockSearchItems
	if shared {
		lock = shareSearchItems
	}
	if err := lock(ctx, tx); err != nil {
		return bm25CountsFillBatchResult{}, err
	}
	locked := s.clk().Now()
	var kind, id string
	var done, force bool
	if err := tx.QueryRow(ctx, `select kind, id, done, force from search_items_bm25_terms_fill for update`).Scan(&kind, &id, &done, &force); err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("read BM25 fill cursor: %w", ProgressRowGone(ErrBM25CountsFillGone, err))
	}
	if done {
		return bm25CountsFillBatchResult{finished: true, held: s.clk().Now().Sub(locked)}, nil
	}
	rows, err := tx.Query(ctx, bm25CountsFillScanQuery, kind, id, force, BM25CountsFillBatch)
	if err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("read BM25 fill batch: %w", err)
	}
	var kinds, ids []string
	var behind []SearchItemKey
	lastKind, lastID := kind, id
	seen, maxWrites := 0, max(1, limit)
	stopped, newKind := false, false
	for rows.Next() {
		var k, i string
		var needsWork bool
		if err := rows.Scan(&k, &i, &needsWork); err != nil {
			rows.Close()
			return bm25CountsFillBatchResult{}, fmt.Errorf("scan BM25 fill batch: %w", err)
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
			behind = append(behind, SearchItemKey{lastKind, lastID})
		}
		lastKind, lastID = k, i
		seen++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("finish reading BM25 fill batch: %w", err)
	}
	blocked := false
	if shared && len(ids) > 0 {
		free, err := lockSearchItemsUpToAHeldOne(ctx, tx, kinds, ids)
		if err != nil {
			return bm25CountsFillBatchResult{}, err
		}
		if free < len(ids) {
			lastKind, lastID = behind[free].Kind, behind[free].ID
			kinds, ids, stopped, blocked = kinds[:free], ids[:free], true, true
		}
	}
	var written int64
	if len(ids) > 0 {
		if err := lockBM25CountsFillRows(ctx, tx, kinds, ids); err != nil {
			return bm25CountsFillBatchResult{}, err
		}
		tag, err := tx.Exec(ctx, bm25CountsFillWriteQuery, kinds, ids)
		if err != nil {
			return bm25CountsFillBatchResult{}, fmt.Errorf("write BM25 counts: %w", err)
		}
		written = tag.RowsAffected()
		if tag, err = tx.Exec(ctx, bm25CountsFillClearQuery, kinds, ids); err != nil {
			return bm25CountsFillBatchResult{}, fmt.Errorf("clear BM25 counts of short texts: %w", err)
		}
		written += tag.RowsAffected()
	}
	if seen > 0 {
		kind, id = lastKind, lastID
	}
	finished := !stopped && seen < BM25CountsFillBatch
	if _, err := tx.Exec(ctx, moveBM25CountsFillQuery, kind, id, finished); err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("advance BM25 fill cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("commit BM25 fill: %w", err)
	}
	return bm25CountsFillBatchResult{written: written, finished: finished, newKind: newKind, blocked: blocked, held: s.clk().Now().Sub(locked)}, nil
}
