package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The passes of the issue spec table (migration 20261221032447): the owed writes of each spec
// version (WriteOwedIssueSearch), the fill of the spec rows of the issues stored before the
// migration, the cutover, and the narrowing of each whole issue row to its head
// (StepIssueSpecSearch). Each batch is one transaction of its own, sized by what it enters in a GIN
// and bounded by issueSpecSearchBounds, so none waits inside itself and none outlasts the server's
// 5 s rule cold.

// IssueSpecSearchLexemeBudget is the most spec lexemes one batch of the owed writes enters in a
// GIN, each lexeme one index entry, the page reads a cold write pays; an issue whose spec alone
// holds more is a batch of its own.
const IssueSpecSearchLexemeBudget = 6000

// issueSpecFillBudget is the lexeme budget in the stored bytes of the newest spec versions'
// vectors, which the fill reads from each vector's TOAST pointer (pg_column_size) where a lexeme
// count would read every page of every candidate's vector: a stored spec vector holds about 15
// bytes a lexeme.
const issueSpecFillBudget = IssueSpecSearchLexemeBudget * 15

// IssueSpecSearchNarrowBudget is the most bytes of stored vectors (pg_column_size, read from the
// TOAST pointer alone) one narrowing batch reads and compares, the TOAST pages it reads cold.
const IssueSpecSearchNarrowBudget = 16 << 20

// issueSpecSearchCandidates is how many rows a batch reads before it takes the prefix its budget
// admits.
const issueSpecSearchCandidates = 64

// issueSpecSearchBounds is the first statement of each batch: no lock waited for past 1 ms, so a
// lock another transaction holds rolls the batch back for a later try, and the transaction ended
// at 5 s.
const issueSpecSearchBounds = `select set_config('lock_timeout', '1ms', true),
	set_config('transaction_timeout', '0', true), set_config('transaction_timeout', '5000', true)`

// ErrIssueSpecSearchBusy is a batch finding the state row or a row it writes held by another
// transaction: the step is left for a later try.
var ErrIssueSpecSearchBusy = errors.New("the issue spec table's state or a row of its batch is held")

// issueSpecSearchBudgetPrefix is the longest prefix of costs whose sum stays within budget, and
// never less than one.
func issueSpecSearchBudgetPrefix(costs []int64, budget int64) int {
	var sum int64
	for i, cost := range costs {
		sum += cost
		if i > 0 && sum > budget {
			return i
		}
	}
	return len(costs)
}

type owedIssueSearch struct {
	key, part string
	lexemes   int64
}

// IssueSearchWholeRewriteBound is the single-row lexeme bound, which the issues trigger reads as
// issue_search_whole_rewrite_bound(): the most lexemes an issue's row holds whole before the cutover,
// the largest count at which each issue write of a whole row (title, status, assignee, rank,
// priority, parent) and the whole rewrite of that row alone measured under 5 s cold, wall and
// charged at 0.687 ms a read (5,493 lexemes: the title write 4.9 s charged; at 5,997 the title and
// parent writes passed 5.1 s). A wider row is narrowed before the cutover too: the boot narrows each
// row stored over it (NarrowWideIssueSearch), the owed writes one whose new spec passes it, and the
// trigger keeps such a row's head, so a build before 20261221032447 misses its spec's words while it
// serves.
const IssueSearchWholeRewriteBound = 5493

// owedIssueSearchDue is the due owed writes, oldest first.
const owedIssueSearchDue = `
	select issue_key, part, lexemes from issue_search_owed
	where next_attempt_at <= now()
	order by next_attempt_at, issue_key, part
	limit $1`

// owedIssueSearchClaim takes the owed rows of the batch, with the owed_at and the lexeme count each
// holds now.
const owedIssueSearchClaim = `
	select o.issue_key, o.part, o.owed_at, o.lexemes
	from issue_search_owed o
	join unnest($1::text[], $2::text[]) as c(issue_key, part) using (issue_key, part)
	for update of o skip locked`

// issueSearchWholeRewrite writes each issue's vector whole from its newest spec, the write a spec
// version made in its own transaction before 20261221032447; as that write did, it writes an
// unchanged vector too, which queues the issue's search table row for the spec's new text.
const issueSearchWholeRewrite = `
	update issues i set search = v.search
	from (select key, issue_search_vector(key, title, issue_embedding_spec(key)) as search
	      from issues where key = any($1::text[])) v
	where i.key = v.key`

// issueSpecRowsWrite writes each issue's spec row from its newest spec, an unchanged one too, so its
// trigger queues the issue's search table row for the spec's new text after the cutover.
const issueSpecRowsWrite = `
	insert into issue_spec_search (issue_key, search)
	select k, issue_spec_vector(issue_embedding_spec(k)) from unnest($1::text[]) k
	on conflict (issue_key) do update set search = excluded.search`

