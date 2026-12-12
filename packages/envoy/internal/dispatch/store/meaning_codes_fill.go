package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// The meaning codes fill writes each vector set's codes from the vectors stored before the set's
// triggers existed (meaning_codes_create_set, which migration 20261210033017 calls for the current
// set), one short transaction a batch. A set moves through four phases, recorded in its row of
// meaning_codes_sets with the cursor of the phase:
//
//   - fill: each window with a vector, by key, comments then documents, MeaningCodesFillBatch at a
//     time. A batch takes its source rows `for share skip locked`, so it waits on no row a writer
//     holds, and a writer that reaches a row the batch holds waits for the batch's commit, then
//     writes its own code through its trigger. The batch inserts only for keys whose source rows
//     it holds, `on conflict do nothing`, so it never replaces a row a trigger wrote.
//   - sweep: the same batch over the windows that still have no code or no half-precision row, by
//     spans of MeaningCodesReconcileBatch keys, which codes a row the fill skipped while a writer
//     held it and that writer rolled back. After a pass over both kinds it counts the windows
//     still uncoded that have an owner: none moves the set on, and otherwise another pass runs, at
//     most MeaningCodesMaxSweeps in all.
//   - reconcile: by spans of MeaningCodesReconcileBatch keys, it deletes each code whose source has
//     no vector of its model, and each half-precision row with no code. It locks the rows it would
//     delete `for update skip locked`, then deletes those it holds that still qualify in a
//     statement of its own, whose snapshot sees every write committed before it took them. After a
//     pass it counts the rows left to delete: none moves the set to done.
//   - done.
//
// A set whose row is paused writes nothing; an operator pauses and resumes it through the row.

// The fill's sizes. A fill batch reads a vector of each row from its source, so it is the
// smallest; a sweep or a reconcile batch reads keys and the null bitmap, and the vectors only of
// the few rows it codes.
const (
	// MeaningCodesFillBatch is how many windows one fill batch codes: about a second of a cold
	// vector read (1.5 to 2.2 ms a row), which is the longest a writer of one of its rows waits.
	MeaningCodesFillBatch = 500
	// MeaningCodesReconcileBatch is how many keys one sweep or reconcile batch spans.
	MeaningCodesReconcileBatch = 5000
	// MeaningCodesMaxSweeps is how many passes the sweep makes, and the reconcile makes, before it
	// stops and says so: rows still uncoded, or still to delete, after that many passes are a
	// fault for the operator, and the set stays in its phase, which keeps its codes from being
	// read as whole. Setting the row's sweeps back to 0 lets the fill try again.
	MeaningCodesMaxSweeps = 3
)

// The phases a set's row records (meaning_codes_sets.phase).
const (
	MeaningCodesPhaseFill      = "fill"
	MeaningCodesPhaseSweep     = "sweep"
	MeaningCodesPhaseReconcile = "reconcile"
	MeaningCodesPhaseDone      = "done"
)

// MeaningCodesPhases is every phase, in the order a set moves through them: the words the check
// on meaning_codes_sets.phase admits.
var MeaningCodesPhases = []string{MeaningCodesPhaseFill, MeaningCodesPhaseSweep, MeaningCodesPhaseReconcile, MeaningCodesPhaseDone}

// ErrMeaningCodesProgressGone is the registry the fill records its progress in not being there to
// read: the table gone from the database, or the set's row gone from the table. Nothing in this
// release deletes either but meaning_codes_drop_set, which retires the set with its tables.
var ErrMeaningCodesProgressGone = errors.New("the meaning codes fill has no registry row to record its place in")

// ErrMeaningCodesFillPaused is a set whose row is paused: the batch wrote nothing.
var ErrMeaningCodesFillPaused = errors.New("the meaning codes fill of the set is paused")

// ErrMeaningCodesPassesSpent is a set whose sweep or reconcile made MeaningCodesMaxSweeps passes
// and still found rows to write or delete: the batch wrote nothing.
var ErrMeaningCodesPassesSpent = errors.New("the meaning codes fill of the set made every pass it may and still has rows left")

// MeaningCodeSetFill is one set's row of meaning_codes_sets as the fill reads it.
type MeaningCodeSetFill struct {
	Set    MeaningCodeSet
	Phase  string
	Kind   string
	ID     string
	Sweeps int
	Paused bool
	// RequiresBackup and BackupRef are the row's backup gate: a set that requires a backup starts
	// paused, and the row refuses to unpause until it names one.
	RequiresBackup bool
	BackupRef      string
}

