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
// it searches every version for plan documents, recording each document it reads with the number
// of the last version it read, and then walks every version, passing over a document the search
// did not record. From then on, and at every later call, it reads TaskRunStartsOwed: while that is
// true it fills each document that holds an owed version from the document's first version,
// reading no other document's text, so that the document gets the values the walk would give it.
// It takes first the document its stored position names, while that document owes a version at
// or above the position, and then the others in the order of their IDs, so that no document's
// position is replaced before that document is done. Before it fills a document it searches the
// document for a plan task where no search recorded it, and where a search recorded it with none
// but the document has versions after the last one that search read, it searches those versions.
// Such a search of one document goes in the same bounded batches as the walk and records the
// document, with the last version it read, after every batch, so that the next call goes on from
// that version; it never moves the stored position of the search before the walk.
//
// A batch covers at most 128 versions, read task_run_starts_fill.read_size at a time, and stops
// reading, keeping what it read, once the time left before deadline by now is less than 5 s and
// the longest read the call has seen; at a read_size of one it stops after its one read, so the
// fill moves whenever one version fits in the time alone. A zero deadline never stops it. The
// caller ends ctx at deadline: a read cut there halves read_size, down to one version, for every
// later call, and a batch whose slowest read would still take less than 5 s at twice the size
// doubles it, up to 16. A version whose text or tasks cannot be read is recorded with the class of
// its error, logged with the first such version of its document the call meets, and not counted as
// owed. A batch a deadlock ended runs again. The call returns once TaskRunStartsOwed reads false
// (Ended), once its time is up, or once a pass over the owed documents stored nothing.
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
	last       int
	latest     int
	recorded   bool
	plan       bool
	searched   int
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

func (f *taskRunStartsFiller) readsOn(n int) bool {
	return n == 0 || f.readSize > 1 && f.fits()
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
			document := versions.TaskRunStartsDocument{ArtifactID: artifactID, Searched: position.Number}
			if len(documents) != 0 {
				document.Plan, document.Searched = documents[0].Plan, documents[0].Searched
			}
			if document.Plan {
				next = versions.TaskRunStartsCursor{}
			}
			documents = []versions.TaskRunStartsDocument{document}
		}
		if recorded, err = recordTaskRunStartsDocuments(ctx, tx, documents); err != nil {
			return err
		}
		size = f.grown(slowest)
		if artifactID != "" {
			_, err = tx.Exec(ctx, `update public.task_run_starts_fill set read_size = $1`, size)
			return err
		}
		var at, number any
		if next.ArtifactID != "" {
			at, number = next.ArtifactID, next.Number
		}
		if _, err := tx.Exec(ctx, `
			update public.task_run_starts_fill
			set plans_done = $1::uuid is null, plans_artifact_id = $1::uuid, plans_number = $2::integer, read_size = $3`,
			at, number, size); err != nil {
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
	for n := 0; n < taskRunStartsFillBatch && f.readsOn(n); n += f.readSize {
		var last versions.TaskRunStartsCursor
		took, err := f.timed(func() error {
			var err error
			documents, last, err = versions.FindTaskRunPlanPage(ctx, tx, documents, position, artifactID, f.readSize)
			return err
		})
		if err != nil {
			return nil, position, 0, err
		}
		slowest = max(slowest, took)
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
	ids, plans, searched := make([]string, len(documents)), make([]bool, len(documents)), make([]int, len(documents))
	for i, document := range documents {
		ids[i], plans[i], searched[i] = document.ArtifactID, document.Plan, document.Searched
	}
	rows, err := tx.Query(ctx, `
		insert into public.task_run_starts_fill_documents as d (artifact_id, plan, searched)
		select * from unnest($1::uuid[], $2::boolean[], $3::integer[])
		on conflict (artifact_id) do update set plan = excluded.plan, searched = greatest(d.searched, excluded.searched)
		where not d.plan
		returning plan`, ids, plans, searched)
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
		if state.cursor.ArtifactID == "" {
			return false, nil
		}
		if _, err := f.pool.Exec(ctx, `
			update public.task_run_starts_fill set artifact_id = null, number = null, recalculated_starts = null`); err != nil {
			return false, fmt.Errorf("clear the task run starts fill's position: %w", err)
		}
		return false, nil
	}
	documents, err := f.refillOrder(ctx, state)
	if err != nil {
		return false, err
	}
	stored := false
	for _, owing := range documents {
		if !f.fits() {
			break
		}
		document, known, err := f.membership(ctx, owing)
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

func (f *taskRunStartsFiller) refillOrder(ctx context.Context, state taskRunStartsFillState) ([]owedTaskRunStartsDocument, error) {
	var documents []owedTaskRunStartsDocument
	if state.cursor.ArtifactID != "" {
		resumed, err := owedTaskRunStartsDocuments(ctx, f.pool, state.cursor.ArtifactID)
		if err != nil {
			return nil, err
		}
		if len(resumed) != 0 && resumed[0].last >= state.cursor.Number {
			documents = resumed
		}
	}
	others, err := owedTaskRunStartsDocuments(ctx, f.pool, "")
	if err != nil {
		return nil, err
	}
	for _, owing := range others {
		if len(documents) == 0 || owing.artifactID != documents[0].artifactID {
			documents = append(documents, owing)
		}
	}
	return documents, nil
}

func (f *taskRunStartsFiller) membership(ctx context.Context, owing owedTaskRunStartsDocument) (versions.TaskRunStartsDocument, bool, error) {
	document := versions.TaskRunStartsDocument{ArtifactID: owing.artifactID, Plan: owing.plan, Searched: owing.searched}
	if owing.recorded && (owing.plan || owing.latest <= owing.searched) {
		return document, true, nil
	}
	position := versions.TaskRunStartsCursor{ArtifactID: owing.artifactID, Number: owing.searched}
	for f.fits() {
		next, documents, err := f.search(ctx, position, owing.artifactID)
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

func owedTaskRunStartsDocuments(ctx context.Context, q Queryer, artifactID string) ([]owedTaskRunStartsDocument, error) {
	only, args := "", []any{taskRunStartsOwedGroup}
	if artifactID != "" {
		only, args = ` and v.artifact_id = $2::uuid`, append(args, artifactID)
	}
	rows, err := q.Query(ctx, `
		select o.artifact_id::text, o.first_owed, o.last_owed,
		       (select max(l.number) from artifact_versions l where l.artifact_id = o.artifact_id),
		       d.plan is not null, coalesce(d.plan, false), coalesce(d.searched, 0)
		from (select v.artifact_id, min(v.number) as first_owed, max(v.number) as last_owed `+taskRunStartsOwedVersions+only+`
		      group by v.artifact_id order by v.artifact_id limit $1) o
		left join public.task_run_starts_fill_documents d on d.artifact_id = o.artifact_id
		order by o.artifact_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list the documents that owe task run starts: %w", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedTaskRunStartsDocument, error) {
		var document owedTaskRunStartsDocument
		err := row.Scan(&document.artifactID, &document.first, &document.last, &document.latest,
			&document.recorded, &document.plan, &document.searched)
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
		select d.artifact_id::text, d.plan from public.task_run_starts_fill_documents d
		where d.artifact_id >= $1::uuid order by d.artifact_id limit $2`,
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
	for n := 0; n < taskRunStartsFillBatch && f.readsOn(n); n += f.readSize {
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