// issueSearchSettle, after the cutover, makes each issue row with a spec row what the issues
// trigger writes: the head where the spec row holds a vector and the row is still whole, the whole
// vector where the spec row is null (a spec near the tsvector limit).
const issueSearchSettle = `
	update issues i set search = v.search
	from (select i.key,
	             case when s.search is null then issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
	                  else issue_head_vector(i.key, i.title) end as search
	      from issues i join issue_spec_search s on s.issue_key = i.key
	      where i.key = any($1::text[]) and (s.search is null or issue_search_whole(i.search))) v
	where i.key = v.key and i.search is distinct from v.search`

// issueSearchWidenWrite writes each issue's whole vector, from its current key, title and newest
// spec, into search_whole, the column issue-search-widen rebuilds (StepIssueSearchWiden): the
// catch-up of a spec version saved while it runs.
const issueSearchWidenWrite = `
	update issues set search_whole = issue_search_vector(key, title, issue_embedding_spec(key))
	where key = any($1::text[])`

// issueSearchNarrowedBeforeCut picks, of the issues owed a whole rewrite before the cutover, the ones
// whose row stays narrowed: narrowed before (narrowed_before_cut), or with a whole vector that
// would pass the single-row bound. Its caller reads the cutover's refusal, under which none is.
const issueSearchNarrowedBeforeCut = `
	select i.key from issues i left join issue_spec_search s on s.issue_key = i.key
	where i.key = any($1::text[]) and (coalesce(s.narrowed_before_cut, false)
		or length(issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))) > issue_search_whole_rewrite_bound())`

// issueSpecRowsNarrowWrite writes the spec row of each issue narrowed before the cutover from its
// newest spec, marked narrowed_before_cut where it holds a vector.
const issueSpecRowsNarrowWrite = `
	insert into issue_spec_search (issue_key, search, narrowed_before_cut)
	select k, v, v is not null from unnest($1::text[]) k cross join lateral (select issue_spec_vector(issue_embedding_spec(k)) as v) s
	on conflict (issue_key) do update set search = excluded.search, narrowed_before_cut = excluded.narrowed_before_cut`

// issueSearchHeadWrite writes each issue row with a spec row its head, or its whole vector where
// the spec row is null, an unchanged head too, so the issue is queued for its search table row with
// its new spec row.
const issueSearchHeadWrite = `
	update issues i set search = case when s.search is null
		then issue_search_vector(i.key, i.title, issue_embedding_spec(i.key)) else issue_head_vector(i.key, i.title) end
	from issue_spec_search s where s.issue_key = i.key and i.key = any($1::text[])`

// owedIssueSearchDone deletes the owed rows the batch wrote, each only at the owed_at its claim
// read, so a version written since keeps its issue owed.
const owedIssueSearchDone = `
	delete from issue_search_owed o
	using unnest($1::text[], $2::text[], $3::timestamptz[]) as c(issue_key, part, owed_at)
	where o.issue_key = c.issue_key and o.part = c.part and o.owed_at = c.owed_at`

// WriteOwedIssueSearch writes one batch of the writes spec versions owe their issues
// (issue_search_owed): before the cutover each 'issue' row's whole vector, or, for a row narrowed
// before it or whose whole vector would pass the single-row bound (IssueSearchWholeRewriteBound),
// its spec row and its head, and each 'spec' row; after it each spec row and its issue row's head;
// and while issue-search-widen rebuilds the whole
// vectors, each issue's search_whole too. Each write computes from the issue's current key,
// title and newest spec, so repeated versions coalesce into one write and none written later is
// lost. The batch holds its issues' owner locks before it begins (Pool.RunHolding), the locks every
// writer of an issue or of its primary document takes, so it waits for them outside its
// transaction and they wait for it at their own holds; it takes its owed rows without waiting and
// leaves a held one due, and a row lock its writes meet ends the batch at the 1 ms lock_timeout
// (ErrIssueSpecSearchBusy). A batch that dies rolls back whole and leaves its rows due.
// It answers how many owed rows it wrote and whether more were due than it read.
func (s *Store) WriteOwedIssueSearch(ctx context.Context) (written int, more bool, err error) {
	rows, err := s.Pool.Query(ctx, owedIssueSearchDue, issueSpecSearchCandidates)
	if err != nil {
		return 0, false, fmt.Errorf("read the due issue search writes: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedIssueSearch, error) {
		var o owedIssueSearch
		return o, row.Scan(&o.key, &o.part, &o.lexemes)
	})
	if err != nil {
		return 0, false, fmt.Errorf("read the due issue search writes: %w", err)
	}
	if len(due) == 0 {
		return 0, false, nil
	}
	costs := make([]int64, len(due))
	for i, o := range due {
		costs[i] = o.lexemes
	}
	batch := due[:issueSpecSearchBudgetPrefix(costs, IssueSpecSearchLexemeBudget)]
	keys, parts := make([]string, len(batch)), make([]string, len(batch))
	var owners []Owner
	held := map[string]bool{}
	for i, o := range batch {
		keys[i], parts[i] = o.key, o.part
		if !held[o.key] {
			held[o.key] = true
			owners = append(owners, IssueOwner(o.key))
		}
	}
	err = s.Pool.RunHolding(ctx, pgx.TxOptions{}, []HoldStep{HoldOwners(owners...)}, func(tx pgx.Tx) error {
		written = 0
		n, err := writeOwedIssueSearch(ctx, tx, keys, parts)
		written = n
		return err
	})
	if err != nil {
		if IsLockNotAvailable(err) {
			return 0, len(due) == issueSpecSearchCandidates, fmt.Errorf("%w: %w", ErrIssueSpecSearchBusy, err)
		}
		return 0, false, fmt.Errorf("write the owed issue search of %v: %w", keys, err)
	}
	return written, len(due) == issueSpecSearchCandidates || len(batch) < len(due), nil
}

