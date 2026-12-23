package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The passes of an owner's search chunks (migration 20261221070000): the build of each owed owner
// (BuildOwedSearchChunks: its plan, its chunk passes and its swap, or an item's release back to its
// row), the fill of the states of the documents stored before the migration and the cutover
// (StepDocumentSearchChunks), and the fill that owes each item stored over SearchItemsRowLexemeBound
// before search_items_chunk_owed (StepItemSearchChunks). Each transaction is bounded as the issue
// spec passes' are (issueSpecSearchBounds: 1 ms lock_timeout, 5 s transaction_timeout) and sized by
// the lexemes it enters in a chunk GIN, so none waits inside itself and none outlasts the server's
// 5 s rule cold.

// SearchChunkLexemeBudget is the most lexemes one transaction enters in the document chunk GIN, the
// one bound of a document's chunk pass and of a document fill batch: each lexeme is one index entry,
// the page reads a cold write pays. At 2,000 the slowest of either measured 3.3 s wall cold, charged
// 2.5 s at 0.687 ms a read; at 4,000 a chunk pass of the largest spec measured 5.03 s and a fill
// batch 5.31 s. A bucket holds at most half of it, so a pass writes one or two whole buckets. An
// item's build has SearchItemsGINEntryBudget instead (searchChunkBudget).
const SearchChunkLexemeBudget = 2000

// documentSearchStoredBytesALexeme is the fewest stored bytes a lexeme of a document vector takes
// once compression is counted: uncompressed, its WordEntry alone is 4 bytes, before its text and its
// positions, and the fixture's smallest stored bytes a lexeme among the documents the fill packs is
// at least that (the pull request's body gives the figure).
const documentSearchStoredBytesALexeme = 4

// documentSearchFillBytes is the lexeme budget in the stored bytes of a document_search row's vector,
// which the fill packs its batches by: pg_column_size, the stored and possibly compressed size, read
// from the TOAST pointer without the vector, where a lexeme count would read every candidate's
// vector. A batch within it holds at most the lexeme budget. A document over it goes through the
// queue's passes.
const documentSearchFillBytes = SearchChunkLexemeBudget * documentSearchStoredBytesALexeme

// documentSearchCandidates is how many document_search rows a fill batch reads past its cursor.
const documentSearchCandidates = 64

// ErrSearchChunksBusy is a unit or a step meeting a row another transaction holds, the cutover
// row's included: it is left for a later try.
var ErrSearchChunksBusy = errors.New("a row of the search chunk passes is held")

// searchChunkClaim takes the owner due first, without waiting for one another claimer holds, and
// keeps every owed row of it no claimer holds from every other claimer for embedqueue's claim window:
// a unit is one transaction under 5 s, so only a dead claimer's owner waits the window out.
const searchChunkClaim = `
	with pick as (
		select kind, id from search_chunk_owed
		where next_attempt_at <= clock_timestamp() order by next_attempt_at limit 1 for update skip locked),
	held as (
		select o.seq from search_chunk_owed o join pick p on o.kind = p.kind and o.id = p.id
		for update of o skip locked),
	moved as (
		update search_chunk_owed o set next_attempt_at = clock_timestamp() + interval '2 minutes'
		from held where o.seq = held.seq
		returning o.kind, o.id)
	select kind, id from moved limit 1`

// searchChunkBuildCurrent locks the owner's build and reads whether it plans every owed row the owner
// has: a write since its plan added a row the plan did not read, and is planned again.
const searchChunkBuildCurrent = `
	select not exists (select 1 from search_chunk_owed o where o.kind = b.kind and o.id = b.id and o.seq <> all(b.seen))
	from search_chunk_builds b
	where b.kind = $1 and b.id = $2
	for update of b`

// searchChunkPlan plans the owner's owed source: its buckets, each one's digest and lexeme count,
// the owed rows it read and the highest of them, and the vector itself, which every pass of the
// build splits. $1 and $2 the owner, $3 the lexeme budget. A document is planned at the highest
// version its rows owe. It answers the source's lexemes, and no row where the source is gone.
const searchChunkPlan = `
	insert into search_chunk_builds (kind, id, number, version, created_at, seen, project_key, vector, buckets, digests, sizes)
	select o.kind, o.id, o.number, o.version, src.created_at, o.seen, src.project_key, coalesce(src.vector, ''::tsvector),
		p.plan_buckets, p.plan_digests, p.plan_sizes
	from (select kind, id, max(number) as number, max(seq) as version, array_agg(seq order by seq) as seen
			from search_chunk_owed where kind = $1 and id = $2 group by kind, id) o
	cross join lateral search_chunk_source(o.kind, o.id, o.number) src
	cross join lateral search_chunk_plan(src.vector, $3::integer) p
	where src.present
	on conflict (kind, id) do update
		set number = excluded.number, version = excluded.version, created_at = excluded.created_at,
			seen = excluded.seen, project_key = excluded.project_key, vector = excluded.vector,
			buckets = excluded.buckets, digests = excluded.digests, sizes = excluded.sizes
	returning (select coalesce(sum(n), 0) from unnest(search_chunk_builds.sizes) n)::integer`

