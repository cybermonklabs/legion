package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	taskRunStartsFillBatch  = 128
	taskRunStartsFillMargin = 5 * time.Second
	taskRunStartsOwedGroup  = 128
)

const taskRunStartsOwedVersions = `
	from artifact_versions v
	left join public.artifact_version_forms f on f.version_id = v.id
	where f.task_run_starts is null
	  and coalesce(octet_length(v.markdown), f.text_length, 0) > 0
	  and not exists (select from public.task_run_starts_fill_unreadable u where u.version_id = v.id)`

// TaskRunStartsOwed reports whether any stored document version owes its task run starts. A
// version owes them while it has text, its text reads, and artifact_version_forms holds no value
// for it; an empty value is a value. A version whose text or tasks the fill could not read is
// recorded in task_run_starts_fill_unreadable and is not owed. The fill has ended exactly while
// this reads false, and a version an earlier build writes without its value makes it true again
// until the fill has filled it. The read takes no text, only the length of each version's text
// from its row or its form row, and since no index holds a missing value it scans both tables.
func TaskRunStartsOwed(ctx context.Context, q Queryer) (bool, error) {
	var owed bool
	if err := q.QueryRow(ctx, `select exists (select 1 `+taskRunStartsOwedVersions+`)`).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether any version owes its task run starts: %w", err)
	}
	return owed, nil
}

// TaskRunStartsFill counts what one call of FillTaskRunStartsBatches did.
type TaskRunStartsFill struct {
	// Batches counts the committed batches, each of which moved a stored position, stored a value
	// or recorded an unreadable version.
	Batches int
	// Plans counts the plan documents the fill recorded.
	Plans int
	// Filled counts the versions given their task run starts.
	Filled int64
	// Unreadable counts the versions recorded as unreadable.
	Unreadable int
	// Ended is whether the call's last TaskRunStartsOwed read found no version owed.
	Ended bool
}

// FillTaskRunStartsBatches stores the task run starts that document versions owe, in batches that
// each read all their versions first and then, in one transaction, store the values, record the
// versions they could not read and move the position task_run_starts_fill keeps, so that a call
// that stops loses at most the batch in hand and the next call goes on from the position. Until
// its walk has passed the last version, it searches every version for plan documents a page at a
// time and then walks every version. From then on, and at every later call, it reads
// TaskRunStartsOwed: while that is true it fills each document that holds an owed version, from its
// latest recorded unreadable version below the first owed one, or else from the version before the
// version before it, and reads no other document's text, so that each document gets the values the
// walk would give it.
//
// A batch covers at most 128 versions, read task_run_starts_fill.read_size at a time, and stops
// reading, keeping what it read, once the time left before deadline by now is less than 5 s and
// the longest read the call has seen; a zero deadline never stops it. The caller ends ctx at
// deadline: a read cut there halves read_size, down to one version, for every later call. A
// version whose text or tasks cannot be read is recorded with the class of its error, logged with
// the first such version of its document the call meets, and not counted as owed. A batch a
// deadlock ended runs again. The call returns once TaskRunStartsOwed reads false (Ended), once its
// time is up, or once a pass over the owed documents stored nothing.
func FillTaskRunStartsBatches(ctx context.Context, pool *Pool, now func() time.Time, deadline time.Time) (TaskRunStartsFill, error) {
	f := &taskRunStartsFiller{pool: pool, now: now, deadline: deadline}
	for f.fits() {
		state, err := readTaskRunStartsFillState(ctx, pool)
		if err != nil {
			return f.fill, err
		}
		var more bool
		switch {
		case state.swept:
			more, err = f.refill(ctx, state)
		case state.plans.ArtifactID == "" && !state.plansDone:
			more, err = f.begin(ctx, state)
		case !state.plansDone:
			more, err = f.searchPlans(ctx, state)
		default:
			more, err = f.walk(ctx, state)
		}
		if err != nil || !more {
			return f.fill, f.shrunk(ctx, err)
		}
	}
	return f.fill, nil
}

type taskRunStartsFiller struct {
	pool     *Pool
	now      func() time.Time
	deadline time.Time
	longest  time.Duration
	reported string
	fill     TaskRunStartsFill
}

type taskRunStartsFillState struct {
	plans     versions.TaskRunStartsCursor
	plansDone bool
	cursor    versions.TaskRunStartsCursor
	swept     bool
	readSize  int
}

type unreadableTaskRunStarts struct {
	version versions.TaskRunStartsCursor
	err     error
}

type owedTaskRunStartsDocument struct {
	artifactID string
	first      int
}