// writeOwedIssueSearch is the transaction of WriteOwedIssueSearch over the owed rows keys and parts
// name, pairwise.
func writeOwedIssueSearch(ctx context.Context, tx pgx.Tx, keys, parts []string) (int, error) {
	if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, owedIssueSearchClaim, keys, parts)
	if err != nil {
		return 0, err
	}
	type claim struct {
		key, part string
		owedAt    time.Time
		lexemes   int64
	}
	claimed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (claim, error) {
		var c claim
		return c, row.Scan(&c.key, &c.part, &c.owedAt, &c.lexemes)
	})
	if err != nil || len(claimed) == 0 {
		return 0, err
	}
	claimedKeys := make([]string, len(claimed))
	for i, c := range claimed {
		claimedKeys[i] = c.key
	}
	// The cutover and the widen are read in the statement that takes its lock on issues: the widen's
	// swap, which renames search_whole, locks issues whole, so it commits before this read or after
	// this transaction.
	var existing []string
	var cut, refused, widening bool
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(key), '{}'), issue_spec_search_cut(),
		(select cut_refused_at is not null from issue_spec_search_state), issue_search_widening()
		from issues where key = any($1::text[])`, claimedKeys).Scan(&existing, &cut, &refused, &widening); err != nil {
		return 0, err
	}
	gone := map[string]bool{}
	for _, key := range claimedKeys {
		gone[key] = true
	}
	for _, key := range existing {
		delete(gone, key)
	}
	var whole, spec, settle, rebuilt []string
	var doneKeys, doneParts []string
	var doneAt []time.Time
	for _, c := range claimed {
		if !gone[c.key] {
			switch {
			case c.part == "spec":
				spec = append(spec, c.key)
				if cut {
					settle = append(settle, c.key)
				}
			case cut:
				settle = append(settle, c.key)
			default:
				whole = append(whole, c.key)
			}
			if widening {
				rebuilt = append(rebuilt, c.key)
			}
		}
		doneKeys, doneParts, doneAt = append(doneKeys, c.key), append(doneParts, c.part), append(doneAt, c.owedAt)
	}
	var narrowed []string
	if len(whole) > 0 && !refused {
		rows, err := tx.Query(ctx, issueSearchNarrowedBeforeCut, whole)
		if err != nil {
			return 0, err
		}
		if narrowed, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return 0, err
		}
		whole = slices.DeleteFunc(whole, func(key string) bool { return slices.Contains(narrowed, key) })
	}
	for _, step := range []struct {
		statement string
		keys      []string
	}{
		{issueSearchWholeRewrite, whole}, {issueSpecRowsWrite, spec}, {issueSpecRowsNarrowWrite, narrowed},
		{issueSearchHeadWrite, narrowed}, {issueSearchSettle, settle}, {issueSearchWidenWrite, rebuilt},
	} {
		if len(step.keys) == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, step.statement, step.keys); err != nil {
			return 0, err
		}
	}
	if len(doneKeys) == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, owedIssueSearchDone, doneKeys, doneParts, doneAt); err != nil {
		return 0, err
	}
	return len(doneKeys), nil
}

// issueSearchWideBytes is the stored bytes (pg_column_size, read from the TOAST pointer without the
// vector) over which an issue vector may hold more lexemes than IssueSearchWholeRewriteBound: on the
// fixture the bound was measured on, a lexeme of a vector over the bound takes at least 10.6 stored
// bytes, and 8 leaves a margin under that. Over it that fixture holds no vector within the bound but
// the two within 20 lexemes of it, which the narrowing reads and leaves whole.
const issueSearchWideBytes = IssueSearchWholeRewriteBound * 8

// wideIssueSearchCandidates reads, widest first, each issue whose stored vector takes more bytes
// than $1, with those bytes.
const wideIssueSearchCandidates = `
	select key, pg_column_size(search)::bigint from issues where pg_column_size(search) > $1
	order by pg_column_size(search) desc, key`

// narrowWideIssueSearch writes, of the issues $1 names, each one whose stored vector holds more
// lexemes than the single-row bound its spec row from its newest spec, marked narrowed_before_cut
// before the cutover, and its row its head, except where the cutover is refused (the widen's rows
// stay whole) or the spec is near the tsvector limit (its spec row would be null).
const narrowWideIssueSearch = `
	with wide as (
		select i.key, issue_spec_vector(issue_embedding_spec(i.key)) as spec from issues i
		where i.key = any($1::text[]) and length(i.search) > issue_search_whole_rewrite_bound()
			and not exists (select from issue_spec_search_state where cut_refused_at is not null)
	), written as (
		insert into issue_spec_search as s (issue_key, search, narrowed_before_cut)
		select key, spec, not issue_spec_search_cut() from wide where spec is not null
		on conflict (issue_key) do update set search = excluded.search,
			narrowed_before_cut = s.narrowed_before_cut or excluded.narrowed_before_cut
		returning issue_key
	)
	update issues i set search = issue_head_vector(i.key, i.title) from written where i.key = written.issue_key`

// WideIssueSearchBatches reads the issues whose stored vector may hold more lexemes than the
// single-row bound, judged by its stored bytes alone (issueSearchWideBytes), so no vector is read,
// widest first, and cuts them into batches within the fill's byte budget, an issue over it alone a
// batch. The boot of a release narrows them before it serves (NarrowWideIssueSearch).
func (s *Store) WideIssueSearchBatches(ctx context.Context) ([][]string, error) {
	type candidate struct {
		key   string
		bytes int64
	}
	var read []candidate
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, wideIssueSearchCandidates, issueSearchWideBytes)
		if err != nil {
			return err
		}
		read, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
			var c candidate
			return c, row.Scan(&c.key, &c.bytes)
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues whose vector may pass the single-row bound: %w", err)
	}
	var batches [][]string
	for len(read) > 0 {
		costs := make([]int64, len(read))
		for i, c := range read {
			costs[i] = c.bytes
		}
		n := issueSpecSearchBudgetPrefix(costs, issueSpecFillBudget)
		batch := make([]string, n)
		for i, c := range read[:n] {
			batch[i] = c.key
		}
		batches, read = append(batches, batch), read[n:]
	}
	return batches, nil
}

// NarrowWideIssueSearch narrows one batch of WideIssueSearchBatches in a transaction of its own:
// each issue whose stored vector holds more lexemes than the single-row bound gets its spec row and
// its head (narrowWideIssueSearch), so no write of the row enters its spec's lexemes in
// issues_search again. The batch holds its issues' owner locks before it begins (Pool.RunHolding),
// as the owed writes' batches do, and a row lock its writes meet ends it at the 1 ms lock_timeout
// (ErrIssueSpecSearchBusy), for the caller to run it again; a batch that dies rolls back whole, and
// the next boot reads what it left. It answers how many rows it narrowed.
func (s *Store) NarrowWideIssueSearch(ctx context.Context, keys []string) (int, error) {
	owners := make([]Owner, len(keys))
	for i, key := range keys {
		owners[i] = IssueOwner(key)
	}
	var narrowed int
	err := s.Pool.RunHolding(ctx, pgx.TxOptions{}, []HoldStep{HoldOwners(owners...)}, func(tx pgx.Tx) error {
		narrowed = 0
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, narrowWideIssueSearch, keys)
		narrowed = int(tag.RowsAffected())
		return err
	})
	if IsLockNotAvailable(err) {
		return 0, fmt.Errorf("%w: %w", ErrIssueSpecSearchBusy, err)
	}
	if err != nil {
		return 0, fmt.Errorf("narrow the wide issue rows %v: %w", keys, err)
	}
	return narrowed, nil
}

// IssueSpecSearchStep is what one StepIssueSpecSearch did.
type IssueSpecSearchStep struct {
	// Filled is the issues a fill batch wrote a spec row for, Narrowed the issue rows a narrowing
	// batch made their heads, Skipped the issues either left in its retry list because a writer held
	// their owner.
	Filled, Narrowed, Skipped int
	// Cut is a step that set the cutover; Waiting a step that found the fill done and the cutover
	// held off by an earlier build in the fleet or by issue-search-widen; Done the narrowing done, the
	// last step there is.
	Cut, Waiting, Done bool
}

// issueSpecSearchState locks the state row without waiting and reads where the passes stand.
const issueSpecSearchState = `
	select pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, fill_cursor, fill_retry,
		filled_at is not null, cut_at is not null, cut_refused_at is not null,
		narrow_cursor, narrow_retry, narrowed_at is not null
	from issue_spec_search_state for no key update nowait`

// issueSpecFillCandidates reads the next issues above the fill's cursor with the stored bytes of
// each one's newest whole spec version's vector (versions.SearchSizeOf, the spec's own vector), 0
// for an issue with none.
var issueSpecFillCandidates = `
	select i.key, coalesce((
		select ` + versions.SearchSizeOf("v") + ` from artifacts a join artifact_versions v on v.artifact_id = a.id
		where a.issue_key = i.key and a.is_primary and ` + versions.IsWhole("v") + `
		order by v.number desc limit 1), 0)
	from issues i where i.key = any($1::text[]) or i.key > $2
	order by i.key = any($1::text[]) desc, i.key limit $3`

// issueSpecFillWrite writes the spec row of each issue whose newest spec holds a word, where no
// row stands: one the spec version's owed write made is at least as new as this one.
const issueSpecFillWrite = `
	insert into issue_spec_search (issue_key, search)
	select k, issue_spec_vector(spec)
	from unnest($1::text[]) k cross join lateral (select issue_embedding_spec(k) as spec) s
	where spec ~ '[^[:space:]]'
	on conflict (issue_key) do nothing`

// issueSpecNarrowCandidates reads the next issues above the narrowing cursor with the stored
// bytes of each one's vector and spec row (pg_column_size, the TOAST pointer's size).
const issueSpecNarrowCandidates = `
	select i.key, coalesce(pg_column_size(i.search), 0) + coalesce((
		select pg_column_size(s.search) from issue_spec_search s where s.issue_key = i.key), 0)
	from issues i where i.key = any($1::text[]) or i.key > $2
	order by i.key = any($1::text[]) desc, i.key limit $3`

// issueSpecNarrow makes each whole issue row whose stored vector is its head joined with its spec
// row, byte for byte, that head. A row that does not recompose stays whole and answers as it did,
// and so does an issue still owed a spec row, whose reader keeps its whole row until the owed write.
const issueSpecNarrow = `
	update issues i set search = issue_head_vector(i.key, i.title)
	from issue_spec_search s
	where s.issue_key = i.key and i.key = any($1::text[]) and s.search is not null
		and issue_search_whole(i.search)
		and not exists (select from issue_search_owed o where o.issue_key = i.key)
		and i.search = issue_head_vector(i.key, i.title) || s.search`

// StepIssueSpecSearch makes one step of the issue spec table's passes, each a transaction of its
// own that first locks the state row without waiting: a fill batch, while issues stored before the
// migration lack their spec rows; then the cutover, once the fill is done, no process of a build
// that reads issues.search alone is in the fleet (earlier) and issue-search-widen has not refused
// it, which clears the term snapshots and queues each issue narrowed before it for its search table
// row again; then a narrowing batch, until every issue is passed. It waits for no transaction older than
// the migration: the step answers Waiting until each has ended. Each batch tries its issues' owner
// locks (TryLockOwners) and leaves a held one in its retry list, so a writer of the issue waits at
// its own hold for at most the batch and never for a batch inside its transaction. A state row
// another step holds answers ErrIssueSpecSearchBusy.
func (s *Store) StepIssueSpecSearch(ctx context.Context, earlier func(context.Context, Queryer) (bool, error)) (IssueSpecSearchStep, error) {
	var step IssueSpecSearchStep
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		step = IssueSpecSearchStep{}
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		var past, filled, cut, refused, narrowed bool
		var fillCursor, narrowCursor string
		var fillRetry, narrowRetry []string
		if err := tx.QueryRow(ctx, issueSpecSearchState).Scan(&past, &fillCursor, &fillRetry, &filled, &cut, &refused,
			&narrowCursor, &narrowRetry, &narrowed); err != nil {
			return err
		}
		switch {
		case !past:
			step.Waiting = true
			return nil
		case !filled:
			n, skipped, err := issueSpecSearchBatch(ctx, tx, issueSpecFillCandidates, issueSpecFillBudget,
				issueSpecFillWrite, fillCursor, fillRetry, "fill")
			step.Filled, step.Skipped = n, skipped
			return err
		case !cut:
			if refused {
				step.Waiting = true
				return nil
			}
			older, err := earlier(ctx, tx)
			if err != nil {
				return err
			}
			if older {
				step.Waiting = true
				return nil
			}
			step.Cut = true
			if _, err := tx.Exec(ctx, `update issue_spec_search_state set cut_at = now()`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, issueSearchTermsReset); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, issueSearchNarrowedBeforeCutRequeue)
			return err
		case !narrowed:
			n, skipped, err := issueSpecSearchBatch(ctx, tx, issueSpecNarrowCandidates, IssueSpecSearchNarrowBudget,
				issueSpecNarrow, narrowCursor, narrowRetry, "narrow")
			step.Narrowed, step.Skipped = n, skipped
			return err
		default:
			step.Done = true
			return nil
		}
	})
	if IsLockNotAvailable(err) {
		return IssueSpecSearchStep{}, fmt.Errorf("%w: %w", ErrIssueSpecSearchBusy, err)
	}
	if err != nil {
		return IssueSpecSearchStep{}, fmt.Errorf("step the issue spec table's passes: %w", err)
	}
	return step, nil
}

// IssueSearchWidenStep is what one StepIssueSearchWiden did.
type IssueSearchWidenStep struct {
	// Started is the step that added search_whole. Rebuilt is the issues a rebuild batch wrote it
	// for, Skipped the ones it left in its retry list because a writer held their owner. Indexed is
	// the step that built search_whole's GIN. Waiting is a swap left for a later step because more
	// spec lexemes are owed than its transaction catches up. Swapped is the step that made
	// search_whole the issues' search column; Refused the swap's step, which refuses the cutover.
	// Done is the widen's end, the step that dropped the old column or found nothing to do.
	Started          bool
	Rebuilt, Skipped int
	Indexed, Waiting bool
	Swapped, Refused bool
	Done             bool
}

// issueSearchWidenState locks the state row without waiting and reads where the widen stands: the
// cutover, its refusal, and the rebuild (search_whole kept since widen_started_at; its cursor, retry
// list and end).
const issueSearchWidenState = `
	select cut_at is not null, cut_refused_at is not null, widen_started_at is not null, widen_cursor, widen_retry,
		widened_at is not null
	from issue_spec_search_state for no key update nowait`

// issueSearchWidenColumns reads, once the state row is held, whether search_whole's GIN is built and
// valid (null where none stands), and whether the swap left the old column to drop. It reads the
// catalog of issues in a statement of its own so that the state row's lock clause stands beside no
// owner table.
const issueSearchWidenColumns = `
	select (select indisvalid from pg_index where indexrelid = to_regclass('issues_search_whole')),
		exists (select from pg_attribute where attrelid = 'issues'::regclass and attname = 'search_narrow' and not attisdropped)`

// issueSearchWidenFill writes the whole vector of each issue of the batch whose search_whole is
// null: a row that holds weight C as it stands, which is what a build before 20261221032447 read
// of it, else issue_search_vector from its current key, title and newest spec. One the issues
// trigger or the owed writes wrote since the rebuild began is current.
const issueSearchWidenFill = `
	update issues set search_whole = case when issue_search_whole(search) then search
		else issue_search_vector(key, title, issue_embedding_spec(key)) end
	where key = any($1::text[]) and search_whole is null`

// issueSearchWidenCatchUp writes search_whole for each issue still owed a write of its spec: the
// spec versions saved since the owed writes last ran.
const issueSearchWidenCatchUp = `
	update issues set search_whole = issue_search_vector(key, title, issue_embedding_spec(key))
	where key in (select issue_key from issue_search_owed)`

// issueSearchWidenSearchTriggers reads the definition of each trigger on issues whose column list
// names search: a trigger's column list holds the column's number, so the swap drops each and
// creates it again once search names the rebuilt column.
const issueSearchWidenSearchTriggers = `
	select t.tgname, pg_get_triggerdef(t.oid)
	from pg_trigger t join pg_attribute a on a.attrelid = t.tgrelid and a.attname = 'search'
	where t.tgrelid = 'issues'::regclass and not t.tgisinternal and a.attnum = any(t.tgattr::int2[])`

// issueSearchWidenRefuse ends the rebuild and refuses the cutover and clears it, so the issues
// trigger and the owed writes write every issue row whole again and no step narrows one; the
// narrowing starts over at a later cutover.
const issueSearchWidenRefuse = `
	update issue_spec_search_state set cut_at = null, cut_refused_at = coalesce(cut_refused_at, now()),
		widen_started_at = null, narrow_cursor = '', narrow_retry = '{}', narrowed_at = null`

// issueSearchWidenIndexLock is the session lock one widen holds while it builds search_whole's GIN,
// so a second run drops no index the first is building.
const issueSearchWidenIndexLock = `hashtextextended('issue_search_widen_index', 0)`

// issueSearchNarrowedBeforeCutRequeue queues each issue narrowed before the cutover for its search
// table row again: a build before 20261221032447 that drained the issue then wrote it from
// issues.search alone, the head, without the spec's words, which this one's drain writes again from
// the issue's effective vector.
const issueSearchNarrowedBeforeCutRequeue = `
	insert into search_items_queue (kind, item_id)
	select 'issue', issue_key from issue_spec_search where narrowed_before_cut`

// issueSearchTermsReset clears the term snapshot of each project with an issue that has a spec row,
// so the next term pass of either build counts the project in full. The cutover runs it: a pass
// composes an issue's old vector from its head and its spec row only after the cutover, and a
// window of queue rows written on both sides of it would hold an issue's first spec save before it
// read as a narrowed head. The widen's swap runs it: a queue row written before it describes an
// issue's old vector as its head and its spec row's, which a build before 20261221032447, and this
// one once the cutover is refused, reads as the issue's whole old vector.
const issueSearchTermsReset = `
	update search_term_totals t set snapshot = null
	where t.snapshot is not null and exists (
		select from issues i join issue_spec_search s on s.issue_key = i.key where i.project_key = t.project_key)`

// ErrIssueSearchWidenServing is a widen step that found a process of a build that reads
// issue_search_effective serving: such a build narrows a row before the cutover and writes a wide
// row whole after the widen refuses it, so the widen runs only with every process of it stopped.
var ErrIssueSearchWidenServing = errors.New("a Dispatch process of a build that reads the issue spec table serves; stop every one before issue-search-widen")

// StepIssueSearchWiden makes one step of the widen that envoy-dispatch issue-search-widen runs
// before a rollback to a build that reads issues.search alone, past the cutover or past the
// narrowing of a row before it. It rebuilds each
// issue's whole vector online in a new column, search_whole, with no index while it is filled: the
// first step adds it and sets widen_started_at, from when the issues trigger writes it at each key
// and title write and the owed writes at each spec version's (the catch-up); rebuild batches then
// fill it above the state row's widen cursor, bounded by the fill's budget and trying each issue's
// owner, as the fill's batches are; a step outside any transaction builds its GIN (create index
// concurrently, under a session lock no second run takes); and the swap, one transaction that
// locks issues whole, writes search_whole for each issue still owed a spec version (where their
// spec lexemes are within the lexeme budget; else the step runs a batch of the owed writes and
// leaves the swap for a later one: Waiting), makes it the search column and its GIN issues_search
// (the triggers whose column list names search created again), refuses the cutover and clears it,
// and clears the term snapshots
// (issueSearchTermsReset). The last step drops the old column, search_narrow; a widen that has
// ended since its refusal has nothing left to do. Each step first reads whether a process of a build
// that reads issue_search_effective serves (serving), and refuses with ErrIssueSearchWidenServing
// while one does. Each transaction is bounded as the
// passes' are (1 ms lock_timeout, 5 s transaction_timeout), so a widen that dies leaves its
// committed steps and resumes where they end. A lock another transaction holds answers
// ErrIssueSpecSearchBusy, for the caller to try again.
func (s *Store) StepIssueSearchWiden(ctx context.Context, serving func(context.Context, Queryer) (bool, error)) (IssueSearchWidenStep, error) {
	var step IssueSearchWidenStep
	var index, invalid bool
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		step, index, invalid = IssueSearchWidenStep{}, false, false
		if _, err := tx.Exec(ctx, issueSpecSearchBounds); err != nil {
			return err
		}
		var cut, refused, started, widened, narrowLeft bool
		var valid *bool
		var cursor string
		var retry []string
		if err := tx.QueryRow(ctx, issueSearchWidenState).Scan(&cut, &refused, &started, &cursor, &retry, &widened); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, issueSearchWidenColumns).Scan(&valid, &narrowLeft); err != nil {
			return err
		}
		live, err := serving(ctx, tx)
		if err != nil {
			return err
		}
		if live {
			return ErrIssueSearchWidenServing
		}
		switch {
		case narrowLeft:
			step.Done = true
			_, err := tx.Exec(ctx, `alter table issues drop column search_narrow`)
			return err
		case !started && refused && widened:
			step.Done = true
			return nil
		case !started:
			step.Started = true
			if _, err := tx.Exec(ctx, `alter table issues add column if not exists search_whole tsvector`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update issue_spec_search_state
				set widen_started_at = now(), widen_cursor = '', widen_retry = '{}', widened_at = null`)
			return err
		case !widened:
			n, skipped, err := issueSpecSearchBatch(ctx, tx, issueSpecNarrowCandidates, issueSpecFillBudget,
				issueSearchWidenFill, cursor, retry, "widen")
			step.Rebuilt, step.Skipped = n, skipped
			return err
		case valid == nil || !*valid:
			index, invalid = true, valid != nil
			return nil
		}
		waiting, err := issueSearchWidenSwap(ctx, tx)
		step.Waiting, step.Swapped, step.Refused = waiting, err == nil && !waiting, err == nil && !waiting
		return err
	})
	switch {
	case err == nil && index:
		err = s.indexSearchWhole(ctx, invalid)
		step.Indexed = err == nil
	case err == nil && step.Waiting:
		_, _, err = s.WriteOwedIssueSearch(ctx)
	}
	if errors.Is(err, ErrIssueSpecSearchBusy) {
		return IssueSearchWidenStep{}, err
	}
	if IsLockNotAvailable(err) {
		return IssueSearchWidenStep{}, fmt.Errorf("%w: %w", ErrIssueSpecSearchBusy, err)
	}
	if err != nil {
		return IssueSearchWidenStep{}, fmt.Errorf("step the issue search widen: %w", err)
	}
	return step, nil
}

