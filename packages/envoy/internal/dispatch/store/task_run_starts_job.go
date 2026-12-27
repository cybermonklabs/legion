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
	taskRunStartsFillBatch  = 128
	taskRunStartsFillRead   = 16
	taskRunStartsFillMargin = 5 * time.Second
	taskRunStartsOwedGroup  = 128
)

const taskRunStartsFirstVersion = "00000000-0000-0000-0000-000000000000"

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
// from its row or its form row, and since no index holds a missing value it scans both tables,
// as FillReadableTaskRunStarts' read of whether any version is pending does.
func TaskRunStartsOwed(ctx context.Context, q Queryer) (bool, error) {
	var owed bool
	if err := q.QueryRow(ctx, `select exists (select 1 `+taskRunStartsOwedVersions+`)`).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether any version owes its task run starts: %w", err)
	}
	return owed, nil
}

// TaskRunStartsFill counts what one call of FillTaskRunStartsBatches did.
type TaskRunStartsFill struct {
	// Batches counts the committed batches that moved a stored position, stored a value or
	// recorded an unreadable version.
	Batches int
	// Plans counts the plan documents the search recorded.
	Plans int
	// Filled counts the versions given their task run starts.
	Filled int64
	// Unreadable counts the versions recorded as unreadable.
	Unreadable int
	// Ended is whether the call's last TaskRunStartsOwed read found no version owed.
	Ended bool
}

// FillTaskRunStartsBatches stores the task run starts that document versions owe, in batches that
// each commit their values with the position task_run_starts_fill keeps, so that a call that
// stops loses at most the batch in hand and the next call goes on from the position. Until its
// walk has passed the last version, it searches every version for plan documents a page at a time
// and then walks every version, as FillReadableTaskRunStarts does. From then on, and at every later
// call, it reads TaskRunStartsOwed: while that is true it fills each document that holds an owed
// version, from its first owed version on, and reads no other document's text.
//
// A batch covers at most 128 versions and reads them 16 at a time, and it stops reading, keeping
// what it read, once less than 5 s is left before deadline by now; a zero deadline never stops it.
// The caller ends ctx at deadline, so a read that outlasts the margin loses the batch in hand
// alone. A version whose text or tasks cannot be read is recorded in
// task_run_starts_fill_unreadable and logged once, and no later call reads it for its own sake. A
// batch a deadlock ended runs again. The call returns once TaskRunStartsOwed reads false (Ended),
// once its time is up, or once a pass over the owed documents stored nothing.
func FillTaskRunStartsBatches(ctx context.Context, pool *Pool, now func() time.Time, deadline time.Time) (TaskRunStartsFill, error) {
	f := &taskRunStartsFiller{pool: pool, now: now, deadline: deadline}
	for f.timeLeft() {
		state, err := readTaskRunStartsFillState(ctx, pool)
		if err != nil {
			return f.fill, err
		}
		var more bool
		switch {
		case state.swept:
			more, err = f.refill(ctx)
		case state.plans.ArtifactID == "" && !state.plansDone:
			more, err = f.begin(ctx)
		case !state.plansDone:
			more, err = f.searchPlans(ctx, state.plans)
		default:
			more, err = f.walk(ctx, state.cursor)
		}
		if err != nil || !more {
			return f.fill, err
		}
	}
	return f.fill, nil
}

type taskRunStartsFiller struct {
	pool     *Pool
	now      func() time.Time
	deadline time.Time
	reported string
	fill     TaskRunStartsFill
}

type taskRunStartsFillState struct {
	plans     versions.TaskRunStartsCursor
	plansDone bool
	cursor    versions.TaskRunStartsCursor
	swept     bool
}

type unreadableTaskRunStarts struct {
	version versions.TaskRunStartsCursor
	err     error
}

type owedTaskRunStartsDocument struct {
	artifactID string
	first      int
}

func (f *taskRunStartsFiller) timeLeft() bool {
	return f.deadline.IsZero() || f.deadline.Sub(f.now()) >= taskRunStartsFillMargin
}

