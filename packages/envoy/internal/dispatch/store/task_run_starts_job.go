package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

const (
	taskRunStartsFillBatch      = 128
	taskRunStartsFillMargin     = 5 * time.Second
	taskRunStartsFillReadSize   = 16
	taskRunStartsUnclassified   = "unclassified"
	taskRunStartsNoDeadlineIdle = 5 * time.Minute
)

const taskRunStartsOwedVersions = `
	from artifact_versions v
	left join public.artifact_version_forms f on f.version_id = v.id
	where f.task_run_starts is null
	  and (v.markdown is not null or f.text_form is not null)
	  and coalesce(f.schema_version, 0) <= $1
	  and not exists (select from public.task_run_starts_fill_unreadable u where u.version_id = v.id)`

const taskRunStartsSelectionStatement = `
		select v.id::text, v.artifact_id::text, v.number, coalesce(f.schema_version, 0),
		       exists (select from artifact_versions p
		               join public.task_run_starts_fill_unreadable u on u.version_id = p.id
		               left join public.artifact_version_forms pf on pf.version_id = p.id
		               where p.artifact_id = v.artifact_id and p.number = v.number - 1
		                 and pf.task_run_starts is null)` + taskRunStartsOwedVersions + `
		  and (v.artifact_id, v.number) > ($2::uuid, $3::integer)`

var taskRunStartsTextsStatement = `
	select t.at, ` + versions.TextOf("v") + `
	from unnest($1::uuid[], $2::integer[]) with ordinality as t (artifact_id, number, at)
	join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.number
	order by t.at`

const taskRunStartsStillBlocked = `
	select v.id::text
	from artifact_versions v
	join artifact_versions p on p.artifact_id = v.artifact_id and p.number = v.number - 1
	left join public.artifact_version_forms pf on pf.version_id = p.id
	where v.id = any($1::uuid[]) and pf.task_run_starts is null`

const taskRunStartsFormWrite = `
	insert into public.artifact_version_forms (version_id, task_run_starts)
	select v.id, t.starts::jsonb
	from (select * from unnest($1::uuid[], $2::integer[], $3::text[])
	      union all
	      select *, null from unnest($4::uuid[], $5::integer[])) as t (artifact_id, number, starts)
	join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.number
	order by t.artifact_id, t.number
	on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
	where artifact_version_forms.task_run_starts is null
	returning version_id::text, task_run_starts is null and xmax = 0`

const taskRunStartsDropHeld = `delete from public.artifact_version_forms where version_id = any($1::uuid[])`

const taskRunStartsRecordWrite = `
	insert into public.task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
	select * from unnest($1::uuid[], $2::uuid[], $3::integer[], $4::text[])
	on conflict (version_id) do nothing
	returning artifact_id::text, number, error`

var errTaskRunStartsChanged = errors.New("another writer changed a version that the batch's values depend on")

// TaskRunStartsOwed reports whether any stored document version owes its task run starts. A
// version owes them while it has a text, an empty one included, artifact_version_forms holds no
// value for it, the fill has not recorded it in task_run_starts_fill_unreadable, and its schema
// version is one this build reads; a version in a newer schema is left to a build that reads it.
// The fill has ended exactly while this reads false, and a version an earlier build writes without
// its value makes it true again until the fill has filled it. The fill selects the versions it
// reads by the same condition. The read takes no text, and since no index holds a missing value it
// scans both tables.
func TaskRunStartsOwed(ctx context.Context, q Queryer) (bool, error) {
	var owed bool
	if err := q.QueryRow(ctx, `select exists (select 1 `+taskRunStartsOwedVersions+`)`, pmdoc.SchemaVersion()).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether any version owes its task run starts: %w", err)
	}
	return owed, nil
}

// TaskRunStartsFill counts what one pass of TaskRunStartsFiller.Fill did: Batches the committed
// batches that stored a value or recorded an unreadable version, Filled the versions given their
// task run starts, Unreadable the versions recorded as unreadable, and Ended whether the pass's last
// TaskRunStartsOwed read found no version owed.
type TaskRunStartsFill struct {
	Batches    int
	Filled     int64
	Unreadable int
	Ended      bool
}

