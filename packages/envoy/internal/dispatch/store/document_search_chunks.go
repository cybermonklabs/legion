package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The passes of a document's search chunks (migration 20261221070000): the build of each owed
// version (BuildOwedDocumentSearch: its plan, its chunk passes and its swap), and the fill of the
// states of the documents stored before the migration and the cutover (StepDocumentSearchChunks).
// Each transaction is bounded as the issue spec passes' are (issueSpecSearchBounds: 1 ms
// lock_timeout, 5 s transaction_timeout) and sized by the lexemes it enters in the chunk GIN, so
// none waits inside itself and none outlasts the server's 5 s rule cold.

// DocumentSearchLexemeBudget is the most lexemes one transaction enters in the chunk GIN, the one
// bound of a chunk pass and of a fill batch: each lexeme is one index entry, the page reads a cold
// write pays. At 2,000 the slowest of either measured 3.3 s wall cold, charged 2.5 s at 0.687 ms a
// read; at 4,000 a chunk pass of the largest spec measured 5.03 s and a fill batch 5.31 s. A bucket
// holds at most half of it, so a pass writes one or two whole buckets.
const DocumentSearchLexemeBudget = 2000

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
const documentSearchFillBytes = DocumentSearchLexemeBudget * documentSearchStoredBytesALexeme

// documentSearchCandidates is how many document_search rows a fill batch reads past its cursor.
const documentSearchCandidates = 64

// ErrDocumentSearchBusy is a unit or a step meeting a row another transaction holds, the cutover
// row's included: it is left for a later try.
var ErrDocumentSearchBusy = errors.New("a row of the document search passes is held")

// documentSearchClaim takes the owed document due first, without waiting for one another claimer
// holds, and keeps it from every other claimer for embedqueue's claim window: a unit is one
// transaction under 5 s, so only a dead claimer's document waits the window out.
const documentSearchClaim = `
	update document_search_owed o set next_attempt_at = clock_timestamp() + interval '2 minutes'
	where o.artifact_id = (select artifact_id from document_search_owed
		where next_attempt_at <= clock_timestamp() order by next_attempt_at limit 1 for update skip locked)
	returning o.artifact_id::text`

// documentSearchBuildCurrent locks the document's build and reads whether it plans the owed row's
// version as that row stands: a version written since, or a rewrite of the same version (a new
// owed_at), is planned again.
const documentSearchBuildCurrent = `
	select b.number = o.number and b.owed_at = o.owed_at
	from document_search_builds b join document_search_owed o on o.artifact_id = b.artifact_id
	where b.artifact_id = $1::uuid
	for update of b`

// documentSearchPlan plans the document's owed version: its buckets, each one's digest and lexeme
// count. $1 the document, $2 the lexeme budget. It answers the version's lexemes.
const documentSearchPlan = `
	insert into document_search_builds (artifact_id, number, created_at, owed_at, buckets, digests, sizes)
	select v.artifact_id, v.number, v.created_at, o.owed_at, p.plan_buckets, p.plan_digests, p.plan_sizes
	from document_search_owed o
	join artifact_versions v on v.artifact_id = o.artifact_id and v.number = o.number
	cross join lateral document_search_plan(o.artifact_id, o.number, $2::integer) p
	where o.artifact_id = $1::uuid
	on conflict (artifact_id) do update
		set number = excluded.number, created_at = excluded.created_at, owed_at = excluded.owed_at,
			buckets = excluded.buckets, digests = excluded.digests, sizes = excluded.sizes
	returning (select coalesce(sum(n), 0) from unnest(document_search_builds.sizes) n)::integer`

// documentSearchOwedGone deletes an owed row whose version no longer stands.
const documentSearchOwedGone = `
	delete from document_search_owed o where o.artifact_id = $1::uuid
		and not exists (select 1 from artifact_versions v where v.artifact_id = o.artifact_id and v.number = o.number)`

// documentSearchGiveBack gives the claimed document back, due after $2 seconds, and counts a
// failure where $3: due now puts it behind every document due before it, so a build of many passes
// takes one pass a turn. A save that holds the row is left to make it due itself, without a wait.
const documentSearchGiveBack = `
	update document_search_owed o set attempts = o.attempts + $3::integer,
		next_attempt_at = clock_timestamp() + make_interval(secs => $2::float8 + case when $3::integer > 0
			then least(power(2, o.attempts), 600) else 0 end)
	where o.artifact_id = (select artifact_id from document_search_owed where artifact_id = $1::uuid for update skip locked)`