func readTaskRunStartsFillState(ctx context.Context, q Queryer) (taskRunStartsFillState, error) {
	var state taskRunStartsFillState
	var artifactID string
	var number int
	var recalculated map[string]int
	err := q.QueryRow(ctx, `
		select coalesce(plans_artifact_id::text, ''), coalesce(plans_number, 0), plans_done,
		       coalesce(artifact_id::text, ''), coalesce(number, 0), recalculated_starts, swept
		from public.task_run_starts_fill`).Scan(&state.plans.ArtifactID, &state.plans.Number, &state.plansDone,
		&artifactID, &number, &recalculated, &state.swept)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, errors.New("task_run_starts_fill holds no row: its migration inserts the one row the task run starts fill keeps its position in")
	}
	if err != nil {
		return state, fmt.Errorf("read the task run starts fill's position: %w", err)
	}
	state.cursor = versions.ResumeTaskRunStarts(artifactID, number, recalculated)
	return state, nil
}

func (f *taskRunStartsFiller) begin(ctx context.Context) (bool, error) {
	owed, err := TaskRunStartsOwed(ctx, f.pool)
	if err != nil {
		return false, err
	}
	statement := `update public.task_run_starts_fill set plans_artifact_id = $1::uuid, plans_number = 0`
	args := []any{taskRunStartsFirstVersion}
	if !owed {
		statement, args = `update public.task_run_starts_fill set swept = true`, nil
	}
	if _, err := f.pool.Exec(ctx, statement, args...); err != nil {
		return false, fmt.Errorf("begin the task run starts fill: %w", err)
	}
	f.fill.Batches++
	f.fill.Ended = !owed
	return owed, nil
}