type taskRunStartsBatch struct {
	cursor     versions.TaskRunStartsCursor
	filled     int64
	unreadable []unreadableTaskRunStarts
}

func (f *taskRunStartsFiller) fits() bool {
	return f.deadline.IsZero() || f.deadline.Sub(f.now()) >= taskRunStartsFillMargin+f.longest
}

func (f *taskRunStartsFiller) timed(read func() error) error {
	started := f.now()
	err := read()
	f.longest = max(f.longest, f.now().Sub(started))
	return err
}

func (f *taskRunStartsFiller) shrunk(ctx context.Context, err error) error {
	if err == nil || f.deadline.IsZero() || f.now().Before(f.deadline) {
		return err
	}
	if _, shrinkErr := f.pool.Exec(context.WithoutCancel(ctx), `
		update public.task_run_starts_fill set read_size = greatest(read_size / 2, 1)`); shrinkErr != nil {
		return errors.Join(err, fmt.Errorf("halve the task run starts fill's reads: %w", shrinkErr))
	}
	return err
}

func readTaskRunStartsFillState(ctx context.Context, q Queryer) (taskRunStartsFillState, error) {
	var state taskRunStartsFillState
	err := q.QueryRow(ctx, `
		select coalesce(plans_artifact_id::text, ''), coalesce(plans_number, 0), plans_done,
		       coalesce(artifact_id::text, ''), coalesce(number, 0), recalculated_starts, swept, read_size
		from public.task_run_starts_fill`).Scan(&state.plans.ArtifactID, &state.plans.Number, &state.plansDone,
		&state.cursor.ArtifactID, &state.cursor.Number, &state.cursor.RecalculatedStarts, &state.swept, &state.readSize)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, errors.New("task_run_starts_fill holds no row: its migration inserts the one row the task run starts fill keeps its position in")
	}
	if err != nil {
		return state, fmt.Errorf("read the task run starts fill's position: %w", err)
	}
	return state, nil
}

func (f *taskRunStartsFiller) begin(ctx context.Context, state taskRunStartsFillState) (bool, error) {
	owed, err := TaskRunStartsOwed(ctx, f.pool)
	if err != nil {
		return false, err
	}
	if owed {
		return f.searchPlans(ctx, state)
	}
	if _, err := f.pool.Exec(ctx, `update public.task_run_starts_fill set swept = true`); err != nil {
		return false, fmt.Errorf("record that the task run starts fill owes nothing at its first start: %w", err)
	}
	f.fill.Batches++
	f.fill.Ended = true
	return false, nil
}

func (f *taskRunStartsFiller) searchPlans(ctx context.Context, state taskRunStartsFillState) (bool, error) {
	var recorded int64
	err := f.batch(ctx, func(tx pgx.Tx) error {
		var plans []string
		position, searched := state.plans, false
		for n := 0; n < taskRunStartsFillBatch && !searched; n += state.readSize {
			if n > 0 && !f.fits() {
				break
			}
			var found []string
			var last versions.TaskRunStartsCursor
			if err := f.timed(func() error {
				var err error
				found, last, err = versions.FindTaskRunPlanPage(ctx, tx, position, state.readSize)
				return err
			}); err != nil {
				return err
			}
			plans = append(plans, found...)
			if searched = last.ArtifactID == ""; !searched {
				position = last
			}
		}
		tag, err := tx.Exec(ctx, `
			insert into public.task_run_starts_fill_plans (artifact_id) select unnest($1::uuid[])
			on conflict (artifact_id) do nothing`, plans)
		if err != nil {
			return fmt.Errorf("record plan documents: %w", err)
		}
		recorded = tag.RowsAffected()
		if searched {
			_, err = tx.Exec(ctx, `update public.task_run_starts_fill set plans_done = true`)
		} else {
			_, err = tx.Exec(ctx, `update public.task_run_starts_fill set plans_artifact_id = $1::uuid, plans_number = $2`,
				position.ArtifactID, position.Number)
		}
		return err
	})
	if err != nil {
		return false, err
	}
	f.fill.Batches++
	f.fill.Plans += int(recorded)
	return true, nil
}

func (f *taskRunStartsFiller) walk(ctx context.Context, state taskRunStartsFillState) (bool, error) {
	var batch taskRunStartsBatch
	err := f.batch(ctx, func(tx pgx.Tx) error {
		var err error
		if batch, err = f.fillRows(ctx, tx, state.cursor, "", state.readSize); err != nil {
			return err
		}
		if batch.cursor.ArtifactID == "" {
			_, err = tx.Exec(ctx, `update public.task_run_starts_fill
				set swept = true, artifact_id = null, number = null, recalculated_starts = null`)
			return err
		}
		return storeTaskRunStartsPosition(ctx, tx, batch.cursor)
	})
	if err != nil {
		return false, err
	}
	f.committed(batch)
	return true, nil
}