// issueSearchWidenSwap is the widen's swap in tx, which holds the state row (StepIssueSearchWiden).
// It answers true, having changed nothing, where the spec lexemes still owed are more than the
// lexeme budget its catch-up writes.
func issueSearchWidenSwap(ctx context.Context, tx pgx.Tx) (bool, error) {
	var owed int64
	if err := tx.QueryRow(ctx, `select coalesce(sum(lexemes), 0) from issue_search_owed`).Scan(&owed); err != nil {
		return false, err
	}
	if owed > IssueSpecSearchLexemeBudget {
		return true, nil
	}
	if _, err := tx.Exec(ctx, `lock table issues in access exclusive mode`); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, issueSearchWidenCatchUp); err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, issueSearchWidenSearchTriggers)
	if err != nil {
		return false, err
	}
	type trigger struct{ name, definition string }
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (trigger, error) {
		var t trigger
		return t, row.Scan(&t.name, &t.definition)
	})
	if err != nil {
		return false, err
	}
	var statements []string
	for _, t := range triggers {
		statements = append(statements, `drop trigger `+pgx.Identifier{t.name}.Sanitize()+` on issues`)
	}
	statements = append(statements,
		`alter table issues rename column search to search_narrow`,
		`alter table issues rename column search_whole to search`,
		`alter index issues_search rename to issues_search_narrow`,
		`alter index issues_search_whole rename to issues_search`)
	for _, t := range triggers {
		statements = append(statements, t.definition)
	}
	statements = append(statements, issueSearchWidenRefuse, issueSearchTermsReset)
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return false, err
		}
	}
	return false, nil
}