// TaskRunStartsFiller is one process's background fill of the task run starts that document
// versions owe. Its zero value is ready. It keeps three things in memory for the life of the
// process. One is where its last pass ran out of time: just before the first version that the
// batch the deadline rolled back read, or, where that batch read none, the last version its
// selections reached; the next pass starts there. Another is each version that a pass passed over:
// the deadline of the pass ended, before it committed, the run of the batch in which the pass made
// its first read, of that version, and that read did not find the version waiting for a value. A
// pass's first read comes from its first selection, with no version read or skipped before it in
// that selection; a read from a later selection is not one, as after a rerun of a batch, after a
// selection that returned no version to read, such as at the wrap past the last document, or after
// a skip of a version the process passed over or remembers waiting for a value (below). Its later
// passes skip that version and the later versions of its document while that version is owed, so
// that the other documents are filled, and read the earlier versions of that document. The last is
// each version that a read found waiting for a value: it stores no value because the version before
// it has a text and no value. Its later passes leave that version unread while the version before
// it still holds no value. Use it from one goroutine at a time.
type TaskRunStartsFiller struct {
	resume     taskRunStartsKey
	passedOver []taskRunStartsKey
	blocked    map[string]bool
}

// Fill runs one pass of the fill. It stores the task run starts of each owed version (see
// TaskRunStartsOwed) in the order of their document and number, each the value a save of that
// version stores (versions.TaskRunStartsForWrite), and never over a stored value. A version whose
// text cannot be reconstructed, or does not parse, is recorded unreadable with the class of its
// error, never its text, and keeps no value, also where its text holds no plan_task and a save
// stores an empty value: an earlier build's task-identity read ends a run at such a version only
// while it holds no value. The next version starts its runs again while the unreadable version
// holds no value. A deadline or a cancel records nothing.
//
// The pass starts where the filler's last pass ran out of time, or else at the first document. A
// pass that started past the first document goes on, once it has read the last owed version, from
// the first document up to where it started. Until it has stored or recorded a version, each read
// takes one version and its batch commits before the next read starts. After that a read takes
// twice as many versions as the read before it, up to 16, while twice the pass's longest read
// takes less than 5 s. A selection that finds versions the filler leaves unread skips them, and
// each next selection asks for twice as many more, up to 128 versions in all, until one skips
// none. A batch reads at most 128 versions and commits its values and unreadable records in one
// transaction, before a read that would leave less than 5 s and the pass's longest read before
// deadline; from then on each read takes one version and commits alone, until deadline ends the
// pass. A zero deadline never ends it. The caller ends ctx at deadline. When deadline ends, before
// it commits, the run of the batch in which the pass made its first read, and that read did not
// find its version waiting for a value, the filler passes over that version (see
// TaskRunStartsFiller). A batch's write, one statement in the order of document and number, stores
// a value row for each version that the batch gives a value, and holds, with no value, the form row
// of each unreadable version with no value after which the batch starts again the runs of a version
// with a plan task. The batch runs again when a deadlock ends it, and when its write finds that,
// before the write, another writer stored a value for a version that the write gives a value or
// holds, or deleted such a version.
//
// Once the pass has gone through the owed versions from the first document to the last, it reads
// TaskRunStartsOwed: Ended is whether that read found no version owed.
func (f *TaskRunStartsFiller) Fill(ctx context.Context, pool *Pool, now func() time.Time, deadline time.Time) (TaskRunStartsFill, error) {
	if f.blocked == nil {
		f.blocked = map[string]bool{}
	}
	from := cmp.Or(f.resume, taskRunStartsFirstKey)
	f.resume = taskRunStartsKey{}
	p := &taskRunStartsPass{filler: f, pool: pool, now: now, deadline: deadline, from: from, cursor: taskRunStartsCursor{key: from}, size: 1}
	for {
		ranOff, err := p.batch(ctx)
		if err != nil {
			return p.fill, err
		}
		if !ranOff {
			continue
		}
		if p.wrapped || from == taskRunStartsFirstKey {
			break
		}
		p.wrapped, p.cursor = true, taskRunStartsCursor{key: taskRunStartsFirstKey}
	}
	owed, err := TaskRunStartsOwed(ctx, pool)
	if err != nil {
		return p.fill, err
	}
	p.fill.Ended = !owed
	return p.fill, nil
}