func (f *taskRunStartsFiller) refill(ctx context.Context, state taskRunStartsFillState) (bool, error) {
	owed, err := TaskRunStartsOwed(ctx, f.pool)
	if err != nil {
		return false, err
	}
	if f.fill.Ended = !owed; !owed {
		return false, nil
	}
	documents, err := owedTaskRunStartsDocuments(ctx, f.pool)
	if err != nil {
		return false, err
	}
	stored := false
	for _, document := range documents {
		if !f.fits() {
			break
		}
		after, err := f.refillStart(ctx, document, state.cursor)
		if err != nil {
			return false, err
		}
		for after.ArtifactID != "" {
			if !f.fits() {
				return stored, nil
			}
			var batch taskRunStartsBatch
			if err := f.batch(ctx, func(tx pgx.Tx) error {
				var err error
				if batch, err = f.fillRows(ctx, tx, after, document.artifactID, state.readSize); err != nil {
					return err
				}
				if batch.cursor.ArtifactID == "" {
					_, err = tx.Exec(ctx, `update public.task_run_starts_fill
						set artifact_id = null, number = null, recalculated_starts = null`)
					return err
				}
				return storeTaskRunStartsPosition(ctx, tx, batch.cursor)
			}); err != nil {
				return false, err
			}
			f.committed(batch)
			stored = stored || batch.filled > 0 || len(batch.unreadable) > 0
			after = batch.cursor
		}
	}
	return stored, nil
}

func (f *taskRunStartsFiller) refillStart(ctx context.Context, document owedTaskRunStartsDocument, stored versions.TaskRunStartsCursor) (versions.TaskRunStartsCursor, error) {
	var start versions.TaskRunStartsCursor
	var recorded int64
	err := f.batch(ctx, func(tx pgx.Tx) error {
		recorded = 0
		var unreadable int
		var plan bool
		if err := tx.QueryRow(ctx, `
			select coalesce((select max(number) from public.task_run_starts_fill_unreadable
			                 where artifact_id = $1::uuid and number < $2), 0),
			       exists (select from public.task_run_starts_fill_plans where artifact_id = $1::uuid)`,
			document.artifactID, document.first).Scan(&unreadable, &plan); err != nil {
			return fmt.Errorf("read where the refill of document %s starts: %w", document.artifactID, err)
		}
		start = versions.TaskRunStartsCursor{ArtifactID: document.artifactID, Number: max(document.first-3, 0)}
		if unreadable > 0 {
			start.Number = unreadable - 1
		}
		if stored.ArtifactID == document.artifactID && stored.Number >= start.Number && stored.Number < document.first {
			start = stored
		}
		if plan {
			return nil
		}
		plans, err := versions.FindTaskRunPlanHistories(ctx, tx, document.artifactID)
		if err != nil || len(plans) == 0 {
			return err
		}
		tag, err := tx.Exec(ctx, `insert into public.task_run_starts_fill_plans (artifact_id) values ($1::uuid) on conflict (artifact_id) do nothing`,
			document.artifactID)
		recorded = tag.RowsAffected()
		return err
	})
	f.fill.Plans += int(recorded)
	return start, err
}