// indexSearchWhole builds search_whole's GIN as issues_search's (fastupdate off) without blocking
// a write of issues, first dropping the invalid one a build that died left, under a session lock
// that keeps a second widen from dropping the index this one builds. Another widen holding the lock
// answers ErrIssueSpecSearchBusy. The build and the drop run under withoutTransactionWatch, as the
// search index build's do: a concurrent index build is outside the transactions the log covers,
// runs as long as issues takes to read, and bounds each of its lock waits instead, here at
// pgmigrate.IndexBuildLockTimeout. The setting stays with the session, so the connection is closed
// and dropped from the pool rather than given back.
func (s *Store) indexSearchWhole(ctx context.Context, invalid bool) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer closeAndDrop(ctx, conn, s.lockTimeout())
	var locked bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(`+issueSearchWidenIndexLock+`)`).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrIssueSpecSearchBusy
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock(`+issueSearchWidenIndexLock+`)`)
	}()
	building := withoutTransactionWatch(ctx)
	if _, err := conn.Exec(building, `select set_config('lock_timeout', $1, false)`,
		strconv.FormatInt(pgmigrate.IndexBuildLockTimeout.Milliseconds(), 10)); err != nil {
		return err
	}
	if invalid {
		if _, err := conn.Exec(building, `drop index concurrently if exists issues_search_whole`); err != nil {
			return err
		}
	}
	_, err = conn.Exec(building, `create index concurrently issues_search_whole on issues using gin (search_whole) with (fastupdate = off)`)
	return err
}