// searchChunkOwedGone deletes the owner's owed rows whose source no longer stands.
const searchChunkOwedGone = `
	delete from search_chunk_owed o where o.kind = $1 and o.id = $2
		and not (select s.present from search_chunk_source(o.kind, o.id, o.number) s)`

// searchChunkItemGone deletes the state, the chunks and the build of an item whose search_items row
// is gone, which no reader joins to a row any longer; a document's go with its removal.
const searchChunkItemGone = `
	with gone as (select where $1 <> 'document' and not exists (select from search_items s where s.kind = $1 and s.id = $2)),
	chunks as (delete from search_chunks c using gone where c.kind = $1 and c.id = $2),
	state as (delete from search_chunk_state st using gone where st.kind = $1 and st.id = $2),
	build as (delete from search_chunk_builds b using gone where b.kind = $1 and b.id = $2)
	select exists (select from gone)`

// searchChunkRelease gives an item back to its row: where the vector its build planned holds at
// most $3 lexemes and is its search_items row's own, the row's GIN arm matches it, so this deletes
// its state, its chunks, its build and the owed rows the plan read, and answers whether it did. An
// item whose row holds an empty search keeps its chunks whatever its size.
const searchChunkRelease = `
	with b as (
		select b.kind, b.id, b.seen from search_chunk_builds b join search_items s on s.kind = b.kind and s.id = b.id
		where b.kind = $1 and b.id = $2 and length(b.vector) <= $3 and s.search = b.vector),
	chunks as (delete from search_chunks c using b where c.kind = b.kind and c.id = b.id),
	state as (delete from search_chunk_state st using b where st.kind = b.kind and st.id = b.id),
	owed as (delete from search_chunk_owed o using b where o.seq = any(b.seen)),
	build as (delete from search_chunk_builds x using b where x.kind = b.kind and x.id = b.id)
	select exists (select from b)`

// searchChunkBudget is the most lexemes one transaction of an owner's build enters in its chunk GIN:
// a document's SearchChunkLexemeBudget, an item's SearchItemsGINEntryBudget.
func searchChunkBudget(kind string) int {
	if kind == "document" {
		return SearchChunkLexemeBudget
	}
	return SearchItemsGINEntryBudget
}

// searchChunkGiveBack gives the claimed owner back, due after $3 seconds, and counts a failure where
// $4: due now puts it behind every owner due before it, so a build of many passes takes one pass a
// turn. A row another transaction holds is left as it is, without a wait.
const searchChunkGiveBack = `
	update search_chunk_owed o set attempts = o.attempts + $4::integer,
		next_attempt_at = clock_timestamp() + make_interval(secs => $3::float8 + case when $4::integer > 0
			then least(power(2, o.attempts), 600) else 0 end)
	where o.seq in (select seq from search_chunk_owed where kind = $1 and id = $2 for update skip locked)`

// SearchChunkBuild is what one BuildOwedSearchChunks did.
type SearchChunkBuild struct {
	// Claimed is whether an owner was due.
	Claimed bool
	// Planned is whether the unit planned the owed source.
	Planned bool
	// Released is whether the unit gave an item back to its row (searchChunkRelease).
	Released bool
	// Written is how many chunks the unit wrote.
	Written int
	// Swapped is whether the unit swapped the owner's state.
	Swapped bool
}