// MeaningCodeSetsToFill answers the row of every set whose codes are not done, by suffix.
func (s *Store) MeaningCodeSetsToFill(ctx context.Context) ([]MeaningCodeSetFill, error) {
	rows, err := s.Pool.Query(ctx, `
		select `+meaningCodeSetColumns+`, phase, kind, id, sweeps, paused, requires_backup, coalesce(backup_ref, '')
		  from meaning_codes_sets where phase <> 'done' order by suffix`)
	if err != nil {
		return nil, fmt.Errorf("read the meaning code sets the fill has left: %w", progressRowGone(ErrMeaningCodesProgressGone, err))
	}
	sets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MeaningCodeSetFill, error) {
		var set MeaningCodeSetFill
		return set, scanMeaningCodeSet(row, &set.Set, &set.Phase, &set.Kind, &set.ID, &set.Sweeps, &set.Paused,
			&set.RequiresBackup, &set.BackupRef)
	})
	if err != nil {
		return nil, fmt.Errorf("read the meaning code sets the fill has left: %w", progressRowGone(ErrMeaningCodesProgressGone, err))
	}
	return sets, nil
}

// MeaningCodesFillDone answers whether every set's codes are done. It reads the registry and takes
// no lock.
func (s *Store) MeaningCodesFillDone(ctx context.Context) (bool, error) {
	var left bool
	if err := s.Pool.QueryRow(ctx, `select exists (select 1 from meaning_codes_sets where phase <> 'done')`).Scan(&left); err != nil {
		return false, fmt.Errorf("read whether the meaning codes fill is done: %w", progressRowGone(ErrMeaningCodesProgressGone, err))
	}
	return !left, nil
}

// MeaningFillProgress is what one batch did.
type MeaningFillProgress struct {
	// Phase and Kind are where the set's cursor stands after the batch.
	Phase string
	Kind  string
	// Coded is how many code rows the batch wrote, and Halved how many half-precision rows.
	Coded, Halved int64
	// Deleted is how many code and half-precision rows a reconcile batch deleted.
	Deleted int64
	// Left is what a batch that ended a sweep or reconcile pass counted: the windows still
	// uncoded, or the rows still to delete. Zero otherwise.
	Left int64
	// WALBytes is the write-ahead log the whole cluster inserted from just before the batch's
	// transaction began to just after it committed, other writers included: the fill paces on it.
	WALBytes int64
}

// FillMeaningCodes runs one batch of set's phase in a transaction of its own and commits it. A
// paused set answers ErrMeaningCodesFillPaused, a set whose passes are spent
// ErrMeaningCodesPassesSpent, and a set already done answers its phase and writes nothing.
func (s *Store) FillMeaningCodes(ctx context.Context, set MeaningCodeSet) (MeaningFillProgress, error) {
	return s.fillMeaningCodes(ctx, set, meaningCodesFill{})
}

// meaningCodesFill is what a test may change of a batch. The zero value is the fill's own.
type meaningCodesFill struct {
	// meaningCodesFillBetween runs inside a batch's transaction once its statement has locked,
	// read and written its rows (a fill or a sweep), or locked the rows it would delete (a
	// reconcile), before the batch moves the cursor and commits: a test holds a batch there.
	meaningCodesFillBetween func(ctx context.Context, tx pgx.Tx, phase string, keys []string)
	// batch, when set, takes the place of a fill or a sweep batch's statement, and lockForUpdate
	// the place of a reconcile batch's `for update skip locked`: a test's control forms.
	batch         func(ctx context.Context, tx pgx.Tx, phase string, set MeaningCodeSet, kind, after string) (meaningCodesBatch, error)
	lockForUpdate string
	// walStart, when set, is given the log position the batch's measurement starts from.
	walStart func(lsn string)
}

// meaningCodesBatch is what a fill or sweep statement answers: the keys it coded, by key, the rows
// it wrote, and for a sweep the last key of the span it read (a fill's span ends at its last key).
type meaningCodesBatch struct {
	keys          []string
	spanEnd       string
	coded, halved int64
}

