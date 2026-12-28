package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	taskRunStartsFillBatch    = 128
	taskRunStartsFillMargin   = 5 * time.Second
	taskRunStartsFillReadSize = 16
	taskRunStartsUnclassified = "unclassified"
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
		  and (v.artifact_id, v.number) > ($2::uuid, $3::integer)
		  and v.artifact_id <> all($4::uuid[])`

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

const taskRunStartsLockRecords = `
	select u.version_id::text
	from unnest($1::uuid[], $2::integer[]) as t (artifact_id, number)
	join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.number
	join public.task_run_starts_fill_unreadable u on u.version_id = v.id
	order by t.artifact_id, t.number
	for share of u`

const taskRunStartsFormWrite = `
	insert into public.artifact_version_forms (version_id, task_run_starts)
	select v.id, t.starts::jsonb
	from unnest($1::uuid[], $2::integer[], $3::text[]) as t (artifact_id, number, starts)
	join artifact_versions v on v.artifact_id = t.artifact_id and v.number = t.number
	order by t.artifact_id, t.number
	on conflict (version_id) do update set task_run_starts = excluded.task_run_starts
	where artifact_version_forms.task_run_starts is null
	returning version_id::text, task_run_starts is not null, xmax = 0`

const taskRunStartsDropHeld = `delete from public.artifact_version_forms where version_id = any($1::uuid[])`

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
// versions owe. Its zero value is ready. It keeps two things in memory for the life of the
// process. One is each document whose owed version a pass ended in during the pass's first read,
// which takes that version alone and stores it before the next read, when that read began within
// 5 s of the pass's start; its later passes leave that document out, so that the other documents
// are filled, and the version stays owed. The other is each version that it read and that stores
// no value because the version before it has a text and no value; its later passes leave that
// version unread while the version before it still holds no value. Use it from one goroutine at a
// time.
type TaskRunStartsFiller struct {
	passedOver []string
	blocked    map[string]bool
}

// Fill runs one pass of the fill. It stores the task run starts of each owed version (see
// TaskRunStartsOwed) in the order of their document and number, each the value a save of that
// version stores (versions.TaskRunStartsForWrite), and never over a stored value. A version whose
// text cannot be reconstructed, or whose tasks cannot be parsed, is recorded unreadable with the
// class of its error, never its text; the next version starts its runs again while the unreadable
// version holds no value. A deadline or a cancel records nothing.
//
// The pass keeps its position in memory only. Its first read takes one version and its batch
// commits before the second read starts. After that a read takes twice as many versions as the
// last, up to 16, while twice the pass's longest read takes less than 5 s. A selection that finds
// versions the filler leaves unread skips them, and each next selection asks for twice as many
// more, up to 128 versions in all, until one skips none. A batch reads at most 128 versions and
// commits its values and unreadable records in one transaction, before a read that would leave
// less than 5 s and the pass's longest read before deadline; from then on each read takes one
// version and commits alone, until deadline ends the pass. A zero deadline never ends it. The
// caller ends ctx at deadline. A batch a deadlock ended runs again, and so does a batch in which,
// before it committed, another writer gave a value to a version of the batch or to a version after
// which the batch started a version's runs again, deleted the unreadable record of such a version,
// or deleted a version of the batch.
//
// The pass ends once it has read the last owed version, and then reads TaskRunStartsOwed: Ended
// is whether that read found no version owed.
func (f *TaskRunStartsFiller) Fill(ctx context.Context, pool *Pool, now func() time.Time, deadline time.Time) (TaskRunStartsFill, error) {
	if f.blocked == nil {
		f.blocked = map[string]bool{}
	}
	p := &taskRunStartsPass{filler: f, pool: pool, now: now, begun: now(), deadline: deadline, size: 1, key: taskRunStartsFirstKey}
	for {
		ranOff, err := p.batch(ctx)
		if err != nil {
			p.endedAlone(ctx)
			return p.fill, err
		}
		if ranOff {
			break
		}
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
		owed, err := selectOwedTaskRunStarts(ctx, tx, after, nil, artifactID, taskRunStartsFillBatch)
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

type taskRunStartsForm struct {
	key    taskRunStartsKey
	starts *string
}

type writtenTaskRunStartsForm struct {
	id       string
	valued   bool
	inserted bool
}

type taskRunStartsBatch struct {
	computed   map[taskRunStartsKey]map[string]int
	restarted  map[taskRunStartsKey]bool
	forms      []taskRunStartsForm
	records    []taskRunStartsKey
	unreadable []unreadableTaskRunStarts
	read       int
	reads      int
}

type taskRunStartsPass struct {
	filler   *TaskRunStartsFiller
	pool     *Pool
	now      func() time.Time
	begun    time.Time
	deadline time.Time
	key      taskRunStartsKey
	size     int
	skip     int
	longest  time.Duration
	started  bool
	alone    *owedTaskRunStarts
	aloneAt  time.Time
	reported string
	fill     TaskRunStartsFill
}

func newTaskRunStartsBatch() *taskRunStartsBatch {
	return &taskRunStartsBatch{computed: map[taskRunStartsKey]map[string]int{}, restarted: map[taskRunStartsKey]bool{}}
}

func (p *taskRunStartsPass) fits() bool {
	return p.deadline.IsZero() || p.deadline.Sub(p.now()) >= p.longest+taskRunStartsFillMargin
}

func (p *taskRunStartsPass) readSize() int {
	if !p.started || !p.fits() {
		return 1
	}
	return p.size
}

func (p *taskRunStartsPass) grow() {
	if 2*p.longest < taskRunStartsFillMargin {
		p.size = min(2*p.size, taskRunStartsFillReadSize)
	}
}

func (p *taskRunStartsPass) batch(ctx context.Context) (bool, error) {
	start := p.key
	for {
		b := newTaskRunStartsBatch()
		var ranOff bool
		var filled int64
		var recorded []unreadableTaskRunStarts
		err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
			p.key = start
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
			return false, err
		}
		p.committed(filled, recorded)
		return ranOff, nil
	}
}

func (p *taskRunStartsPass) readBatch(ctx context.Context, tx pgx.Tx, b *taskRunStartsBatch) (bool, error) {
	for b.read < taskRunStartsFillBatch {
		if b.reads > 0 && (!p.started || !p.fits()) {
			return false, nil
		}
		size := min(p.readSize(), taskRunStartsFillBatch-b.read)
		limit := min(size+p.skip, taskRunStartsFillBatch)
		started := p.now()
		selected, err := selectOwedTaskRunStarts(ctx, tx, p.key, p.filler.passedOver, "", limit)
		if err != nil {
			return false, err
		}
		if len(selected) == 0 {
			return true, nil
		}
		owed, used, err := p.filler.unblocked(ctx, tx, b, selected, size)
		if err != nil {
			return false, err
		}
		p.key = selected[used-1].key
		if used > len(owed) {
			p.skip = min(max(2*p.skip, 1), taskRunStartsFillBatch)
		} else {
			p.skip = 0
		}
		if len(owed) != 0 {
			if err := p.readOwed(ctx, tx, b, owed, started); err != nil {
				return false, err
			}
		}
		if used == len(selected) && len(selected) < limit {
			return true, nil
		}
	}
	return false, nil
}

func (p *taskRunStartsPass) readOwed(ctx context.Context, tx pgx.Tx, b *taskRunStartsBatch, owed []owedTaskRunStarts, started time.Time) error {
	if !p.started {
		p.alone, p.aloneAt = &owed[0], p.now()
	}
	blocked, err := b.compute(ctx, tx, owed)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.alone = nil
	for _, id := range blocked {
		p.filler.blocked[id] = true
	}
	b.reads++
	b.read += len(owed)
	p.longest = max(p.longest, p.now().Sub(started))
	p.grow()
	return nil
}

func (f *TaskRunStartsFiller) unblocked(ctx context.Context, tx pgx.Tx, b *taskRunStartsBatch, selected []owedTaskRunStarts, size int) ([]owedTaskRunStarts, int, error) {
	var remembered []string
	for _, version := range selected {
		if f.blocked[version.id] && !version.afterUnreadable {
			remembered = append(remembered, version.id)
		}
	}
	stillBlocked := map[string]bool{}
	if len(remembered) != 0 {
		rows, err := tx.Query(ctx, taskRunStartsStillBlocked, remembered)
		if err != nil {
			return nil, 0, fmt.Errorf("read which versions still follow a version with a text and no task run starts: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, 0, fmt.Errorf("read which versions still follow a version with a text and no task run starts: %w", err)
		}
		for _, id := range ids {
			stillBlocked[id] = true
		}
	}
	taken := map[taskRunStartsKey]bool{}
	var owed []owedTaskRunStarts
	for i, version := range selected {
		previous := taskRunStartsKey{version.key.artifactID, version.key.number - 1}
		if stillBlocked[version.id] && !taken[previous] && !b.gives(previous) {
			continue
		}
		delete(f.blocked, version.id)
		owed = append(owed, version)
		taken[version.key] = true
		if len(owed) == size {
			return owed, i + 1, nil
		}
	}
	return owed, len(selected), nil
}

func (p *taskRunStartsPass) endedAlone(ctx context.Context) {
	if p.alone == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || p.aloneAt.Sub(p.begun) > taskRunStartsFillMargin {
		return
	}
	slog.Warn("dispatch: a task run starts pass ended while it read one version alone; the fill passes over its document for the rest of this process",
		"artifact", p.alone.key.artifactID, "version", p.alone.key.number, "took", p.now().Sub(p.aloneAt))
	p.filler.passedOver = append(p.filler.passedOver, p.alone.key.artifactID)
}

func (p *taskRunStartsPass) committed(filled int64, recorded []unreadableTaskRunStarts) {
	p.started = true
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

func selectOwedTaskRunStarts(ctx context.Context, q Queryer, after taskRunStartsKey, passedOver []string, artifactID string, limit int) ([]owedTaskRunStarts, error) {
	if passedOver == nil {
		passedOver = []string{}
	}
	statement := taskRunStartsSelectionStatement
	args := []any{pmdoc.SchemaVersion(), after.artifactID, after.number, passedOver, limit}
	if artifactID != "" {
		statement += `
		  and v.artifact_id = $6::uuid`
		args = append(args, artifactID)
	}
	rows, err := q.Query(ctx, statement+`
		order by v.artifact_id, v.number
		limit $5`, args...)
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
	if !state.Is("XX001", "22021") {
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
			return nil, fmt.Errorf("compute the task run starts of version %d of document %s: %w", text.version.key.number, text.version.key.artifactID, err)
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
	previous := taskRunStartsKey{version.key.artifactID, version.key.number - 1}
	pending, restarts := b.pending(version, previous)
	starts, err := versions.TaskRunStartsForWrite(ctx, taskRunStartsReads{tx}, version.key.artifactID, version.key.number, read.text, pending)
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
		b.forms = append(b.forms, taskRunStartsForm{key: previous})
		if !b.restarted[previous] {
			b.records = append(b.records, previous)
		}
	}
	encoded, err := json.Marshal(starts)
	if err != nil {
		return false, err
	}
	value := string(encoded)
	b.forms = append(b.forms, taskRunStartsForm{key: version.key, starts: &value})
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
	if err := lockTaskRunStartsRecords(ctx, tx, b.records); err != nil {
		return 0, nil, err
	}
	filled, err := writeTaskRunStartsForms(ctx, tx, b.forms)
	if err != nil {
		return 0, nil, err
	}
	recorded, err := recordUnreadableTaskRunStarts(ctx, tx, b.unreadable)
	return filled, recorded, err
}

func lockTaskRunStartsRecords(ctx context.Context, tx pgx.Tx, keys []taskRunStartsKey) error {
	if len(keys) == 0 {
		return nil
	}
	artifacts, numbers := taskRunStartsKeyColumns(keys, func(key taskRunStartsKey) taskRunStartsKey { return key })
	rows, err := tx.Query(ctx, taskRunStartsLockRecords, artifacts, numbers)
	if err != nil {
		return fmt.Errorf("lock the records of the unreadable versions after which the batch starts runs again: %w", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("lock the records of the unreadable versions after which the batch starts runs again: %w", err)
	}
	if len(locked) < len(keys) {
		return errTaskRunStartsChanged
	}
	return nil
}

func writeTaskRunStartsForms(ctx context.Context, tx pgx.Tx, forms []taskRunStartsForm) (int64, error) {
	if len(forms) == 0 {
		return 0, nil
	}
	artifacts, numbers := taskRunStartsKeyColumns(forms, func(form taskRunStartsForm) taskRunStartsKey { return form.key })
	starts := make([]*string, len(forms))
	for i, form := range forms {
		starts[i] = form.starts
	}
	rows, err := tx.Query(ctx, taskRunStartsFormWrite, artifacts, numbers, starts)
	if err != nil {
		return 0, fmt.Errorf("store task run starts: %w", err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writtenTaskRunStartsForm, error) {
		var form writtenTaskRunStartsForm
		err := row.Scan(&form.id, &form.valued, &form.inserted)
		return form, err
	})
	if err != nil {
		return 0, fmt.Errorf("store task run starts: %w", err)
	}
	if len(written) < len(forms) {
		return 0, errTaskRunStartsChanged
	}
	var filled int64
	var held []string
	for _, form := range written {
		switch {
		case form.valued:
			filled++
		case form.inserted:
			held = append(held, form.id)
		}
	}
	if len(held) != 0 {
		if _, err := tx.Exec(ctx, taskRunStartsDropHeld, held); err != nil {
			return 0, fmt.Errorf("delete the empty form rows the batch held: %w", err)
		}
	}
	return filled, nil
}

func recordUnreadableTaskRunStarts(ctx context.Context, tx pgx.Tx, found []unreadableTaskRunStarts) ([]unreadableTaskRunStarts, error) {
	if len(found) == 0 {
		return nil, nil
	}
	ids, artifacts, numbers, classes := make([]string, len(found)), make([]string, len(found)), make([]int, len(found)), make([]string, len(found))
	for i, version := range found {
		ids[i], artifacts[i], numbers[i], classes[i] = version.version.id, version.version.key.artifactID, version.version.key.number, version.class
	}
	rows, err := tx.Query(ctx, `
		insert into public.task_run_starts_fill_unreadable (version_id, artifact_id, number, error)
		select * from unnest($1::uuid[], $2::uuid[], $3::integer[], $4::text[])
		on conflict (version_id) do nothing
		returning artifact_id::text, number, error`, ids, artifacts, numbers, classes)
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