// BuildOwedSearchChunks takes the owner due first (searchChunkClaim) and makes one unit of its build,
// each a transaction of its own: the plan of its owed source where its build plans another or none,
// where the source holds at most its budget's lexemes (searchChunkBudget) with its chunks and its
// swap in the same transaction, and where an item's plan is its row's own vector within
// SearchItemsRowLexemeBound with its release; else the next chunk pass; else the swap. An owner left
// to build is given back due now, behind every other due owner, so no build of many passes holds a
// small save's behind all of them. A unit that met a held row gives its owner back a second later
// and answers ErrSearchChunksBusy; one that failed otherwise, later the more it failed. A unit that
// dies rolls back whole, and its claim lapses after its window.
func (s *Store) BuildOwedSearchChunks(ctx context.Context) (SearchChunkBuild, error) {
	var kind, id string
	err := s.Pool.QueryRow(ctx, searchChunkClaim).Scan(&kind, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return SearchChunkBuild{}, nil
	}
	if err != nil {
		return SearchChunkBuild{}, fmt.Errorf("claim an owed search chunk build: %w", err)
	}
	build := SearchChunkBuild{Claimed: true}
	swapLeft := false
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		build = SearchChunkBuild{Claimed: true}
		var err error
		swapLeft, err = searchChunkUnit(ctx, tx, kind, id, &build)
		return err
	})
	if err == nil && swapLeft {
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
				return err
			}
			swapped, err := searchChunkSwap(ctx, tx, kind, id)
			build.Swapped = swapped
			return err
		})
	}
	after, failed := 0.0, 0
	switch {
	case err == nil:
	case IsLockNotAvailable(err):
		after, err = 1, fmt.Errorf("%w: %w", ErrSearchChunksBusy, err)
	default:
		failed, err = 1, fmt.Errorf("build the search chunks of %s %s: %w", kind, id, err)
	}
	if _, giveErr := s.Pool.Exec(ctx, searchChunkGiveBack, kind, id, after, failed); giveErr != nil {
		return build, errors.Join(err, fmt.Errorf("give back the search chunk build of %s %s: %w", kind, id, giveErr))
	}
	return build, err
}

// searchChunkUnit is one unit of the owner's build in tx (BuildOwedSearchChunks). It answers true
// where its pass stored the build's last chunks, so the swap is left for a transaction of its own.
func searchChunkUnit(ctx context.Context, tx pgx.Tx, kind, id string, build *SearchChunkBuild) (bool, error) {
	if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
		return false, err
	}
	budget := searchChunkBudget(kind)
	var current bool
	err := tx.QueryRow(ctx, searchChunkBuildCurrent, kind, id).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if !current {
		var lexemes int32
		err := tx.QueryRow(ctx, searchChunkPlan, kind, id, budget).Scan(&lexemes)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := tx.Exec(ctx, searchChunkOwedGone, kind, id); err != nil {
				return false, err
			}
			_, err = tx.Exec(ctx, searchChunkItemGone, kind, id)
			return false, err
		}
		if err != nil {
			return false, err
		}
		build.Planned = true
		if kind != "document" {
			if err := tx.QueryRow(ctx, searchChunkRelease, kind, id, SearchItemsRowLexemeBound).Scan(&build.Released); err != nil || build.Released {
				return false, err
			}
		}
		if int(lexemes) > budget {
			return false, nil
		}
	}
	var remaining int32
	if err := tx.QueryRow(ctx, `select written_buckets, remaining_buckets from search_chunk_pass($1, $2, $3::integer)`,
		kind, id, budget).Scan(&build.Written, &remaining); err != nil {
		return false, err
	}
	if remaining > 0 {
		return false, nil
	}
	if build.Planned || build.Written == 0 {
		swapped, err := searchChunkSwap(ctx, tx, kind, id)
		build.Swapped = swapped
		return false, err
	}
	return true, nil
}

// searchChunkSwap swaps the owner's build in as its state in tx, and answers whether the state took
// it: a state at a later version keeps that version, and the swap deletes the build whatever. A build
// missing a chunk, one the swap of an earlier state deleted, is left for the next unit's pass to
// write.
func searchChunkSwap(ctx context.Context, tx pgx.Tx, kind, id string) (bool, error) {
	var swapped bool
	var missing int32
	if err := tx.QueryRow(ctx, `select swapped, missing from search_chunk_swap($1, $2)`, kind, id).Scan(&swapped, &missing); err != nil {
		return false, err
	}
	return swapped, nil
}

// DocumentSearchChunksStep is what one StepDocumentSearchChunks did.
type DocumentSearchChunksStep struct {
	// Filled is the documents a fill batch built whole, Queued the ones over its byte budget it left
	// to the queue's passes.
	Filled, Queued int
	// Cut is a step that set the cutover; Waiting one that found a transaction older than the
	// migration open, or the fill done and the cutover held off by an earlier build in the fleet or
	// by document-search-rebuild; Done the fill done and the cutover set, the last step there is.
	Cut, Waiting, Done bool
}