func owedTaskRunStartsDocuments(ctx context.Context, q Queryer) ([]owedTaskRunStartsDocument, error) {
	rows, err := q.Query(ctx, `select v.artifact_id::text, min(v.number) `+taskRunStartsOwedVersions+`
		group by v.artifact_id order by v.artifact_id limit $1`, taskRunStartsOwedGroup)
	if err != nil {
		return nil, fmt.Errorf("list the documents that owe task run starts: %w", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedTaskRunStartsDocument, error) {
		var document owedTaskRunStartsDocument
		err := row.Scan(&document.artifactID, &document.first)
		return document, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the documents that owe task run starts: %w", err)
	}
	return documents, nil
}

func storeTaskRunStartsPosition(ctx context.Context, tx pgx.Tx, cursor versions.TaskRunStartsCursor) error {
	var recalculated any
	if cursor.RecalculatedStarts != nil {
		recalculated = cursor.RecalculatedStarts
	}
	_, err := tx.Exec(ctx, `update public.task_run_starts_fill set artifact_id = $1::uuid, number = $2, recalculated_starts = $3`,
		cursor.ArtifactID, cursor.Number, recalculated)
	return err
}

func (f *taskRunStartsFiller) fillRows(ctx context.Context, tx pgx.Tx, after versions.TaskRunStartsCursor, artifactID string, size int) (taskRunStartsBatch, error) {
	rows, err := tx.Query(ctx, `
		select artifact_id::text from public.task_run_starts_fill_plans
		where artifact_id >= $1::uuid order by artifact_id limit $2`,
		cmp.Or(after.ArtifactID, "00000000-0000-0000-0000-000000000000"), taskRunStartsFillBatch+1)
	if err != nil {
		return taskRunStartsBatch{}, fmt.Errorf("read the plan documents the fill recorded: %w", err)
	}
	plans, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return taskRunStartsBatch{}, fmt.Errorf("read the plan documents the fill recorded: %w", err)
	}
	var passedOver []unreadableTaskRunStarts
	passOver := func(version versions.TaskRunStartsCursor, err error) {
		passedOver = append(passedOver, unreadableTaskRunStarts{version: version, err: err})
	}
	var values []versions.TaskRunStartsValue
	cursor := after
	for n := 0; n < taskRunStartsFillBatch; n += size {
		if n > 0 && !f.fits() {
			break
		}
		var next versions.TaskRunStartsCursor
		var computed []versions.TaskRunStartsValue
		if err := f.timed(func() error {
			var err error
			next, computed, err = versions.ComputeTaskRunStarts(ctx, tx, cursor, artifactID, plans, size, passOver)
			return err
		}); err != nil {
			return taskRunStartsBatch{}, fmt.Errorf("fill task run starts after version %d of document %q: %w", cursor.Number, cursor.ArtifactID, err)
		}
		values, cursor = append(values, computed...), next
		if next.ArtifactID == "" {
			break
		}
	}
	filled, err := versions.WriteTaskRunStarts(ctx, tx, values)
	if err != nil {
		return taskRunStartsBatch{}, fmt.Errorf("store task run starts: %w", err)
	}
	recorded, err := recordUnreadableTaskRunStarts(ctx, tx, passedOver)
	if err != nil {
		return taskRunStartsBatch{}, err
	}
	return taskRunStartsBatch{cursor: cursor, filled: filled, unreadable: recorded}, nil
}

func unreadableTaskRunStartsClass(err error) string {
	return cmp.Or(pmdoc.RefusalClass(err), err.Error())
}

func recordUnreadableTaskRunStarts(ctx context.Context, tx pgx.Tx, found []unreadableTaskRunStarts) ([]unreadableTaskRunStarts, error) {
	if len(found) == 0 {
		return nil, nil
	}
	artifacts, numbers, classes := make([]string, len(found)), make([]int, len(found)), make([]string, len(found))
	for i, version := range found {
		artifacts[i], numbers[i], classes[i] = version.version.ArtifactID, version.version.Number, unreadableTaskRunStartsClass(version.err)
	}
	rows, err := tx.Query(ctx, `
		insert into public.task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
		select v.id, v.artifact_id, v.number, found.error
		from unnest($1::uuid[], $2::integer[], $3::text[]) as found (artifact_id, number, error)
		join artifact_versions v on v.artifact_id = found.artifact_id and v.number = found.number
		on conflict (version_id) do nothing
		returning artifact_id::text, number`, artifacts, numbers, classes)
	if err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
	}
	type key struct {
		artifactID string
		number     int
	}
	inserted := map[key]bool{}
	var artifactID string
	var number int
	if _, err := pgx.ForEachRow(rows, []any{&artifactID, &number}, func() error {
		inserted[key{artifactID, number}] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
	}
	var recorded []unreadableTaskRunStarts
	for _, version := range found {
		if inserted[key{version.version.ArtifactID, version.version.Number}] {
			recorded = append(recorded, version)
		}
	}
	return recorded, nil
}

func (f *taskRunStartsFiller) committed(batch taskRunStartsBatch) {
	f.fill.Batches++
	f.fill.Filled += batch.filled
	f.fill.Unreadable += len(batch.unreadable)
	for _, version := range batch.unreadable {
		if version.version.ArtifactID != f.reported {
			slog.Error("dispatch: defer task run starts for an unreadable version", "artifact", version.version.ArtifactID,
				"version", version.version.Number, "error", unreadableTaskRunStartsClass(version.err))
			f.reported = version.version.ArtifactID
		}
	}
}

func (f *taskRunStartsFiller) batch(ctx context.Context, run func(pgx.Tx) error) error {
	for {
		err := pgx.BeginFunc(ctx, f.pool, run)
		if !isDeadlock(err) {
			return err
		}
		slog.Info("dispatch: task run starts fill batch was ended by a deadlock with a version write of its document, running the batch again",
			"batches", f.fill.Batches)
	}
}