func (f *taskRunStartsFiller) searchPlans(ctx context.Context, after versions.TaskRunStartsCursor) (bool, error) {
	var recorded int64
	var read bool
	err := f.batch(ctx, func(tx pgx.Tx) error {
		recorded, read = 0, false
		var plans []string
		position, searched := after, false
		for n := 0; n < taskRunStartsFillBatch && !searched && f.timeLeft(); n += taskRunStartsFillRead {
			found, last, err := versions.FindTaskRunPlanPage(ctx, tx, position, taskRunStartsFillRead)
			if err != nil {
				return err
			}
			read, plans = true, append(plans, found...)
			if searched = last.ArtifactID == ""; !searched {
				position = last
			}
		}
		if !read {
			return nil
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
	if err != nil || !read {
		return false, err
	}
	f.fill.Batches++
	f.fill.Plans += int(recorded)
	return true, nil
}

func (f *taskRunStartsFiller) walk(ctx context.Context, after versions.TaskRunStartsCursor) (bool, error) {
	var filled int64
	var unreadable []unreadableTaskRunStarts
	var read bool
	err := f.batch(ctx, func(tx pgx.Tx) error {
		var cursor versions.TaskRunStartsCursor
		var err error
		cursor, filled, unreadable, read, err = f.fillRows(ctx, tx, after, "")
		if err != nil || !read {
			return err
		}
		if cursor.ArtifactID == "" {
			_, err = tx.Exec(ctx, `update public.task_run_starts_fill set swept = true`)
			return err
		}
		var recalculated any
		if starts := cursor.Recalculated(); starts != nil {
			recalculated = starts
		}
		_, err = tx.Exec(ctx, `update public.task_run_starts_fill set artifact_id = $1::uuid, number = $2, recalculated_starts = $3`,
			cursor.ArtifactID, cursor.Number, recalculated)
		return err
	})
	if err != nil || !read {
		return false, err
	}
	f.committed(filled, unreadable)
	return true, nil
}

func (f *taskRunStartsFiller) refill(ctx context.Context) (bool, error) {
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
		after := versions.TaskRunStartsCursor{ArtifactID: document.artifactID, Number: document.first - 1}
		for after.ArtifactID != "" && f.timeLeft() {
			var filled int64
			var unreadable []unreadableTaskRunStarts
			var next versions.TaskRunStartsCursor
			var read bool
			if err := f.batch(ctx, func(tx pgx.Tx) error {
				var err error
				next, filled, unreadable, read, err = f.fillRows(ctx, tx, after, document.artifactID)
				return err
			}); err != nil {
				return false, err
			}
			if !read {
				break
			}
			if filled > 0 || len(unreadable) > 0 {
				f.committed(filled, unreadable)
				stored = true
			}
			after = next
		}
	}
	return stored, nil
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

func (f *taskRunStartsFiller) fillRows(ctx context.Context, tx pgx.Tx, after versions.TaskRunStartsCursor, artifactID string) (versions.TaskRunStartsCursor, int64, []unreadableTaskRunStarts, bool, error) {
	rows, err := tx.Query(ctx, `
		select artifact_id::text from public.task_run_starts_fill_plans
		where artifact_id >= $1::uuid order by artifact_id limit $2`,
		cmp.Or(after.ArtifactID, taskRunStartsFirstVersion), taskRunStartsFillBatch+1)
	if err != nil {
		return after, 0, nil, false, fmt.Errorf("read the plan documents the search recorded: %w", err)
	}
	plans, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return after, 0, nil, false, fmt.Errorf("read the plan documents the search recorded: %w", err)
	}
	var passedOver []unreadableTaskRunStarts
	passOver := func(version versions.TaskRunStartsCursor, err error) {
		passedOver = append(passedOver, unreadableTaskRunStarts{version: version, err: err})
	}
	var filled int64
	read := false
	cursor := after
	for n := 0; n < taskRunStartsFillBatch && f.timeLeft(); n += taskRunStartsFillRead {
		next, written, err := versions.FillTaskRunStartsRows(ctx, tx, cursor, artifactID, plans, taskRunStartsFillRead, passOver)
		if err != nil {
			return after, 0, nil, false, fmt.Errorf("fill task run starts after version %d of document %q: %w", cursor.Number, cursor.ArtifactID, err)
		}
		read, filled, cursor = true, filled+written, next
		if next.ArtifactID == "" {
			break
		}
	}
	if !read {
		return after, 0, nil, false, nil
	}
	recorded, err := recordUnreadableTaskRunStarts(ctx, tx, passedOver)
	if err != nil {
		return after, 0, nil, false, err
	}
	return cursor, filled, recorded, true, nil
}

func recordUnreadableTaskRunStarts(ctx context.Context, tx pgx.Tx, found []unreadableTaskRunStarts) ([]unreadableTaskRunStarts, error) {
	if len(found) == 0 {
		return nil, nil
	}
	artifacts, numbers, errs := make([]string, len(found)), make([]int, len(found)), make([]string, len(found))
	for i, version := range found {
		artifacts[i], numbers[i], errs[i] = version.version.ArtifactID, version.version.Number, version.err.Error()
	}
	rows, err := tx.Query(ctx, `
		insert into public.task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
		select v.id, v.artifact_id, v.number, found.error
		from unnest($1::uuid[], $2::integer[], $3::text[]) as found (artifact_id, number, error)
		join artifact_versions v on v.artifact_id = found.artifact_id and v.number = found.number
		on conflict (version_id) do nothing
		returning artifact_id::text || '/' || number`, artifacts, numbers, errs)
	if err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
	}
	inserted := make(map[string]bool, len(keys))
	for _, key := range keys {
		inserted[key] = true
	}
	var recorded []unreadableTaskRunStarts
	for _, version := range found {
		if inserted[fmt.Sprintf("%s/%d", version.version.ArtifactID, version.version.Number)] {
			recorded = append(recorded, version)
		}
	}
	return recorded, nil
}

func (f *taskRunStartsFiller) committed(filled int64, unreadable []unreadableTaskRunStarts) {
	f.fill.Batches++
	f.fill.Filled += filled
	f.fill.Unreadable += len(unreadable)
	for _, version := range unreadable {
		if version.version.ArtifactID != f.reported {
			slog.Error("dispatch: defer task run starts for an unreadable version", "artifact", version.version.ArtifactID,
				"version", version.version.Number, "error", version.err)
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