// FillTaskRunStartsOfDocument stores in tx the task run starts of each owed version of the
// document artifactID, and records each such version that is unreadable, as a pass of
// TaskRunStartsFiller does, with no bound of time or of versions.
func FillTaskRunStartsOfDocument(ctx context.Context, tx pgx.Tx, artifactID string) error {
	b := newTaskRunStartsBatch()
	after := taskRunStartsKey{artifactID: artifactID}
	for {
		owed, err := selectOwedTaskRunStarts(ctx, tx, after, artifactID, taskRunStartsFillBatch)
		if err != nil {
			return err
		}
		if len(owed) != 0 {
			if _, err := b.compute(ctx, tx, owed); err != nil {
				return err
			}
		}
		if len(owed) < taskRunStartsFillBatch {
			_, _, err := b.write(ctx, tx)
			return err
		}
		after = owed[len(owed)-1].key
	}
}

type taskRunStartsKey struct {
	artifactID string
	number     int
}

func (k taskRunStartsKey) previous() taskRunStartsKey {
	return taskRunStartsKey{k.artifactID, k.number - 1}
}

func (k taskRunStartsKey) after(other taskRunStartsKey) bool {
	return k.artifactID > other.artifactID || k.artifactID == other.artifactID && k.number > other.number
}

func (k taskRunStartsKey) lastOfDocument() taskRunStartsKey {
	return taskRunStartsKey{k.artifactID, math.MaxInt32}
}

var taskRunStartsFirstKey = taskRunStartsKey{artifactID: "00000000-0000-0000-0000-000000000000"}

type owedTaskRunStarts struct {
	key             taskRunStartsKey
	id              string
	schemaVersion   int
	afterUnreadable bool
}

type taskRunStartsText struct {
	version  owedTaskRunStarts
	text     string
	readCode string
}

type unreadableTaskRunStarts struct {
	version owedTaskRunStarts
	class   string
}

type taskRunStartsValue struct {
	key    taskRunStartsKey
	starts string
}

type writtenTaskRunStartsForm struct {
	id           string
	insertedHold bool
}

type taskRunStartsBatch struct {
	computed      map[taskRunStartsKey]map[string]int
	restarted     map[taskRunStartsKey]bool
	values        []taskRunStartsValue
	holds         []taskRunStartsKey
	unreadable    []unreadableTaskRunStarts
	first         *taskRunStartsKey
	firstOfPass   *taskRunStartsKey
	firstOfPassAt time.Time
	read          int
	reads         int
}

type taskRunStartsCursor struct {
	key  taskRunStartsKey
	skip int
}

type taskRunStartsPass struct {
	filler     *TaskRunStartsFiller
	pool       *Pool
	now        func() time.Time
	deadline   time.Time
	from       taskRunStartsKey
	wrapped    bool
	cursor     taskRunStartsCursor
	size       int
	longest    time.Duration
	selections int
	reported   string
	fill       TaskRunStartsFill
}

func newTaskRunStartsBatch() *taskRunStartsBatch {
	return &taskRunStartsBatch{computed: map[taskRunStartsKey]map[string]int{}, restarted: map[taskRunStartsKey]bool{}}
}

func (p *taskRunStartsPass) readsAlone() bool {
	return p.fill.Filled == 0 && p.fill.Unreadable == 0 ||
		!p.deadline.IsZero() && p.deadline.Sub(p.now()) < p.longest+taskRunStartsFillMargin
}

func (p *taskRunStartsPass) grow(read int) {
	if 2*p.longest < taskRunStartsFillMargin {
		p.size = min(2*read, taskRunStartsFillReadSize)
	}
}

func (p *taskRunStartsPass) idleLimit() time.Duration {
	if p.deadline.IsZero() {
		return taskRunStartsNoDeadlineIdle
	}
	return max(0, p.deadline.Sub(p.now()))
}