// documentSearchCutoverRow locks the document family's cutover row without waiting and reads where
// the fill and the cutover stand.
const documentSearchCutoverRow = `
	select pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, fill_cursor,
		filled_at is not null, cut_at is not null, cut_refused_at is not null
	from search_chunk_cutover where family = 'document' for no key update nowait`

// documentSearchFillCandidates reads the next document_search rows past the fill's cursor with
// the stored bytes of each one's vector and whether its state is already at that row's version.
const documentSearchFillCandidates = `
	select d.artifact_id::text, pg_column_size(d.search)::bigint,
		exists (select 1 from search_chunk_state s
			where s.kind = 'document' and s.artifact_id = d.artifact_id and s.number >= d.number)
	from document_search d
	where d.artifact_id > coalesce($1::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
	order by d.artifact_id limit $2`

// documentSearchFillWrite builds whole, from each one's document_search row's version, the
// documents of $1 whose state is behind that row: every bucket's chunk (a chunk whose digest is
// stored already is shared) and the state. $2 is the lexeme budget the buckets are cut by.
const documentSearchFillWrite = `
	with d as (
		select v.artifact_id, v.number, v.created_at, v.search
		from document_search ds join artifact_versions v on v.artifact_id = ds.artifact_id and v.number = ds.number
		where ds.artifact_id = any($1::uuid[])
			and not exists (select 1 from search_chunk_state s
				where s.kind = 'document' and s.artifact_id = ds.artifact_id and s.number >= ds.number)),
	k as (select d.*, search_chunk_buckets(length(d.search), $2::integer) as n from d),
	x as (select k.artifact_id, k.n, search_chunk_bucket(l, k.n) as bucket, l from k cross join unnest(tsvector_to_array(k.search)) l),
	per as (
		select x.artifact_id, x.n, x.bucket, decode(md5(string_agg(x.l, ' ' order by x.l collate "C")), 'hex') as digest,
			array_to_tsvector(array_agg(x.l)) as lexemes
		from x group by x.artifact_id, x.n, x.bucket),
	ins as (
		insert into search_chunks (kind, id, buckets, bucket, digest, lexemes)
		select 'document', artifact_id::text, n, bucket, digest, lexemes from per on conflict do nothing),
	st as (
		insert into search_chunk_state (kind, id, number, created_at, buckets, digests, swapped_at)
		select 'document', k.artifact_id::text, k.number, k.created_at, k.n,
			(select array_agg(p.digest order by g) from generate_series(0, k.n - 1) g left join per p on p.artifact_id = k.artifact_id and p.bucket = g),
			clock_timestamp()
		from k
		on conflict (kind, id) do update
			set number = excluded.number, created_at = excluded.created_at, buckets = excluded.buckets,
				digests = excluded.digests, swapped_at = excluded.swapped_at
			where excluded.number >= search_chunk_state.number
		returning 1)
	select count(*) from st`

// documentSearchFillQueue owes each document of $1 that owes nothing yet its document_search row's
// version, for the queue's passes to build: its owed_at, older than any save's, leaves a save's
// build of the same document first to its own swap.
const documentSearchFillQueue = `
	insert into search_chunk_owed (kind, id, number, owed_at, next_attempt_at)
	select 'document', d.artifact_id::text, d.number, '-infinity', clock_timestamp() from document_search d
	where d.artifact_id = any($1::uuid[])
		and not exists (select 1 from search_chunk_owed o where o.kind = 'document' and o.id = d.artifact_id::text)`