func (s *Store) fillMeaningCodes(ctx context.Context, set MeaningCodeSet, form meaningCodesFill) (MeaningFillProgress, error) {
	var start string
	if err := s.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
		return MeaningFillProgress{}, fmt.Errorf("read the write-ahead log position before a meaning codes batch: %w", err)
	}
	if form.walStart != nil {
		form.walStart(start)
	}
	progress, err := s.meaningCodesBatchTx(ctx, set, form)
	if err != nil {
		return progress, err
	}
	if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).
		Scan(&progress.WALBytes); err != nil {
		return progress, fmt.Errorf("read the write-ahead log a meaning codes batch made: %w", err)
	}
	return progress, nil
}

func (s *Store) meaningCodesBatchTx(ctx context.Context, set MeaningCodeSet, form meaningCodesFill) (MeaningFillProgress, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return MeaningFillProgress{}, fmt.Errorf("begin a meaning codes batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var phase, kind, id string
	var sweeps int
	var paused bool
	if err := tx.QueryRow(ctx, `select phase, kind, id, sweeps, paused from meaning_codes_sets where suffix = $1 for update`,
		set.Suffix).Scan(&phase, &kind, &id, &sweeps, &paused); err != nil {
		return MeaningFillProgress{}, fmt.Errorf("take the meaning codes fill's row of set %q: %w", set.Suffix,
			progressRowGone(ErrMeaningCodesProgressGone, err))
	}
	progress := MeaningFillProgress{Phase: phase, Kind: kind}
	switch {
	case phase == MeaningCodesPhaseDone:
		return progress, nil
	case paused:
		return progress, ErrMeaningCodesFillPaused
	case phase != MeaningCodesPhaseFill && sweeps >= MeaningCodesMaxSweeps:
		return progress, fmt.Errorf("%w: set %q, phase %s, %d passes", ErrMeaningCodesPassesSpent, set.Suffix, phase, sweeps)
	}
	next := meaningCodesCursor{phase: phase, kind: kind, id: id, sweeps: sweeps}
	switch phase {
	case MeaningCodesPhaseFill, MeaningCodesPhaseSweep:
		batch := form.batch
		if batch == nil {
			batch = meaningCodesBatchStatement
		}
		written, err := batch(ctx, tx, phase, set, kind, id)
		if err != nil {
			return progress, fmt.Errorf("write a meaning codes %s batch of set %q (%s after %q): %w", phase, set.Suffix, kind, id, err)
		}
		if form.meaningCodesFillBetween != nil {
			form.meaningCodesFillBetween(ctx, tx, phase, written.keys)
		}
		progress.Coded, progress.Halved = written.coded, written.halved
		if written.spanEnd != "" {
			next.id = written.spanEnd
		} else if err := next.endKind(ctx, tx, set, &progress); err != nil {
			return progress, err
		}
	case MeaningCodesPhaseReconcile:
		deleted, spanEnd, err := reconcileMeaningCodes(ctx, tx, set, kind, id, form)
		if err != nil {
			return progress, fmt.Errorf("reconcile a span of set %q's meaning codes (%s after %q): %w", set.Suffix, kind, id, err)
		}
		progress.Deleted = deleted
		if spanEnd != "" {
			next.id = spanEnd
		} else if err := next.endKind(ctx, tx, set, &progress); err != nil {
			return progress, err
		}
	default:
		return progress, fmt.Errorf("the meaning codes fill's row of set %q holds phase %q", set.Suffix, phase)
	}
	if _, err := tx.Exec(ctx, `update meaning_codes_sets set phase = $2, kind = $3, id = $4, sweeps = $5 where suffix = $1`,
		set.Suffix, next.phase, next.kind, next.id, next.sweeps); err != nil {
		return progress, fmt.Errorf("move the meaning codes fill's cursor of set %q: %w", set.Suffix, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return progress, fmt.Errorf("commit a meaning codes batch of set %q: %w", set.Suffix, err)
	}
	progress.Phase, progress.Kind = next.phase, next.kind
	if next.phase != MeaningCodesPhaseFill && next.sweeps >= MeaningCodesMaxSweeps && progress.Left > 0 {
		slog.Error("dispatch: the meaning codes fill made every pass it may and rows are left; the set stays in its phase, and setting its sweeps back to 0 tries again",
			"set", set.Suffix, "phase", next.phase, "passes", next.sweeps, "left", progress.Left)
	}
	return progress, nil
}

// meaningCodesCursor is where a set's row moves after a batch.
type meaningCodesCursor struct {
	phase, kind, id string
	sweeps          int
}

// endKind moves the cursor past the kind whose keys a batch found no more of: to the next kind,
// or past the last kind to the end of the phase's pass. A pass of the fill ends in the sweep. A
// pass of the sweep or the reconcile counts what it left (progress.Left), and moves on where it
// left nothing, and otherwise starts another pass, to MeaningCodesMaxSweeps passes.
func (c *meaningCodesCursor) endKind(ctx context.Context, tx pgx.Tx, set MeaningCodeSet, progress *MeaningFillProgress) error {
	c.id = ""
	if c.kind == MeaningCodeComment {
		c.kind = MeaningCodeDocument
		return nil
	}
	c.kind = MeaningCodeComment
	switch c.phase {
	case MeaningCodesPhaseFill:
		c.phase, c.sweeps = MeaningCodesPhaseSweep, 0
		return nil
	case MeaningCodesPhaseSweep:
		left, err := countMeaningCodesUncoded(ctx, tx, set)
		if err != nil {
			return err
		}
		progress.Left = left
		if left == 0 {
			c.phase, c.sweeps = MeaningCodesPhaseReconcile, 0
			return nil
		}
	case MeaningCodesPhaseReconcile:
		left, err := countMeaningCodesExtra(ctx, tx, set)
		if err != nil {
			return err
		}
		progress.Left = left
		if left == 0 {
			c.phase, c.sweeps = MeaningCodesPhaseDone, 0
			return nil
		}
	}
	c.sweeps++
	return nil
}

// meaningCodesSource is what a statement over a set's store names: the store, the condition that
// keeps its rows to the set, and the model each row carries, with the arguments these add after
// a statement's own.
type meaningCodesSource struct {
	table, inSet, model, vectorKept string
	args                            []any
}

// sourceOf is set's store as a statement reads it, its own arguments numbered from first. A row
// of the set is a window vector of the set when its vector, its model and its embedded_at are all
// there (vectorKept), as the triggers' write of a code asks.
func sourceOf(set MeaningCodeSet, first int) meaningCodesSource {
	if set.Store == MeaningCodeStoreSetRows {
		setID := int64(0)
		if set.SetID != nil {
			setID = *set.SetID
		}
		return meaningCodesSource{
			table:      "public.embedding_set_rows",
			inSet:      "e.set_id = $" + strconv.Itoa(first) + " and ",
			model:      "$" + strconv.Itoa(first+1) + "::text",
			vectorKept: "e.embedding is not null and e.embedded_at is not null",
			args:       []any{setID, set.Identity},
		}
	}
	return meaningCodesSource{
		table:      "public.embeddings",
		model:      "e.model",
		vectorKept: "e.embedding is not null and e.model is not null and e.embedded_at is not null",
	}
}

// meaningCodesBatchStatement runs one fill or sweep batch of set over kind, past the key after,
// and answers what it wrote. Its owned, coded and halved steps are the triggers' write of a code
// (meaning_codes_write) for a batch of rows at once.
func meaningCodesBatchStatement(ctx context.Context, tx pgx.Tx, phase string, set MeaningCodeSet, kind, after string) (meaningCodesBatch, error) {
	statement, args := meaningCodesBatchSQL(phase, set, kind, after)
	var written meaningCodesBatch
	if err := tx.QueryRow(ctx, statement, args...).Scan(&written.keys, &written.spanEnd, &written.coded, &written.halved); err != nil {
		return meaningCodesBatch{}, err
	}
	return written, nil
}

// meaningCodesBatchSQL is the statement of one fill or sweep batch and its arguments: $1 is the
// kind, $2 the key the cursor stands at, $3 the batch's size, and the store's own after them.
//
// A batch spans the next $3 keys of its kind past the cursor, whatever their vectors: a read of
// the store's primary key alone, from the cursor bound as a value, in key order, so it is one
// bounded descent of the key wherever the cursor stands. It then takes each key's row by that key,
// one probe a key in a subquery of its own that a planner cannot turn into a read of the whole
// store through another index whose predicate the batch's conditions imply, as a join of the span
// with the store could be (the plan test, TestTheMeaningCodesFillBatchReadsOneBoundedIndexScan,
// holds the shape). It keeps the rows with a vector, and for the sweep only those that lack a code
// or a half-precision row; the cursor moves to the span's last key.
func meaningCodesBatchSQL(phase string, set MeaningCodeSet, kind, after string) (string, []any) {
	source := sourceOf(set, 4)
	dimension := strconv.Itoa(set.Dimension)
	uncoded := ""
	if phase != MeaningCodesPhaseFill {
		uncoded = `
				   and (not exists (select 1 from ` + set.CodeTable(kind) + ` c where c.id = e.id)
				        or not exists (select 1 from ` + set.HalfvecTable() + ` h where h.kind = e.kind and h.id = e.id))`
	}
	statement := `
		with span as materialized (
			select e.id from ` + source.table + ` e
			 where ` + source.inSet + `e.kind = $1 and e.id > $2 order by e.id limit $3
		), batch as materialized (
			select r.* from span s cross join lateral (
				select e.kind, e.id, ` + source.model + ` as model, e.embedded_at, e.covers,
				       public.binary_quantize(e.embedding)::bit(` + dimension + `) as bits,
				       e.embedding::public.halfvec(` + dimension + `) as half
				  from ` + source.table + ` e
				 where ` + source.inSet + `e.kind = $1 and e.id = s.id and ` + source.vectorKept + uncoded + `
				   for share of e skip locked
			) r
		), owned as materialized (
			select b.*, o.owner_id, o.issue_key, o.project_key, o.author_id, o.author_kind
			  from batch b cross join lateral public.meaning_code_owner(b.kind, b.id) o
		), coded as (
			insert into ` + set.CodeTable(kind) + ` (id, owner_id, issue_key, project_key, author_id, author_kind, model, embedded_at, bits)
			select id, owner_id, issue_key, project_key, author_id, author_kind, model, embedded_at, bits from owned
			on conflict (id) do nothing
			returning 1
		), halved as (
			insert into ` + set.HalfvecTable() + ` (kind, id, embedding, covers)
			select kind, id, half, covers from owned
			on conflict (kind, id) do nothing
			returning 1
		)
		select array(select b.id from batch b order by b.id), coalesce((select max(s.id) from span s), ''),
		       (select count(*) from coded), (select count(*) from halved)`
	return statement, append([]any{kind, after, meaningCodesBatchSize(phase)}, source.args...)
}

func meaningCodesBatchSize(phase string) int {
	if phase == MeaningCodesPhaseFill {
		return MeaningCodesFillBatch
	}
	return MeaningCodesReconcileBatch
}

// reconcileMeaningCodes deletes, over the next span of keys of kind past after, each code whose
// source has no vector of its model, with its half-precision row, and each half-precision row with
// no code, and answers the rows it deleted and the span's last key, "" where the span is empty.
//
// It locks before it deletes, and deletes only what it holds. The rows that qualify under the
// first statement's snapshot are locked `for update skip locked`, the codes and then their
// half-precision rows, so the batch waits on no row a writer holds; a writer that reaches a locked
// row waits for this batch, then writes its own row through its trigger. A code is deleted only
// where its half-precision row is held too or is absent, and only if it still qualifies under the
// delete's own snapshot, taken after the lock: a code a writer committed after the first statement
// began is read as it now stands rather than deleted for what it was.
func reconcileMeaningCodes(ctx context.Context, tx pgx.Tx, set MeaningCodeSet, kind, after string, form meaningCodesFill) (int64, string, error) {
	lock := form.lockForUpdate
	if lock == "" {
		lock = "for update skip locked"
	}
	var span []string
	if err := tx.QueryRow(ctx, `
		select array(select u.id from (select c.id from `+set.CodeTable(kind)+` c where c.id > $2
		                               union
		                               select h.id from `+set.HalfvecTable()+` h where h.kind = $1 and h.id > $2) u
		              order by u.id limit $3)`, kind, after, MeaningCodesReconcileBatch).Scan(&span); err != nil {
		return 0, "", fmt.Errorf("read the span: %w", err)
	}
	if len(span) == 0 {
		return 0, "", nil
	}
	source := sourceOf(set, 3)
	noVector := `not exists (select 1 from ` + source.table + ` e
		 where ` + source.inSet + `e.kind = $1 and e.id = c.id and ` + source.vectorKept + ` and ` + source.model + ` = c.model)`
	codes, err := lockedIDs(ctx, tx, `select c.id from `+set.CodeTable(kind)+` c where c.id = any($2) and `+noVector+`
		 order by c.id `+lock, append([]any{kind, span}, source.args...)...)
	if err != nil {
		return 0, "", fmt.Errorf("lock the codes whose source has no vector of their model: %w", err)
	}
	halves, err := lockedIDs(ctx, tx, `select h.id from `+set.HalfvecTable()+` h
		 where h.kind = $1 and h.id = any($2) and (h.id = any($3) or not exists (select 1 from `+set.CodeTable(kind)+` c where c.id = h.id))
		 order by h.id `+lock, kind, span, codes)
	if err != nil {
		return 0, "", fmt.Errorf("lock the half-precision rows to delete: %w", err)
	}
	if form.meaningCodesFillBetween != nil {
		form.meaningCodesFillBetween(ctx, tx, MeaningCodesPhaseReconcile, codes)
	}
	if len(codes) == 0 && len(halves) == 0 {
		return 0, span[len(span)-1], nil
	}
	var deleted int64
	if err := tx.QueryRow(ctx, `
		with gone as (
			delete from `+set.CodeTable(kind)+` c
			 where c.id = any($2) and `+noVector+`
			   and (c.id = any($`+strconv.Itoa(3+len(source.args))+`)
			        or not exists (select 1 from `+set.HalfvecTable()+` h where h.kind = $1 and h.id = c.id))
			returning c.id
		), halves as (
			delete from `+set.HalfvecTable()+` h
			 where h.kind = $1 and h.id = any($`+strconv.Itoa(3+len(source.args))+`)
			   and (h.id in (select g.id from gone g)
			        or not exists (select 1 from `+set.CodeTable(kind)+` c where c.id = h.id))
			returning 1
		)
		select (select count(*) from gone) + (select count(*) from halves)`,
		append(append([]any{kind, codes}, source.args...), halves)...).Scan(&deleted); err != nil {
		return 0, "", fmt.Errorf("delete the codes and half-precision rows it holds: %w", err)
	}
	return deleted, span[len(span)-1], nil
}

func lockedIDs(ctx context.Context, tx pgx.Tx, statement string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// countMeaningCodesUncoded counts, over both kinds, the windows of set with a vector and an owner
// that still lack a code or a half-precision row.
func countMeaningCodesUncoded(ctx context.Context, tx pgx.Tx, set MeaningCodeSet) (int64, error) {
	var total int64
	for _, kind := range MeaningCodeKinds {
		source := sourceOf(set, 2)
		var left int64
		if err := tx.QueryRow(ctx, `
			select count(*) from `+source.table+` e
			 where `+source.inSet+`e.kind = $1 and `+source.vectorKept+` and `+source.model+` is not null
			   and (not exists (select 1 from `+set.CodeTable(kind)+` c where c.id = e.id)
			        or not exists (select 1 from `+set.HalfvecTable()+` h where h.kind = e.kind and h.id = e.id))
			   and exists (select 1 from public.meaning_code_owner(e.kind, e.id))`,
			append([]any{kind}, source.args...)...).Scan(&left); err != nil {
			return 0, fmt.Errorf("count the uncoded windows of set %q (%s): %w", set.Suffix, kind, err)
		}
		total += left
	}
	return total, nil
}

// countMeaningCodesExtra counts, over both kinds, the codes of set whose source has no vector of
// their model, and the half-precision rows with no code.
func countMeaningCodesExtra(ctx context.Context, tx pgx.Tx, set MeaningCodeSet) (int64, error) {
	var total int64
	for _, kind := range MeaningCodeKinds {
		source := sourceOf(set, 2)
		var left int64
		if err := tx.QueryRow(ctx, `
			select (select count(*) from `+set.CodeTable(kind)+` c
			         where not exists (select 1 from `+source.table+` e
			                            where `+source.inSet+`e.kind = $1 and e.id = c.id and `+source.vectorKept+` and `+source.model+` = c.model))
			     + (select count(*) from `+set.HalfvecTable()+` h
			         where h.kind = $1 and not exists (select 1 from `+set.CodeTable(kind)+` c where c.id = h.id))`,
			append([]any{kind}, source.args...)...).Scan(&left); err != nil {
			return 0, fmt.Errorf("count the meaning codes of set %q left to delete (%s): %w", set.Suffix, kind, err)
		}
		total += left
	}
	return total, nil
}