func (p *taskRunStartsPass) batch(ctx context.Context) (bool, error) {
	start := p.cursor
	for {
		b := newTaskRunStartsBatch()
		p.cursor = start
		var ranOff bool
		var filled int64
		var recorded []unreadableTaskRunStarts
		err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
			if err := AllowIdle(ctx, tx, p.idleLimit()); err != nil {
				return err
			}
			var err error
			if ranOff, err = p.readBatch(ctx, tx, b); err != nil {
				return err
			}
			filled, recorded, err = b.write(ctx, tx)
			return err
		})
		switch {
		case isDeadlock(err):
			slog.Info("dispatch: task run starts fill batch was ended by a deadlock with a version write of its document, running the batch again",
				"batches", p.fill.Batches)
			continue
		case errors.Is(err, errTaskRunStartsChanged):
			slog.Info("dispatch: another writer changed a version that a task run starts fill batch's values depend on, running the batch again",
				"batches", p.fill.Batches)
			continue
		case err != nil:
			p.stopped(ctx, b)
			return false, err
		}
		p.committed(filled, recorded)
		return ranOff, nil
	}
}

func isDeadlock(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.DeadlockDetected)
}

func (p *taskRunStartsPass) readBatch(ctx context.Context, tx pgx.Tx, b *taskRunStartsBatch) (bool, error) {
	for b.read < taskRunStartsFillBatch {
		size := p.size
		if p.readsAlone() {
			if b.reads > 0 {
				return false, nil
			}
			size = 1
		}
		size = min(size, taskRunStartsFillBatch-b.read)
		limit := min(size+p.cursor.skip, taskRunStartsFillBatch)
		started := p.now()
		p.selections++
		selected, err := selectOwedTaskRunStarts(ctx, tx, p.cursor.key, "", limit)
		if err != nil {
			return false, err
		}
		last := len(selected) < limit
		if p.wrapped {
			if past := slices.IndexFunc(selected, func(version owedTaskRunStarts) bool { return version.key.after(p.from) }); past >= 0 {
				selected, last = selected[:past], true
			}
		}
		var passedOver *taskRunStartsKey
		if over := p.filler.passedOverAt(selected); over >= 0 {
			passedOver = &selected[over].key
			selected, last = selected[:over], false
		}
		if len(selected) == 0 {
			if passedOver == nil {
				return true, nil
			}
			p.cursor = taskRunStartsCursor{key: passedOver.lastOfDocument()}
			continue
		}
		stillBlocked, err := readStillBlockedTaskRunStarts(ctx, tx, p.filler.remembered(selected))
		if err != nil {
			return false, err
		}
		owed, used := p.choose(b, selected, size, stillBlocked)
		if len(owed) != 0 {
			if err := p.readOwed(ctx, tx, b, owed, size, started, p.selections == 1 && owed[0].key == selected[0].key); err != nil {
				return false, err
			}
		}
		if used == len(selected) && passedOver != nil {
			p.cursor = taskRunStartsCursor{key: passedOver.lastOfDocument()}
		} else if used == len(selected) && last {
			return true, nil
		}
	}
	return false, nil
}

func (p *taskRunStartsPass) readOwed(ctx context.Context, tx pgx.Tx, b *taskRunStartsBatch, owed []owedTaskRunStarts, size int, started time.Time, first bool) error {
	if b.first == nil {
		b.first = &owed[0].key
	}
	if first {
		b.firstOfPass, b.firstOfPassAt = &owed[0].key, p.now()
	}
	blocked, err := b.compute(ctx, tx, owed)
	for _, id := range blocked {
		p.filler.blocked[id] = true
	}
	if b.firstOfPass != nil && slices.Contains(blocked, owed[0].id) {
		b.firstOfPass = nil
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.reads++
	b.read += len(owed)
	p.longest = max(p.longest, p.now().Sub(started))
	p.grow(size)
	return nil
}

func (f *TaskRunStartsFiller) passedOverAt(selected []owedTaskRunStarts) int {
	for i, version := range selected {
		for j := 0; j < len(f.passedOver); {
			over := f.passedOver[j]
			switch {
			case over == version.key:
				return i
			case over.artifactID == version.key.artifactID && over.number < version.key.number:
				f.passedOver = slices.Delete(f.passedOver, j, j+1)
			default:
				j++
			}
		}
	}
	return -1
}

func (f *TaskRunStartsFiller) remembered(selected []owedTaskRunStarts) []string {
	var ids []string
	for _, version := range selected {
		if f.blocked[version.id] && !version.afterUnreadable {
			ids = append(ids, version.id)
		}
	}
	return ids
}

func readStillBlockedTaskRunStarts(ctx context.Context, tx pgx.Tx, ids []string) (map[string]bool, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, taskRunStartsStillBlocked, ids)
	if err != nil {
		return nil, fmt.Errorf("read which versions still follow a version with a text and no task run starts: %w", err)
	}
	blocked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which versions still follow a version with a text and no task run starts: %w", err)
	}
	stillBlocked := make(map[string]bool, len(blocked))
	for _, id := range blocked {
		stillBlocked[id] = true
	}
	return stillBlocked, nil
}

