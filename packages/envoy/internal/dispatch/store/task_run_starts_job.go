package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	taskRunStartsFillBatch    = 128
	taskRunStartsFillMargin   = 5 * time.Second
	taskRunStartsFillReadSize = 16
	taskRunStartsOwedGroup    = 128
	taskRunStartsShrinkBound  = 5 * time.Second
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
// each read all their versions first and then, in one transaction, store what they found and move
// the position task_run_starts_fill keeps, so that a call that stops loses at most the batch in
// hand and the next call goes on from the position. Until its walk has passed the last version,
// it searches every version for plan documents, recording each document it reads, and then walks
// every version, passing over a document the search did not record. From then on, and at every
// later call, it reads TaskRunStartsOwed: while that is true it fills each document that holds an
// owed version from the document's first version, reading no other document's text, so that the
// document gets the values the walk would give it; it first searches a document the search did not
// record, in the same bounded and resumable batches.
//
// A batch covers at most 128 versions, read task_run_starts_fill.read_size at a time, and stops
// reading, keeping what it read, once the time left before deadline by now is less than 5 s and
// the longest read the call has seen; a zero deadline never stops it. The caller ends ctx at
// deadline: a read cut there halves read_size, down to one version, for every later call, and a
// batch whose slowest read would still take less than 5 s at twice the size doubles it, up to 16.
// A version whose text or tasks cannot be read is recorded with the class of its error, logged
// with the first such version of its document the call meets, and not counted as owed. A batch a
// deadlock ended runs again. The call returns once TaskRunStartsOwed reads false (Ended), once its
// time is up, or once a pass over the owed documents stored nothing.
func FillTaskRunStartsBatches(ctx context.Context, pool *Pool, now func() time.Time, deadline time.Time) (TaskRunStartsFill, error) {
	f := &taskRunStartsFiller{pool: pool, now: now, deadline: deadline}
	for f.fits() {
		state, err := readTaskRunStartsFillState(ctx, pool)
		if err != nil {
			return f.fill, err
		}
		f.readSize = state.readSize
		var more bool
		switch {
		case state.swept:
			more, err = f.refill(ctx, state)
		case state.plans.ArtifactID == "" && !state.plansDone:
			more, err = f.begin(ctx)
		case !state.plansDone:
			_, _, err = f.search(ctx, state.plans, "")
			more = err == nil
		default:
			_, err = f.fillBatch(ctx, state.cursor, nil)
			more = err == nil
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
	readSize int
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
	class   string
}

type owedTaskRunStartsDocument struct {
	artifactID string
	first      int
}

type taskRunStartsBatch struct {
	cursor     versions.TaskRunStartsCursor
	filled     int64
	unreadable []unreadableTaskRunStarts
	readSize   int
}

func (f *taskRunStartsFiller) fits() bool {
	return f.deadline.IsZero() || f.deadline.Sub(f.now()) >= taskRunStartsFillMargin+f.longest
}

func (f *taskRunStartsFiller) timed(read func() error) (time.Duration, error) {
	started := f.now()
	err := read()
	took := f.now().Sub(started)
	f.longest = max(f.longest, took)
	return took, err
}

func (f *taskRunStartsFiller) grown(slowest time.Duration) int {
	if f.readSize < taskRunStartsFillReadSize && 2*slowest < taskRunStartsFillMargin {
		return min(2*f.readSize, taskRunStartsFillReadSize)
	}
	return f.readSize
}

func (f *taskRunStartsFiller) shrunk(ctx context.Context, err error) error {
	if err == nil || f.deadline.IsZero() || f.now().Before(f.deadline) {
		return err
	}
	shrinkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskRunStartsShrinkBound)
	defer cancel()
	if _, shrinkErr := f.pool.Exec(shrinkCtx, `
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

func (f *taskRunStartsFiller) begin(ctx context.Context) (bool, error) {
	owed, err := TaskRunStartsOwed(ctx, f.pool)
	if err != nil {
		return false, err
	}
	if owed {
		_, _, err := f.search(ctx, versions.TaskRunStartsCursor{}, "")
		return err == nil, err
	}
	if _, err := f.pool.Exec(ctx, `update public.task_run_starts_fill set swept = true`); err != nil {
		return false, fmt.Errorf("record that the task run starts fill owes nothing at its first start: %w", err)
	}
	f.fill.Batches++
	f.fill.Ended = true
	return false, nil
}

func (f *taskRunStartsFiller) search(ctx context.Context, position versions.TaskRunStartsCursor, artifactID string) (versions.TaskRunStartsCursor, []versions.TaskRunStartsDocument, error) {
	var next versions.TaskRunStartsCursor
	var documents []versions.TaskRunStartsDocument
	var recorded, size int
	err := f.batch(ctx, func(tx pgx.Tx) error {
		var slowest time.Duration
		var err error
		documents, next, slowest, err = f.searchPages(ctx, tx, position, artifactID)
		if err != nil {
			return err
		}
		if artifactID != "" {
			plan := len(documents) != 0 && documents[0].Plan
			documents = nil
			if plan || next.ArtifactID == "" {
				next = versions.TaskRunStartsCursor{}
				documents = []versions.TaskRunStartsDocument{{ArtifactID: artifactID, Plan: plan}}
			}
		}
		if recorded, err = recordTaskRunStartsDocuments(ctx, tx, documents); err != nil {
			return err
		}
		size = f.grown(slowest)
		var at, number any
		if next.ArtifactID != "" {
			at, number = next.ArtifactID, next.Number
		}
		if _, err := tx.Exec(ctx, `
			update public.task_run_starts_fill
			set plans_done = plans_done or $1, plans_artifact_id = $2::uuid, plans_number = $3::integer, read_size = $4`,
			artifactID == "" && at == nil, at, number, size); err != nil {
			return fmt.Errorf("store the plan search's position: %w", err)
		}
		return nil
	})
	if err != nil {
		return position, nil, err
	}
	f.readSize = size
	f.fill.Batches++
	f.fill.Plans += recorded
	return next, documents, nil
}

func (f *taskRunStartsFiller) searchPages(ctx context.Context, tx pgx.Tx, position versions.TaskRunStartsCursor, artifactID string) ([]versions.TaskRunStartsDocument, versions.TaskRunStartsCursor, time.Duration, error) {
	var documents []versions.TaskRunStartsDocument
	var slowest time.Duration
	for n := 0; n < taskRunStartsFillBatch; n += f.readSize {
		if n > 0 && !f.fits() {
			break
		}
		var found []versions.TaskRunStartsDocument
		var last versions.TaskRunStartsCursor
		took, err := f.timed(func() error {
			var err error
			found, last, err = versions.FindTaskRunPlanPage(ctx, tx, position, artifactID, f.readSize)
			return err
		})
		if err != nil {
			return nil, position, 0, err
		}
		slowest = max(slowest, took)
		for _, document := range found {
			if end := len(documents) - 1; end >= 0 && documents[end].ArtifactID == document.ArtifactID {
				documents[end].Plan = documents[end].Plan || document.Plan
			} else {
				documents = append(documents, document)
			}
		}
		position = last
		if last.ArtifactID == "" || artifactID != "" && len(documents) != 0 && documents[0].Plan {
			break
		}
	}
	return documents, position, slowest, nil
}

func recordTaskRunStartsDocuments(ctx context.Context, tx pgx.Tx, documents []versions.TaskRunStartsDocument) (int, error) {
	if len(documents) == 0 {
		return 0, nil
	}
	ids, plans := make([]string, len(documents)), make([]bool, len(documents))
	for i, document := range documents {
		ids[i], plans[i] = document.ArtifactID, document.Plan
	}
	rows, err := tx.Query(ctx, `
		insert into public.task_run_starts_fill_documents as d (artifact_id, plan)
		select * from unnest($1::uuid[], $2::boolean[])
		on conflict (artifact_id) do update set plan = true where excluded.plan and not d.plan
		returning plan`, ids, plans)
	if err != nil {
		return 0, fmt.Errorf("record the documents the plan search read: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return 0, fmt.Errorf("record the documents the plan search read: %w", err)
	}
	plansRecorded := 0
	for _, plan := range recorded {
		if plan {
			plansRecorded++
		}
	}
	return plansRecorded, nil
}

func (f *taskRunStartsFiller) refill(ctx context.Context, state taskRunStartsFillState) (bool, error) {
	owed, err := TaskRunStartsOwed(ctx, f.pool)
	if err != nil {
		return false, err
	}
	if f.fill.Ended = !owed; !owed {
		if state.cursor.ArtifactID == "" && state.plans.ArtifactID == "" {
			return false, nil
		}
		if _, err := f.pool.Exec(ctx, `
			update public.task_run_starts_fill
			set artifact_id = null, number = null, recalculated_starts = null, plans_artifact_id = null, plans_number = null`); err != nil {
			return false, fmt.Errorf("clear the task run starts fill's positions: %w", err)
		}
		return false, nil
	}
	documents, err := owedTaskRunStartsDocuments(ctx, f.pool)
	if err != nil {
		return false, err
	}
	stored := false
	for _, owing := range documents {
		if !f.fits() {
			break
		}
		document, known, err := f.searchedDocument(ctx, state, owing.artifactID)
		if err != nil {
			return false, err
		}
		if !known {
			return true, nil
		}
		after := versions.TaskRunStartsCursor{ArtifactID: owing.artifactID}
		if state.cursor.ArtifactID == owing.artifactID && state.cursor.Number < owing.first {
			after = state.cursor
		}
		for after.ArtifactID != "" {
			if !f.fits() {
				return true, nil
			}
			batch, err := f.fillBatch(ctx, after, &document)
			if err != nil {
				return false, err
			}
			stored = stored || batch.filled > 0 || len(batch.unreadable) > 0
			after = batch.cursor
		}
	}
	return stored, nil
}

func (f *taskRunStartsFiller) searchedDocument(ctx context.Context, state taskRunStartsFillState, artifactID string) (versions.TaskRunStartsDocument, bool, error) {
	document := versions.TaskRunStartsDocument{ArtifactID: artifactID}
	err := f.pool.QueryRow(ctx, `select plan from public.task_run_starts_fill_documents where artifact_id = $1::uuid`, artifactID).Scan(&document.Plan)
	if err == nil {
		return document, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return document, false, fmt.Errorf("read whether document %s holds a plan task: %w", artifactID, err)
	}
	var position versions.TaskRunStartsCursor
	if state.plans.ArtifactID == artifactID {
		position = state.plans
	}
	for f.fits() {
		next, documents, err := f.search(ctx, position, artifactID)
		if err != nil {
			return document, false, err
		}
		if next.ArtifactID == "" {
			return documents[0], true, nil
		}
		position = next
	}
	return document, false, nil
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

func (f *taskRunStartsFiller) fillBatch(ctx context.Context, after versions.TaskRunStartsCursor, document *versions.TaskRunStartsDocument) (taskRunStartsBatch, error) {
	var batch taskRunStartsBatch
	err := f.batch(ctx, func(tx pgx.Tx) error {
		artifactID, documents := "", []versions.TaskRunStartsDocument(nil)
		var err error
		if document != nil {
			artifactID, documents = document.ArtifactID, []versions.TaskRunStartsDocument{*document}
		} else if documents, err = walkedTaskRunStartsDocuments(ctx, tx, after); err != nil {
			return err
		}
		if batch, err = f.fillRows(ctx, tx, after, artifactID, documents); err != nil {
			return err
		}
		var at, number, recalculated any
		if batch.cursor.ArtifactID != "" {
			at, number = batch.cursor.ArtifactID, batch.cursor.Number
			if batch.cursor.RecalculatedStarts != nil {
				recalculated = batch.cursor.RecalculatedStarts
			}
		}
		if _, err := tx.Exec(ctx, `
			update public.task_run_starts_fill
			set artifact_id = $1::uuid, number = $2::integer, recalculated_starts = $3::jsonb,
			    swept = swept or $1::uuid is null, read_size = $4`,
			at, number, recalculated, batch.readSize); err != nil {
			return fmt.Errorf("store the task run starts fill's position: %w", err)
		}
		return nil
	})
	if err != nil {
		return taskRunStartsBatch{}, err
	}
	f.readSize = batch.readSize
	f.committed(batch)
	return batch, nil
}

func walkedTaskRunStartsDocuments(ctx context.Context, tx pgx.Tx, after versions.TaskRunStartsCursor) ([]versions.TaskRunStartsDocument, error) {
	rows, err := tx.Query(ctx, `
		select artifact_id::text, plan from public.task_run_starts_fill_documents
		where artifact_id >= $1::uuid order by artifact_id limit $2`,
		cmp.Or(after.ArtifactID, "00000000-0000-0000-0000-000000000000"), taskRunStartsFillBatch+1)
	if err != nil {
		return nil, fmt.Errorf("read the documents the plan search recorded: %w", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (versions.TaskRunStartsDocument, error) {
		var document versions.TaskRunStartsDocument
		err := row.Scan(&document.ArtifactID, &document.Plan)
		return document, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the documents the plan search recorded: %w", err)
	}
	return documents, nil
}

func (f *taskRunStartsFiller) fillRows(ctx context.Context, tx pgx.Tx, after versions.TaskRunStartsCursor, artifactID string, documents []versions.TaskRunStartsDocument) (taskRunStartsBatch, error) {
	var passedOver []unreadableTaskRunStarts
	passOver := func(version versions.TaskRunStartsCursor, class string) {
		passedOver = append(passedOver, unreadableTaskRunStarts{version: version, class: class})
	}
	var values []versions.TaskRunStartsValue
	var slowest time.Duration
	cursor := after
	for n := 0; n < taskRunStartsFillBatch; n += f.readSize {
		if n > 0 && !f.fits() {
			break
		}
		var next versions.TaskRunStartsCursor
		var computed []versions.TaskRunStartsValue
		took, err := f.timed(func() error {
			var err error
			next, computed, err = versions.ComputeTaskRunStarts(ctx, tx, cursor, artifactID, documents, f.readSize, passOver)
			return err
		})
		if err != nil {
			return taskRunStartsBatch{}, fmt.Errorf("fill task run starts after version %d of document %q: %w", cursor.Number, cursor.ArtifactID, err)
		}
		slowest = max(slowest, took)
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
	return taskRunStartsBatch{cursor: cursor, filled: filled, unreadable: recorded, readSize: f.grown(slowest)}, nil
}

func recordUnreadableTaskRunStarts(ctx context.Context, tx pgx.Tx, found []unreadableTaskRunStarts) ([]unreadableTaskRunStarts, error) {
	if len(found) == 0 {
		return nil, nil
	}
	artifacts, numbers, classes := make([]string, len(found)), make([]int, len(found)), make([]string, len(found))
	for i, version := range found {
		artifacts[i], numbers[i], classes[i] = version.version.ArtifactID, version.version.Number, version.class
	}
	rows, err := tx.Query(ctx, `
		with recorded as (
			insert into public.task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
			select v.id, v.artifact_id, v.number, found.error
			from unnest($1::uuid[], $2::integer[], $3::text[]) as found (artifact_id, number, error)
			join artifact_versions v on v.artifact_id = found.artifact_id and v.number = found.number
			on conflict (version_id) do nothing
			returning artifact_id, number, error
		)
		select artifact_id::text, number, error from recorded order by artifact_id, number`, artifacts, numbers, classes)
	if err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (unreadableTaskRunStarts, error) {
		var version unreadableTaskRunStarts
		err := row.Scan(&version.version.ArtifactID, &version.version.Number, &version.class)
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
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
				"version", version.version.Number, "error", version.class)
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