// DocumentSearchBuild is what one BuildOwedDocumentSearch did.
type DocumentSearchBuild struct {
	// Claimed is whether a document was due.
	Claimed bool
	// Planned is whether the unit planned the owed version.
	Planned bool
	// Written is how many chunks the unit wrote.
	Written int
	// Swapped is whether the unit swapped the document's state.
	Swapped bool
}

// BuildOwedDocumentSearch takes the owed document due first (documentSearchClaim) and makes one unit
// of its build, each a transaction of its own: the plan of its owed version where its build plans
// another or none, where the version holds at most DocumentSearchLexemeBudget lexemes with its
// chunks and its swap in the same transaction; else the next chunk pass; else the swap. A document
// left to build is given back due now, behind every other due document, so no build of many passes
// holds a small save's behind all of them. A unit that met a held row gives its document back a
// second later and answers ErrDocumentSearchBusy; one that failed otherwise, later the more it
// failed. A unit that dies rolls back whole, and its claim lapses after its window.
func (s *Store) BuildOwedDocumentSearch(ctx context.Context) (DocumentSearchBuild, error) {
	var artifact string
	err := s.Pool.QueryRow(ctx, documentSearchClaim).Scan(&artifact)
	if errors.Is(err, pgx.ErrNoRows) {
		return DocumentSearchBuild{}, nil
	}
	if err != nil {
		return DocumentSearchBuild{}, fmt.Errorf("claim an owed document search build: %w", err)
	}
	build := DocumentSearchBuild{Claimed: true}
	swapLeft := false
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		build = DocumentSearchBuild{Claimed: true}
		var err error
		swapLeft, err = documentSearchUnit(ctx, tx, artifact, &build)
		return err
	})
	if err == nil && swapLeft {
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
				return err
			}
			swapped, err := documentSearchSwap(ctx, tx, artifact)
			build.Swapped = swapped
			return err
		})
	}
	after, failed := 0.0, 0
	switch {
	case err == nil:
	case IsLockNotAvailable(err):
		after, err = 1, fmt.Errorf("%w: %w", ErrDocumentSearchBusy, err)
	default:
		failed, err = 1, fmt.Errorf("build the document search of %s: %w", artifact, err)
	}
	if _, giveErr := s.Pool.Exec(ctx, documentSearchGiveBack, artifact, after, failed); giveErr != nil {
		return build, errors.Join(err, fmt.Errorf("give back the document search build of %s: %w", artifact, giveErr))
	}
	return build, err
}

// documentSearchUnit is one unit of the document's build in tx (BuildOwedDocumentSearch). It
// answers true where its pass stored the build's last chunks, so the swap is left for a
// transaction of its own.
func documentSearchUnit(ctx context.Context, tx pgx.Tx, artifact string, build *DocumentSearchBuild) (bool, error) {
	if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
		return false, err
	}
	var current bool
	err := tx.QueryRow(ctx, documentSearchBuildCurrent, artifact).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if !current {
		var lexemes int32
		err := tx.QueryRow(ctx, documentSearchPlan, artifact, DocumentSearchLexemeBudget).Scan(&lexemes)
		if errors.Is(err, pgx.ErrNoRows) {
			_, err = tx.Exec(ctx, documentSearchOwedGone, artifact)
			return false, err
		}
		if err != nil {
			return false, err
		}
		build.Planned = true
		if lexemes > DocumentSearchLexemeBudget {
			return false, nil
		}
	}
	var remaining int32
	if err := tx.QueryRow(ctx, `select written_buckets, remaining_buckets from document_search_chunk_pass($1::uuid, $2::integer)`,
		artifact, DocumentSearchLexemeBudget).Scan(&build.Written, &remaining); err != nil {
		return false, err
	}
	if remaining > 0 {
		return false, nil
	}
	if build.Planned || build.Written == 0 {
		swapped, err := documentSearchSwap(ctx, tx, artifact)
		build.Swapped = swapped
		return false, err
	}
	return true, nil
}