func (p *taskRunStartsPass) choose(b *taskRunStartsBatch, selected []owedTaskRunStarts, size int, stillBlocked map[string]bool) ([]owedTaskRunStarts, int) {
	taken := map[taskRunStartsKey]bool{}
	var owed []owedTaskRunStarts
	used := len(selected)
	for i, version := range selected {
		previous := version.key.previous()
		if stillBlocked[version.id] && !taken[previous] && !b.gives(previous) {
			continue
		}
		delete(p.filler.blocked, version.id)
		owed = append(owed, version)
		taken[version.key] = true
		if len(owed) == size {
			used = i + 1
			break
		}
	}
	p.cursor.key = selected[used-1].key
	if used > len(owed) {
		p.cursor.skip = min(max(2*p.cursor.skip, 1), taskRunStartsFillBatch)
	} else {
		p.cursor.skip = 0
	}
	return owed, used
}

func (p *taskRunStartsPass) stopped(ctx context.Context, b *taskRunStartsBatch) {
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return
	}
	p.filler.resume = p.cursor.key
	if b.first != nil {
		p.filler.resume = b.first.previous()
	}
	if b.firstOfPass == nil {
		return
	}
	slog.Warn("dispatch: a task run starts pass ended before the batch of its first read, of one version alone, committed; the fill passes over that version and the later versions of its document while that version is owed",
		"artifact", b.firstOfPass.artifactID, "version", b.firstOfPass.number, "took", p.now().Sub(b.firstOfPassAt))
	p.filler.passedOver = append(p.filler.passedOver, *b.firstOfPass)
}

func (p *taskRunStartsPass) committed(filled int64, recorded []unreadableTaskRunStarts) {
	if filled > 0 || len(recorded) > 0 {
		p.fill.Batches++
	}
	p.fill.Filled += filled
	p.fill.Unreadable += len(recorded)
	for _, version := range recorded {
		if version.version.key.artifactID != p.reported {
			slog.Error("dispatch: record a version whose task run starts cannot be read", "artifact", version.version.key.artifactID,
				"version", version.version.key.number, "error", version.class)
			p.reported = version.version.key.artifactID
		}
	}
}

func selectOwedTaskRunStarts(ctx context.Context, q Queryer, after taskRunStartsKey, artifactID string, limit int) ([]owedTaskRunStarts, error) {
	statement := taskRunStartsSelectionStatement
	args := []any{pmdoc.SchemaVersion(), after.artifactID, after.number, limit}
	if artifactID != "" {
		statement += `
		  and v.artifact_id = $5::uuid`
		args = append(args, artifactID)
	}
	rows, err := q.Query(ctx, statement+`
		order by v.artifact_id, v.number
		limit $4`, args...)
	if err != nil {
		return nil, fmt.Errorf("select the versions that owe task run starts after version %d of document %s: %w", after.number, after.artifactID, err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedTaskRunStarts, error) {
		var version owedTaskRunStarts
		err := row.Scan(&version.id, &version.key.artifactID, &version.key.number, &version.schemaVersion, &version.afterUnreadable)
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("select the versions that owe task run starts after version %d of document %s: %w", after.number, after.artifactID, err)
	}
	return owed, nil
}

func readTaskRunStartsTextsOf(ctx context.Context, tx pgx.Tx, owed []owedTaskRunStarts) ([]taskRunStartsText, error) {
	var texts []taskRunStartsText
	err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		artifacts, numbers := taskRunStartsKeyColumns(owed, func(version owedTaskRunStarts) taskRunStartsKey { return version.key })
		rows, err := savepoint.Query(ctx, taskRunStartsTextsStatement, artifacts, numbers)
		if err != nil {
			return err
		}
		texts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRunStartsText, error) {
			var at int
			var text taskRunStartsText
			err := row.Scan(&at, &text.text)
			text.version = owed[at-1]
			return text, err
		})
		return err
	})
	state := ReadSQLState(err)
	if !state.Is(pgerrcode.DataCorrupted, pgerrcode.CharacterNotInRepertoire) {
		return texts, err
	}
	if len(owed) == 1 {
		return []taskRunStartsText{{version: owed[0], readCode: state.PgError().Code}}, nil
	}
	texts = texts[:0]
	for i := range owed {
		alone, err := readTaskRunStartsTextsOf(ctx, tx, owed[i:i+1])
		if err != nil {
			return nil, err
		}
		texts = append(texts, alone...)
	}
	return texts, nil
}