// StepDocumentSearchChunks makes one step of the document search passes, a transaction of its own
// that first locks the cutover row without waiting. It waits for no transaction older than the
// migration, whose version insert wrote document_search alone: the step answers Waiting until each
// has ended. Then it sets the cutover once no process of a build that reads document_search alone
// is in the fleet (earlier) and document-search-rebuild has not refused it; until then, and after
// it, it fills: a batch of the documents past the fill's cursor whose state is behind their
// document_search row, small ones built whole together within documentSearchFillBytes and larger
// ones owed to the queue's passes. A cutover row another step holds, or a row of the batch that a
// unit or a save holds, answers ErrSearchChunksBusy.
func (s *Store) StepDocumentSearchChunks(ctx context.Context, earlier func(context.Context, Queryer) (bool, error)) (DocumentSearchChunksStep, error) {
	var step DocumentSearchChunksStep
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		step = DocumentSearchChunksStep{}
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		var past, filled, cut, refused bool
		var cursor *string
		if err := tx.QueryRow(ctx, documentSearchCutoverRow).Scan(&past, &cursor, &filled, &cut, &refused); err != nil {
			return err
		}
		if !past {
			step.Waiting = true
			return nil
		}
		if !cut && !refused {
			older, err := earlier(ctx, tx)
			if err != nil {
				return err
			}
			if !older {
				step.Cut = true
				_, err := tx.Exec(ctx, `update search_chunk_cutover set cut_at = now() where family = 'document'`)
				return err
			}
		}
		switch {
		case !filled:
			var err error
			step.Filled, step.Queued, err = documentSearchFillBatch(ctx, tx, cursor)
			return err
		case !cut:
			step.Waiting = true
		default:
			step.Done = true
		}
		return nil
	})
	if IsLockNotAvailable(err) {
		return DocumentSearchChunksStep{}, fmt.Errorf("%w: %w", ErrSearchChunksBusy, err)
	}
	if err != nil {
		return DocumentSearchChunksStep{}, fmt.Errorf("step the document search passes: %w", err)
	}
	return step, nil
}

// documentSearchFillBatch is one fill batch in tx, which holds the cutover row: of the candidates
// past cursor, the documents whose state is behind their row, small ones built whole together until
// their stored bytes would pass documentSearchFillBytes, larger ones owed; then the cursor, at the
// last candidate it passed, or the fill's end where no candidate is left. It answers the documents
// it built and owed.
func documentSearchFillBatch(ctx context.Context, tx pgx.Tx, cursor *string) (int, int, error) {
	rows, err := tx.Query(ctx, documentSearchFillCandidates, cursor, documentSearchCandidates)
	if err != nil {
		return 0, 0, err
	}
	type candidate struct {
		id    string
		bytes int64
		built bool
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, row.Scan(&c.id, &c.bytes, &c.built)
	})
	if err != nil {
		return 0, 0, err
	}
	if len(read) == 0 {
		_, err := tx.Exec(ctx, `update search_chunk_cutover set filled_at = now() where family = 'document'`)
		return 0, 0, err
	}
	var small, large []string
	var bytes int64
	var next string
scan:
	for _, c := range read {
		switch {
		case c.built:
		case c.bytes > documentSearchFillBytes:
			large = append(large, c.id)
		case bytes+c.bytes > documentSearchFillBytes:
			break scan
		default:
			small = append(small, c.id)
			bytes += c.bytes
		}
		next = c.id
	}
	var filled int
	if len(small) > 0 {
		if err := tx.QueryRow(ctx, documentSearchFillWrite, small, SearchChunkLexemeBudget).Scan(&filled); err != nil {
			return 0, 0, err
		}
	}
	if len(large) > 0 {
		if _, err := tx.Exec(ctx, documentSearchFillQueue, large); err != nil {
			return 0, 0, err
		}
	}
	_, err = tx.Exec(ctx, `update search_chunk_cutover set fill_cursor = $1 where family = 'document'`, next)
	return filled, len(large), err
}

// ItemSearchChunksStep is what one StepItemSearchChunks did.
type ItemSearchChunksStep struct {
	// Owed is the items over SearchItemsRowLexemeBound the step owed their builds.
	Owed int
	// Done is the fill done, the last step there is.
	Done bool
}

// itemSearchKinds are the kinds of search_items an item fill walks, in the order of its primary key.
var itemSearchKinds = []string{"ask", "comment", "issue", "message"}

// itemSearchFillRows is how many search_items rows of one kind an item fill batch reads past its
// cursor, and itemSearchFillBytes the stored bytes of their vectors it reads the lexeme counts of:
// pg_column_size reads each from the row without its TOAST, and a count reads the TOAST pages,
// 256 pages of 8 KB for 2 MiB, under 0.2 s charged at 0.687 ms a read.
const (
	itemSearchFillRows  = 500
	itemSearchFillBytes = 2 << 20
)

// itemSearchCutoverRow locks the item family's cutover row without waiting and reads the fill's
// cursor, the kind it walks and the last id it read, joined by a space.
const itemSearchCutoverRow = `
	select fill_cursor, filled_at is not null
	from search_chunk_cutover where family = 'item' for no key update nowait`

