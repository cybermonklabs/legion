package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/poolguard"
)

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

type searchItemSource struct {
	// selected is the select list and the from clause, with no where.
	// filter is the predicate every row of the kind meets, "" where the joins alone decide.
	// key is the source's primary key, which the worker reads by, and keyType the type its values
	// compare as: text for an issue's key, uuid for the others.
	kind         string
	selected     string
	filter       string
	key, keyType string
	// nameParts makes the name from the two parts the statement answers; nil is the empty name
	// of a comment, an ask and a message.
	nameParts func(first, second string) string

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
		       search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(coalesce(` + form.TextOf("v") + `, '')),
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

const lockSearchItemsQuery = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`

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

type bm25CountsFillBatchResult struct {
	// written is the rows the batch inserted or changed.
	// finished is the pass recorded done, and newKind the cursor moved to the start of the next
	// kind, whose items no batch of the pass has read.
	written           int64
	finished, newKind bool
	// held is how long the batch held the shared lock on the store's clock (clk), from the moment
	// it had it to its commit: the time a worker batch that came meanwhile waited behind it.
	held time.Duration
}

// ErrBM25CountsFillGone is the BM25 counts fill's sentinel: the fill's progress row gone, or a
// table or function a statement uses missing, on the three statements that pass through
// progressRowGone, and the fill then stops for good (api's progressRowGone). They are the read of
// done (BM25CountsFillDone), the reopen (ReopenStaleBM25CountsFill), which calls
// search_items_bm25_fingerprint and search_items_bm25_config and reads search_items_bm25_terms,
// and the read of the batch's cursor in search_items_bm25_terms_fill (fillBM25CountsBatch), all from
// migration 20261218160046. The batch's scan and write also call search_items_bm25_min_bytes and
// search_items_bm25_terms_of, and the fingerprint again, and their errors do not pass through it: a
// missing search_items_bm25_min_bytes or search_items_bm25_terms_of, or a function dropped after
// the reopen, fails the batch, which the fill logs and tries again after its retry, five minutes
// (api's bm25CountsFillRetry). A fingerprint already missing at the reopen fails the reopen, which
// stops the fill.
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
		return false, fmt.Errorf("read BM25 count fill progress: %w", progressRowGone(ErrBM25CountsFillGone, err))
	}
	return done, nil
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
		if now := time.Now(); now.Sub(said) >= bm25CountsFillProgressEvery {
			said = now
			slog.Info(bm25CountsFillWritingLine, "rows", written, "batches", batches, "batch", size, "elapsed", now.Sub(started))
		}
		if err := clock.Real().Sleep(ctx, time.Since(batchStarted)); err != nil {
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
	            then $3 or c.kind is null
	              or c.stamp is distinct from (select search_items_bm25_fingerprint(search_items_bm25_config()))
	            else c.kind is not null end
	  from search_items s
	  left join search_items_bm25_terms c on (c.kind, c.id) = (s.kind, s.id)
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
	if err := lockSearchItems(ctx, tx); err != nil {
		return bm25CountsFillBatchResult{}, err
	}
	locked := s.clk().Now()
	var kind, id string
	var done, force bool
	if err := tx.QueryRow(ctx, `select kind, id, done, force from search_items_bm25_terms_fill for update`).Scan(&kind, &id, &done, &force); err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("read BM25 fill cursor: %w", progressRowGone(ErrBM25CountsFillGone, err))
	}
	if done {
		return bm25CountsFillBatchResult{finished: true, held: s.clk().Now().Sub(locked)}, nil
	}
	rows, err := tx.Query(ctx, bm25CountsFillScanQuery, kind, id, force, BM25CountsFillBatch)
	if err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("read BM25 fill batch: %w", err)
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
		}
		lastKind, lastID = k, i
		seen++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return bm25CountsFillBatchResult{}, fmt.Errorf("finish reading BM25 fill batch: %w", err)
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
	return bm25CountsFillBatchResult{written: written, finished: finished, newKind: newKind, held: s.clk().Now().Sub(locked)}, nil
}

const (
	planBindingSearchLease      = "plan-binding-search-backfill"
	planBindingHistoryTarget    = time.Second
	planBindingSpecIndex        = "public.search_text_versions_plan_binding_spec"
	planBindingSpecIndexTimeout = 30 * time.Minute
)

var errPlanBindingPaused = errors.New("plan binding search backfill is paused")
var errPlanBindingFenceBusy = errors.New("a search items writer still holds the cutover fence")

// RebuildPlanBindingSearch repairs the projections that predate the database normalizer.
// It runs after migrations and commits each keyset batch with its cursor. Cancel or pause
// the pass to stop at that boundary. Fresh writes use the SQL normalizer throughout.
func (s *Store) RebuildPlanBindingSearch(ctx context.Context) error {
	var present bool
	if err := s.Pool.QueryRow(ctx, `select to_regclass('public.plan_binding_search_backfill') is not null`).Scan(&present); err != nil {
		return fmt.Errorf("find plan binding search cursor: %w", err)
	}
	if !present {
		return errors.New("plan binding search has no backfill cursor; run the database migrations first")
	}
	var normalized string
	if err := s.Pool.QueryRow(ctx, `select public.search_document_text($1)`,
		"Literal :::ask{ in prose.\n\n[^a-b_c]: :::plan_task{#one needs=\"umbraflint\" issue=\"zkadjacent\"}\nCinnabar compass.\n:::\n").
		Scan(&normalized); err != nil {
		return fmt.Errorf("check the installed plan binding search normalizer: %w", err)
	}
	lower := strings.ToLower(normalized)
	if !strings.Contains(lower, "cinnabar") || strings.Contains(lower, "umbraflint") || strings.Contains(lower, "zkadjacent") {
		return errors.New("the installed search normalizer must omit plan bindings in footnotes before it removes ask markup")
	}
	form, err := versions.ReadForm(ctx, s.Pool)
	if err != nil {
		return err
	}
	if !duty.Exclusive(ctx, nil, s.Pool, planBindingSearchLease, time.Time{}, 0, func(ctx context.Context) {
		if err = s.preparePlanBindingSpecIndex(ctx); err == nil {
			err = s.rebuildPlanBindingSearch(ctx, form)
		}
	}) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.New("could not hold the plan binding search backfill lease")
	}
	return err
}

func (s *Store) preparePlanBindingSpecIndex(ctx context.Context) (err error) {
	var pending, valid bool
	if err := s.Pool.QueryRow(ctx, `
		select b.phase <> 'done' and not b.paused,
		       coalesce(i.indisvalid and i.indisready and i.indislive, false)
		  from public.plan_binding_search_backfill b
		  left join pg_catalog.pg_index i on i.indexrelid = to_regclass($1)
		       and i.indrelid = 'public.search_text_versions'::regclass
		 where b.singleton`, planBindingSpecIndex).Scan(&pending, &valid); err != nil {
		return fmt.Errorf("check the plan binding search repair index: %w", err)
	}
	if !pending || valid {
		return nil
	}
	build, cancel := context.WithTimeout(ctx, planBindingSpecIndexTimeout)
	defer cancel()
	pooled, err := s.acquireIndexBuildSession(build, SearchIndexLockKey, ErrSearchIndexBuildHeld)
	if err != nil {
		return fmt.Errorf("take a dedicated session for the plan binding search repair index: %w", err)
	}
	defer func() {
		err = s.finishIndexBuildSession(ctx, pooled, SearchIndexLockKey, searchIndexKeyName, err)
	}()
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	migration := pgmigrate.Migration{
		Name: "plan binding search repair index", NonTransactional: true,
		SQL: `create index concurrently if not exists search_text_versions_plan_binding_spec
			on public.search_text_versions (spec_artifact_id, spec_version)
			where kind = 'issue' and spec_artifact_id is not null`,
	}
	began := time.Now()
	if err := locking.ExecNonTransactional(build, pooled.Conn(), migration, nil); err != nil {
		return fmt.Errorf("build the plan binding search repair index: %w", err)
	}
	slog.Info("dispatch: built plan binding search repair index", "duration", time.Since(began))
	return nil
}

func (s *Store) rebuildPlanBindingSearch(ctx context.Context, form versions.Form) error {
	size := 1
	for {
		began := time.Now()
		batch, err := s.rebuildPlanBindingBatch(ctx, form, size)
		elapsed := time.Since(began)
		target, measured := planBindingHistoryTarget, elapsed
		if batch.phase == "current" {
			target, measured = BM25CountsFillBatchTarget, max(batch.publishing, elapsed/4)
		}
		switch {
		case errors.Is(err, errPlanBindingFenceBusy) || planBindingLockBusy(err):
			size = 1
			elapsed = max(elapsed, BM25CountsFillBatchTarget)
		case size > 1 && err != nil && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || ReadCancellation(ctx, err) == TimedOut):
			size = max(size/2, 1)
		case err != nil:
			return err
		default:
			size = NextTimedBatch(size, BM25CountsFillBatch, measured, target, batch.phase != batch.next)
			slog.Info("dispatch: committed plan binding search batch", "phase", batch.phase,
				"next", batch.next, "rows", batch.rows, "written", batch.written,
				"duration", elapsed, "publish", batch.publishing)
			if batch.next == "done" {
				return nil
			}
		}
		if err := s.clk().Sleep(ctx, 3*elapsed); err != nil {
			return err
		}
	}
}

func planBindingLockBusy(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

type planBindingBatch struct {
	phase, next string
	rows        int
	written     int64
	publishing  time.Duration
}

func (s *Store) rebuildPlanBindingBatch(ctx context.Context, form versions.Form, limit int) (planBindingBatch, error) {
	var result planBindingBatch
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	var after *string
	var seq int
	var paused bool
	err = tx.QueryRow(ctx, `select phase, after_key, after_seq, paused
		from public.plan_binding_search_backfill where singleton`).Scan(&result.phase, &after, &seq, &paused)
	if err != nil {
		return result, fmt.Errorf("read the plan binding search cursor: %w", err)
	}
	result.next = result.phase
	if result.phase == "done" {
		return result, nil
	}
	if paused {
		return result, errPlanBindingPaused
	}
	previousKey, previousSeq := after, seq

	var prepare, write, next string
	target := planBindingHistoryTarget
	switch result.phase {
	case "fence":
		next = "current"
		target = BM25CountsFillBatchTarget
	case "current":
		prepare, write, next = planBindingCurrentPage(form), planBindingPublishCurrent, "history"
		target = BM25CountsFillBatchTarget
	case "versions":
		prepare, write, next = planBindingVersionPage(form), planBindingPublishVersions, "done"
	case "history":
		// A compact issue row references its artifact vector until it is made whole.
		// Correct issue rows first; the compactor only reuses a byte-identical vector.
		prepare, write, next = planBindingHistoryPage(form), planBindingPublishHistory, "versions"
	default:
		return result, fmt.Errorf("unknown plan binding search backfill phase %q", result.phase)
	}
	if result.phase == "versions" || result.phase == "history" {
		var end context.CancelFunc
		ctx, end = context.WithTimeout(ctx, planBindingHistoryTarget)
		defer end()
	}
	var prepared []byte
	if prepare != "" {
		// A materialized primary-key page limits the rows before any Markdown is inspected.
		if err := tx.QueryRow(ctx, prepare, after, seq, limit).Scan(&after, &seq, &result.rows, &prepared); err != nil {
			return result, fmt.Errorf("prepare %s plan binding search batch: %w", result.phase, err)
		}
	}
	if result.rows < limit {
		result.next, after, seq = next, nil, 0
	}

	began := time.Now()
	writeCtx, cancel := context.WithTimeout(ctx, target)
	defer cancel()
	if _, err := tx.Exec(writeCtx, `select set_config('lock_timeout', '100ms', true),
		set_config('statement_timeout', least($1::bigint, coalesce(nullif(
		    (select setting::bigint from pg_catalog.pg_settings where name = 'statement_timeout'), 0), $1))::text, true)`,
		target.Milliseconds()); err != nil {
		return result, err
	}
	if err := tx.QueryRow(writeCtx, `select paused from public.plan_binding_search_backfill where singleton
		and phase = $1 and after_key is not distinct from $2::text and after_seq = $3 for update`,
		result.phase, previousKey, previousSeq).Scan(&paused); err != nil {
		return result, fmt.Errorf("recheck the plan binding search cursor before publishing: %w", err)
	}
	if paused {
		return result, errPlanBindingPaused
	}
	switch {
	case result.phase == "fence":
		// Drain writes that could have called the old normalizer before the catalog commit.
		// The fence reads no document or version and takes each lock without waiting.
		var searchIdle bool
		if err := tx.QueryRow(writeCtx, `select pg_try_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`).
			Scan(&searchIdle); err != nil {
			return result, fmt.Errorf("fence pre-normalizer search item writers: %w", err)
		}
		if !searchIdle {
			return result, errPlanBindingFenceBusy
		}
		if _, err := tx.Exec(writeCtx, lockPlanBindingHistoricalFill); err != nil {
			return result, fmt.Errorf("fence pre-normalizer historical fill: %w", err)
		}
		_, err = tx.Exec(writeCtx, `lock table public.artifact_versions, public.issues, public.search_text_versions in share mode nowait`)
	case len(prepared) > 2:
		switch result.phase {
		case "current":
			if _, err := tx.Exec(writeCtx, lockSearchItemsQuery); err != nil {
				return result, fmt.Errorf("take the search items lock: %w", err)
			}
		case "history", "versions":
			if _, err := tx.Exec(writeCtx, lockPlanBindingHistoricalFill); err != nil {
				return result, fmt.Errorf("serialize with the historical search fill: %w", err)
			}
		}
		if result.phase == "versions" {
			var retry bool
			err = tx.QueryRow(writeCtx, write, prepared, limit).Scan(&result.written, &retry)
			if retry {
				result.next, after, seq = result.phase, previousKey, previousSeq
			}
		} else {
			err = tx.QueryRow(writeCtx, write, prepared).Scan(&result.written)
		}
	}
	if err != nil {
		return result, fmt.Errorf("publish %s plan binding search batch: %w", result.phase, err)
	}
	if _, err := tx.Exec(writeCtx, `update public.plan_binding_search_backfill
		set phase = $1, after_key = $2, after_seq = $3 where singleton`, result.next, after, seq); err != nil {
		return result, fmt.Errorf("advance the plan binding search cursor: %w", err)
	}
	if err := tx.Commit(writeCtx); err != nil {
		return result, fmt.Errorf("commit the plan binding search batch: %w", err)
	}
	result.publishing = time.Since(began)
	return result, nil
}

// The fill locks a row that can be absent or replaced during a reset. Lock the cursor
// table itself while publishing so a fill cannot create or lock a row in the meantime.
// Plain reads of the cursor are compatible with this lock.
const lockPlanBindingHistoricalFill = `lock table public.search_text_versions_fill in exclusive mode nowait`

func planBindingCurrentPage(form versions.Form) string {
	return `
	with page as materialized (
	  select artifact_id, number, created_at
	    from public.document_search
	   where artifact_id >= coalesce($1::uuid, '00000000-0000-0000-0000-000000000000')
	     and artifact_id is distinct from $1::uuid
	   order by artifact_id limit $3
	), inputs as materialized (
	  select p.*, a.name, a.slug, i.key as issue_key, i.title, ` + form.TextOf("v") + ` as markdown,
	         s.written_at is distinct from p.created_at and s.id is not null as item_behind
	    from page p join public.artifacts a on a.id = p.artifact_id and a.kind = 'doc'
	    join public.artifact_versions v on v.artifact_id = p.artifact_id and v.number = p.number
	    left join public.issues i on a.is_primary and i.key = a.issue_key
	    left join public.search_items s on s.kind = 'document' and s.id = p.artifact_id::text
	), prepared as (
	  select artifact_id, number, name, slug, issue_key, title,
	         public.search_vector('', body.text)::text as document_vector,
	         public.search_text(name) || ' ' || public.search_text(slug) || E'\n' || body.text as document_text,
	         case when issue_key is not null then public.issue_search_vector(issue_key, title, markdown)::text end as issue_vector,
	         case when issue_key is not null then
	           public.search_text(issue_key) || ' ' || public.search_text(title) || E'\n' || body.text end as issue_text
	    from inputs cross join lateral (select public.search_document_text(markdown) as text offset 0) body
	   where markdown is not null and (item_behind or public.search_without_plan_bindings(markdown) is distinct from markdown)
	)
	select (select artifact_id::text from page order by artifact_id desc limit 1), $2::integer,
	       (select count(*) from page), coalesce((select jsonb_agg(prepared) from prepared), '[]'::jsonb)`
}

const planBindingPublishCurrent = `
	with prepared as materialized (
	  select * from jsonb_to_recordset($1::jsonb) as p (artifact_id uuid, number integer, name text, slug text,
	    issue_key text, title text, document_vector tsvector, document_text text, issue_vector tsvector, issue_text text)
	), current_documents as materialized (
	  select p.*, d.created_at as document_written_at from prepared p join public.document_search d using (artifact_id, number)
	    join public.artifacts a on a.id = d.artifact_id and a.kind = 'doc' and (a.name, a.slug) = (p.name, p.slug)
	   for no key update of d
	), current_issues as materialized (
	  select p.*, i.created_at as issue_written_at from current_documents p
	    join public.issues i on i.key = p.issue_key and i.title = p.title
	    join public.artifacts a on a.id = p.artifact_id and a.is_primary and a.issue_key = i.key
	   for no key update of i
	), documents as (
	  update public.document_search d set search = p.document_vector from current_documents p
	   where (d.artifact_id, d.number) = (p.artifact_id, p.number) and d.search is distinct from p.document_vector
	  returning d.artifact_id
	), issues as (
	  update public.issues i set search = p.issue_vector from current_issues p
	   where i.key = p.issue_key and i.search is distinct from p.issue_vector
	  returning i.key
	), items as (
	  select 'document' as kind, artifact_id::text as id, document_text as text, document_vector as search,
	         document_written_at as written_at
	    from current_documents
	  union all
	  select 'issue', issue_key, issue_text, issue_vector, issue_written_at from current_issues
	), refreshed as (
	  update public.search_items s set text = p.text, search = p.search, written_at = p.written_at
	    from items p where (s.kind, s.id) = (p.kind, p.id)
	     and (s.text, s.search, s.written_at) is distinct from (p.text, p.search, p.written_at)
	  returning s.id
	)
	select (select count(*) from documents) + (select count(*) from issues) + (select count(*) from refreshed)`

func planBindingVersionPage(form versions.Form) string {
	return `
	with page as materialized (
	  select id, artifact_id, number, markdown from public.artifact_versions
	   where id >= coalesce($1::uuid, '00000000-0000-0000-0000-000000000000') and id is distinct from $1::uuid
	   order by id limit $3
	), inputs as materialized (
	  select v.id, ` + form.TextOf("v") + ` as markdown
	    from page v where v.markdown is null or strpos(v.markdown, ':::plan_task{') > 0
	), prepared as (
	  select id, public.search_vector('', public.search_document_text(markdown))::text as search
	    from inputs where public.search_without_plan_bindings(markdown) is distinct from markdown
	)
	select (select id::text from page order by id desc limit 1), $2::integer,
	       (select count(*) from page), coalesce((select jsonb_agg(prepared) from prepared), '[]'::jsonb)`
}

var planBindingPublishVersions = `
	with versions as materialized (
	  select v.id, v.artifact_id, v.number, ` + versions.SearchOf("v") + ` as previous_search, p.search
	    from jsonb_to_recordset($1::jsonb) as p (id uuid, search tsvector)
	    join public.artifact_versions v on v.id = p.id
	   where v.search is distinct from p.search
	), narrowed as materialized (
	  select h.id, h.event_seq, ` + TextVersionPartsOf("h.search", "v.previous_search").Whole() + ` as search
	    from versions v
	    cross join lateral (
	      select h.id, h.event_seq, h.search
	        from public.search_text_versions h
	       where h.kind = 'issue' and h.spec_artifact_id is not null
	         and (h.spec_artifact_id, h.spec_version) = (v.artifact_id, v.number)
	       offset 0
	    ) h
	   where (select m.spec_vector from public.search_text_versions_spec m
	           where (m.id, m.event_seq) = (h.id, h.event_seq)
	             and m.fill_token = (select token from public.search_text_versions_fill where id = 1)) = 'version'
	   limit $2
	), restored as (
	  update public.search_text_versions h set search = n.search from narrowed n
	   where h.kind = 'issue' and (h.id, h.event_seq) = (n.id, n.event_seq)
	  returning h.id, h.event_seq
	), kept_whole as (
	  update public.search_text_versions_spec m set spec_vector = 'row', spec_vector_bytes = null
	    from restored r where (m.id, m.event_seq) = (r.id, r.event_seq)
	), repaired as (
	  update public.artifact_versions v set search = b.search from versions b
	   where v.id = b.id and (select count(*) from narrowed) < $2
	  returning v.id
	)
	select (select count(*) from repaired) + (select count(*) from restored),
	       (select count(*) from narrowed) >= $2`

func planBindingHistoryPage(form versions.Form) string {
	return `
	with page as materialized (
	  select id, event_seq, body, spec_artifact_id, spec_version from public.search_text_versions
	   where kind = 'issue' and (id, event_seq) > (coalesce($1::text, ''), $2::integer)
	   order by id, event_seq limit $3
	), inputs as materialized (
	  select p.*, ` + form.TextOf("v") + ` as markdown from page p
	    join public.artifact_versions v on v.artifact_id = p.spec_artifact_id and v.number = p.spec_version
	   where v.markdown is null or strpos(v.markdown, ':::plan_task{') > 0
	), vectors as materialized (
	  select id, event_seq, body, spec_artifact_id, spec_version,
	         public.issue_search_vector(id, body, markdown) as search,
	         setweight(public.search_vector('', public.search_document_text(markdown)), 'C') as spec
	    from inputs where public.search_without_plan_bindings(markdown) is distinct from markdown
	), prepared as (
	  select id, event_seq, body, spec_artifact_id, spec_version, search::text as search,
	         case when length(spec) = 0 or pg_column_size(ts_filter(search, '{a}')) + pg_column_size(spec) >= 1000000
	              then true else search is distinct from (ts_filter(search, '{a}') || spec) end as keep_whole
	    from vectors
	)
	select (select id from page order by id desc, event_seq desc limit 1),
	       coalesce((select event_seq from page order by id desc, event_seq desc limit 1), 0),
	       (select count(*) from page), coalesce((select jsonb_agg(prepared) from prepared), '[]'::jsonb)`
}

const planBindingPublishHistory = `
	with matched as materialized (
	  select p.* from jsonb_to_recordset($1::jsonb) as p
	    (id text, event_seq integer, body text, spec_artifact_id uuid, spec_version integer, search tsvector, keep_whole boolean)
	    join public.search_text_versions h on h.kind = 'issue' and
	      (h.id, h.event_seq, h.body, h.spec_artifact_id, h.spec_version) =
	      (p.id, p.event_seq, p.body, p.spec_artifact_id, p.spec_version)
	), repaired as (
	  update public.search_text_versions h set search = p.search from matched p
	   where h.kind = 'issue' and (h.id, h.event_seq) = (p.id, p.event_seq) and h.search is distinct from p.search
	  returning h.id
	), kept_whole as (
	  insert into public.search_text_versions_spec as m (id, event_seq, spec_vector, fill_token)
	  select p.id, p.event_seq, 'row', f.token
	    from matched p cross join public.search_text_versions_fill f where p.keep_whole and f.id = 1
	  on conflict (id, event_seq) do update
	     set spec_vector = excluded.spec_vector, spec_vector_bytes = null, fill_token = excluded.fill_token
	   where (m.spec_vector, m.spec_vector_bytes, m.fill_token) is distinct from ('row', null::integer, excluded.fill_token)
	), unmarked as (
	  delete from public.search_text_versions_spec m using matched r
	   where (m.id, m.event_seq) = (r.id, r.event_seq) and not r.keep_whole
	)
	select count(*) from repaired`