func taskRunStartsKeyColumns[T any](rows []T, key func(T) taskRunStartsKey) ([]string, []int) {
	artifacts, numbers := make([]string, len(rows)), make([]int, len(rows))
	for i, row := range rows {
		k := key(row)
		artifacts[i], numbers[i] = k.artifactID, k.number
	}
	return artifacts, numbers
}

func (b *taskRunStartsBatch) compute(ctx context.Context, tx pgx.Tx, owed []owedTaskRunStarts) ([]string, error) {
	texts, err := readTaskRunStartsTextsOf(ctx, tx, owed)
	if err != nil {
		return nil, fmt.Errorf("read the text of %d versions from version %d of document %s: %w", len(owed), owed[0].key.number, owed[0].key.artifactID, err)
	}
	var blocked []string
	for _, text := range texts {
		waits, err := b.computeOne(ctx, tx, text)
		if err != nil {
			return blocked, fmt.Errorf("compute the task run starts of version %d of document %s: %w", text.version.key.number, text.version.key.artifactID, err)
		}
		if waits {
			blocked = append(blocked, text.version.id)
		}
	}
	return blocked, nil
}

func (b *taskRunStartsBatch) computeOne(ctx context.Context, tx pgx.Tx, read taskRunStartsText) (bool, error) {
	version := read.version
	if read.readCode != "" {
		b.recordUnreadable(version, read.readCode)
		return false, nil
	}
	stored := versions.Stored{Number: version.key.number, Text: read.text, SchemaVersion: version.schemaVersion}
	if err := stored.Admit(); err != nil {
		b.computed[version.key] = nil
		return false, nil
	}
	if !strings.Contains(read.text, versions.PlanTaskBlockType) {
		if _, err := pmdoc.VersionSource(read.text); err != nil {
			b.recordUnreadable(version, taskRunStartsParseClass(err))
			return false, nil
		}
	}
	previous := version.key.previous()
	pending, restarts := b.pending(version, previous)
	var starts map[string]int
	ids, err := versions.StoredPlanTaskIDs(read.text)
	if err == nil {
		starts, err = versions.TaskRunStartsForWrite(ctx, taskRunStartsReads{tx}, version.key.artifactID, version.key.number, ids, pending)
	}
	if _, fromDatabase := errors.AsType[taskRunStartsReadError](err); fromDatabase || err != nil && ctx.Err() != nil {
		return false, err
	}
	if err != nil {
		b.recordUnreadable(version, taskRunStartsParseClass(err))
		return false, nil
	}
	b.computed[version.key] = starts
	if starts == nil {
		return true, nil
	}
	if restarts && len(starts) != 0 {
		b.holds = append(b.holds, previous)
	}
	encoded, err := json.Marshal(starts)
	if err != nil {
		return false, err
	}
	b.values = append(b.values, taskRunStartsValue{key: version.key, starts: string(encoded)})
	return false, nil
}

func (b *taskRunStartsBatch) pending(version owedTaskRunStarts, previous taskRunStartsKey) (*map[string]int, bool) {
	if b.restarted[previous] || version.afterUnreadable {
		return &map[string]int{}, true
	}
	if starts, inBatch := b.computed[previous]; inBatch {
		return &starts, false
	}
	return nil, false
}