// itemSearchFillCandidates reads the next $3 rows of kind $1 past the id $2, with the stored bytes
// of each one's vector.
const itemSearchFillCandidates = `
	select s.id, pg_column_size(s.search)::bigint from search_items s
	where s.kind = $1 and s.id > $2 order by s.id limit $3`

// itemSearchFillOwe owes each item of kind $1 among $2 whose vector holds more than $3 lexemes and
// that has neither a state nor an owed row its build. Its owed row holds no vector: the fill takes
// no search items key, so its row's place among the writes' is not known, and the build reads the
// latest write's vector, else the row's.
const itemSearchFillOwe = `
	insert into search_chunk_owed (kind, id, owed_at, next_attempt_at)
	select s.kind, s.id, clock_timestamp(), clock_timestamp() from search_items s
	where s.kind = $1 and s.id = any($2::text[]) and length(s.search) > $3
		and not exists (select from search_chunk_state st where st.kind = s.kind and st.id = s.id)
		and not exists (select from search_chunk_owed o where o.kind = s.kind and o.id = s.id)`

// StepItemSearchChunks makes one step of the item fill, a transaction of its own that first locks
// the item family's cutover row without waiting: it owes every item stored with a vector over
// SearchItemsRowLexemeBound before search_items_chunk_owed owed each write of one, so every item
// over the bound has a state or an owed row once the fill is done. A batch reads one kind's rows past
// the cursor, at most itemSearchFillRows and their vectors within itemSearchFillBytes, its first
// whatever its size, and owes those over the bound; the kind's last batch moves the cursor to the
// next kind, and the last kind's records the fill done. It takes no search items key and writes no
// search_items row. A cutover row another step holds answers ErrSearchChunksBusy.
func (s *Store) StepItemSearchChunks(ctx context.Context) (ItemSearchChunksStep, error) {
	var step ItemSearchChunksStep
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		step = ItemSearchChunksStep{}
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		var cursor *string
		var filled bool
		if err := tx.QueryRow(ctx, itemSearchCutoverRow).Scan(&cursor, &filled); err != nil {
			return err
		}
		if filled {
			step.Done = true
			return nil
		}
		var err error
		step.Owed, step.Done, err = itemSearchFillBatch(ctx, tx, cursor)
		return err
	})
	if IsLockNotAvailable(err) {
		return ItemSearchChunksStep{}, fmt.Errorf("%w: %w", ErrSearchChunksBusy, err)
	}
	if err != nil {
		return ItemSearchChunksStep{}, fmt.Errorf("step the item search fill: %w", err)
	}
	return step, nil
}

// itemSearchFillBatch is one item fill batch in tx, which holds the cutover row, from cursor: it
// answers the items it owed and whether it recorded the fill done.
func itemSearchFillBatch(ctx context.Context, tx pgx.Tx, cursor *string) (int, bool, error) {
	kind, after := itemSearchKinds[0], ""
	if cursor != nil {
		kind, after, _ = strings.Cut(*cursor, " ")
	}
	at := slices.Index(itemSearchKinds, kind)
	if at < 0 {
		return 0, false, fmt.Errorf("the item search fill's cursor names kind %q, which it does not walk", kind)
	}
	rows, err := tx.Query(ctx, itemSearchFillCandidates, kind, after, itemSearchFillRows)
	if err != nil {
		return 0, false, err
	}
	type candidate struct {
		id    string
		bytes int64
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, row.Scan(&c.id, &c.bytes)
	})
	if err != nil {
		return 0, false, err
	}
	more := len(read) == itemSearchFillRows
	var ids []string
	var bytes int64
	for _, c := range read {
		if len(ids) > 0 && bytes+c.bytes > itemSearchFillBytes {
			more = true
			break
		}
		ids = append(ids, c.id)
		bytes += c.bytes
	}
	owed := 0
	if len(ids) > 0 {
		tag, err := tx.Exec(ctx, itemSearchFillOwe, kind, ids, SearchItemsRowLexemeBound)
		if err != nil {
			return 0, false, err
		}
		owed = int(tag.RowsAffected())
	}
	if !more && at+1 == len(itemSearchKinds) {
		_, err := tx.Exec(ctx, `update search_chunk_cutover set filled_at = now() where family = 'item'`)
		return owed, true, err
	}
	var next string
	if more {
		next = kind + " " + ids[len(ids)-1]
	} else {
		next = itemSearchKinds[at+1] + " "
	}
	_, err = tx.Exec(ctx, `update search_chunk_cutover set fill_cursor = $1 where family = 'item'`, next)
	return owed, false, err
}