// issueSpecSearchBatch is one fill, narrowing or widen batch in tx, which holds the state row: the
// retry list's issues and the next above cursor, the prefix of them budget admits by the cost
// candidates reads, write over the ones whose owner it took, and the state row's cursor and retry
// list for pass (fill, narrow or widen), or its end where nothing is left. It answers the issues it
// wrote and the ones it left in the retry list.
func issueSpecSearchBatch(ctx context.Context, tx pgx.Tx, candidates string, budget int64, write, cursor string,
	retry []string, pass string) (int, int, error) {
	rows, err := tx.Query(ctx, candidates, retry, cursor, issueSpecSearchCandidates)
	if err != nil {
		return 0, 0, err
	}
	type candidate struct {
		key  string
		cost int64
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		return c, row.Scan(&c.key, &c.cost)
	})
	if err != nil {
		return 0, 0, err
	}
	if len(read) == 0 {
		_, err := tx.Exec(ctx, `update issue_spec_search_state set `+pass+`_retry = '{}', `+pass+`ed_at = now()`)
		return 0, 0, err
	}
	costs := make([]int64, len(read))
	for i, c := range read {
		costs[i] = c.cost
	}
	read = read[:issueSpecSearchBudgetPrefix(costs, budget)]
	retried := map[string]bool{}
	for _, key := range retry {
		retried[key] = true
	}
	owners := make([]Owner, len(read))
	nextCursor := cursor
	var leftRetry []string
	passed := map[string]bool{}
	for i, c := range read {
		owners[i] = IssueOwner(c.key)
		passed[c.key] = true
		if !retried[c.key] && c.key > nextCursor {
			nextCursor = c.key
		}
	}
	for _, key := range retry {
		if !passed[key] {
			leftRetry = append(leftRetry, key)
		}
	}
	taken, err := TryLockOwners(ctx, tx, owners...)
	if err != nil {
		return 0, 0, err
	}
	keys := make([]string, len(taken))
	took := map[string]bool{}
	for i, owner := range taken {
		keys[i] = owner.Key
		took[owner.Key] = true
	}
	for _, c := range read {
		if !took[c.key] {
			leftRetry = append(leftRetry, c.key)
		}
	}
	tag, err := tx.Exec(ctx, write, keys)
	if err != nil {
		return 0, 0, err
	}
	if leftRetry == nil {
		leftRetry = []string{}
	}
	if _, err := tx.Exec(ctx, `update issue_spec_search_state set `+pass+`_cursor = $1, `+pass+`_retry = $2`,
		nextCursor, leftRetry); err != nil {
		return 0, 0, err
	}
	return int(tag.RowsAffected()), len(read) - len(keys), nil
}