// documentSearchSwap swaps the document's build in as its state in tx, and answers whether the
// state took it: a state at a later version keeps that version, and the swap deletes the build
// whatever. A build missing a chunk, one the swap of an earlier state deleted, is left for the next
// unit's pass to write.
func documentSearchSwap(ctx context.Context, tx pgx.Tx, artifact string) (bool, error) {
	var swapped bool
	var missing int32
	if err := tx.QueryRow(ctx, `select swapped, missing from document_search_swap($1::uuid)`, artifact).Scan(&swapped, &missing); err != nil {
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

// documentSearchCutoverRow locks the cutover row without waiting and reads where the fill and the
// cutover stand.
const documentSearchCutoverRow = `
	select pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, fill_cursor::text,
		filled_at is not null, cut_at is not null, cut_refused_at is not null
	from document_search_cutover for no key update nowait`

// documentSearchFillCandidates reads the next document_search rows past the fill's cursor with
// the stored bytes of each one's vector and whether its state is already at that row's version.
const documentSearchFillCandidates = `
	select d.artifact_id::text, pg_column_size(d.search)::bigint,
		exists (select 1 from document_search_state s where s.artifact_id = d.artifact_id and s.number >= d.number)
	from document_search d
	where d.artifact_id > coalesce($1::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
	order by d.artifact_id limit $2`

// documentSearchFillWrite builds whole, from each one's document_search row's version, the
// documents of $1 whose state is behind that row: every bucket's chunk (a chunk whose digest is
// stored already is shared) and the state. $2 is the lexeme budget the buckets are cut by.
var documentSearchFillWrite = `
	with d as (
		select v.artifact_id, v.number, v.created_at, ` + versions.SearchOf("v") + ` as search
		from document_search ds join artifact_versions v on v.artifact_id = ds.artifact_id and v.number = ds.number
		where ds.artifact_id = any($1::uuid[])
			and not exists (select 1 from document_search_state s where s.artifact_id = ds.artifact_id and s.number >= ds.number)),
	k as (select d.*, document_search_buckets(length(d.search), $2::integer) as n from d),
	x as (select k.artifact_id, k.n, document_search_bucket(l, k.n) as bucket, l from k cross join unnest(tsvector_to_array(k.search)) l),
	per as (
		select x.artifact_id, x.n, x.bucket, decode(md5(string_agg(x.l, ' ' order by x.l collate "C")), 'hex') as digest,
			array_to_tsvector(array_agg(x.l)) as lexemes
		from x group by x.artifact_id, x.n, x.bucket),
	ins as (
		insert into document_search_chunks (artifact_id, buckets, bucket, digest, lexemes)
		select artifact_id, n, bucket, digest, lexemes from per on conflict do nothing),
	st as (
		insert into document_search_state (artifact_id, number, created_at, buckets, digests, swapped_at)
		select k.artifact_id, k.number, k.created_at, k.n,
			(select array_agg(p.digest order by g) from generate_series(0, k.n - 1) g left join per p on p.artifact_id = k.artifact_id and p.bucket = g),
			clock_timestamp()
		from k
		on conflict (artifact_id) do update
			set number = excluded.number, created_at = excluded.created_at, buckets = excluded.buckets,
				digests = excluded.digests, swapped_at = excluded.swapped_at
			where excluded.number >= document_search_state.number
		returning 1)
	select count(*) from st`

// documentSearchFillQueue owes each document of $1 its document_search row's version, for the
// queue's passes to build: its owed_at, older than any save's, leaves a save's build of the same
// document first to its own swap. A document owed already keeps its row.
const documentSearchFillQueue = `
	insert into document_search_owed (artifact_id, number, owed_at, next_attempt_at)
	select d.artifact_id, d.number, '-infinity', clock_timestamp() from document_search d
	where d.artifact_id = any($1::uuid[])
	on conflict (artifact_id) do nothing`

// StepDocumentSearchChunks makes one step of the document search passes, a transaction of its own
// that first locks the cutover row without waiting. It waits for no transaction older than the
// migration, whose version insert wrote document_search alone: the step answers Waiting until each
// has ended. Then it sets the cutover once no process of a build that reads document_search alone
// is in the fleet (earlier) and document-search-rebuild has not refused it; until then, and after
// it, it fills: a batch of the documents past the fill's cursor whose state is behind their
// document_search row, small ones built whole together within documentSearchFillBytes and larger
// ones owed to the queue's passes. A cutover row another step holds, or a row of the batch that a
// unit or a save holds, answers ErrDocumentSearchBusy.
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
				_, err := tx.Exec(ctx, `update document_search_cutover set cut_at = now()`)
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
		return DocumentSearchChunksStep{}, fmt.Errorf("%w: %w", ErrDocumentSearchBusy, err)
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
		_, err := tx.Exec(ctx, `update document_search_cutover set filled_at = now()`)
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
		if err := tx.QueryRow(ctx, documentSearchFillWrite, small, DocumentSearchLexemeBudget).Scan(&filled); err != nil {
			return 0, 0, err
		}
	}
	if len(large) > 0 {
		if _, err := tx.Exec(ctx, documentSearchFillQueue, large); err != nil {
			return 0, 0, err
		}
	}
	_, err = tx.Exec(ctx, `update document_search_cutover set fill_cursor = $1::uuid`, next)
	return filled, len(large), err
}