func (b *taskRunStartsBatch) gives(key taskRunStartsKey) bool {
	return b.restarted[key] || b.computed[key] != nil
}

func taskRunStartsParseClass(err error) string {
	return cmp.Or(pmdoc.RefusalClass(err), taskRunStartsUnclassified)
}

func (b *taskRunStartsBatch) recordUnreadable(version owedTaskRunStarts, class string) {
	b.restarted[version.key] = true
	b.unreadable = append(b.unreadable, unreadableTaskRunStarts{version: version, class: class})
}

func (b *taskRunStartsBatch) write(ctx context.Context, tx pgx.Tx) (int64, []unreadableTaskRunStarts, error) {
	filled, err := writeTaskRunStartsForms(ctx, tx, b.values, b.holds)
	if err != nil {
		return 0, nil, err
	}
	recorded, err := recordUnreadableTaskRunStarts(ctx, tx, b.unreadable)
	return filled, recorded, err
}

func writeTaskRunStartsForms(ctx context.Context, tx pgx.Tx, values []taskRunStartsValue, holds []taskRunStartsKey) (int64, error) {
	if len(values) == 0 {
		return 0, nil
	}
	artifacts, numbers := taskRunStartsKeyColumns(values, func(value taskRunStartsValue) taskRunStartsKey { return value.key })
	starts := make([]string, len(values))
	for i, value := range values {
		starts[i] = value.starts
	}
	heldArtifacts, heldNumbers := taskRunStartsKeyColumns(holds, func(key taskRunStartsKey) taskRunStartsKey { return key })
	rows, err := tx.Query(ctx, taskRunStartsFormWrite, artifacts, numbers, starts, heldArtifacts, heldNumbers)
	if err != nil {
		return 0, fmt.Errorf("store task run starts: %w", err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writtenTaskRunStartsForm, error) {
		var form writtenTaskRunStartsForm
		err := row.Scan(&form.id, &form.insertedHold)
		return form, err
	})
	if err != nil {
		return 0, fmt.Errorf("store task run starts: %w", err)
	}
	if len(written) < len(values)+len(holds) {
		return 0, errTaskRunStartsChanged
	}
	var inserted []string
	for _, form := range written {
		if form.insertedHold {
			inserted = append(inserted, form.id)
		}
	}
	if len(inserted) != 0 {
		if _, err := tx.Exec(ctx, taskRunStartsDropHeld, inserted); err != nil {
			return 0, fmt.Errorf("delete the empty form rows the batch held: %w", err)
		}
	}
	return int64(len(values)), nil
}

func recordUnreadableTaskRunStarts(ctx context.Context, tx pgx.Tx, found []unreadableTaskRunStarts) ([]unreadableTaskRunStarts, error) {
	if len(found) == 0 {
		return nil, nil
	}
	ids, artifacts, numbers, classes := make([]string, len(found)), make([]string, len(found)), make([]int, len(found)), make([]string, len(found))
	for i, version := range found {
		ids[i], artifacts[i], numbers[i], classes[i] = version.version.id, version.version.key.artifactID, version.version.key.number, version.class
	}
	rows, err := tx.Query(ctx, taskRunStartsRecordWrite, ids, artifacts, numbers, classes)
	if err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (unreadableTaskRunStarts, error) {
		var version unreadableTaskRunStarts
		err := row.Scan(&version.version.key.artifactID, &version.version.key.number, &version.class)
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("record the versions whose task run starts cannot be read: %w", err)
	}
	return recorded, nil
}

type taskRunStartsReads struct{ tx pgx.Tx }

func (r taskRunStartsReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := r.tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, taskRunStartsReadError{err}
	}
	return rows, nil
}

func (r taskRunStartsReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return taskRunStartsRead{r.tx.QueryRow(ctx, sql, args...)}
}

type taskRunStartsRead struct{ row pgx.Row }

func (r taskRunStartsRead) Scan(dest ...any) error {
	if err := r.row.Scan(dest...); err != nil {
		return taskRunStartsReadError{err}
	}
	return nil
}

type taskRunStartsReadError struct{ err error }

func (e taskRunStartsReadError) Error() string { return e.err.Error() }

func (e taskRunStartsReadError) Unwrap() error { return e.err }
