package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Settings struct {
	Project   string      `json:"project"`
	StateURL  string      `json:"state_url"`
	CreatedBy model.Actor `json:"created_by"`
	UpdatedAt time.Time   `json:"updated_at"`
}

const settingsColumns = `project, state_url, created_by, updated_at`

var ErrNoSettings = errors.New("this project has no Legion daemon configured")

const StateChannel = "dispatch_legion_state"

const SettingsChannel = "dispatch_legion_settings"

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func NotifyRead(ctx context.Context, db Execer, project string) error {
	if _, err := db.Exec(ctx, `select pg_notify($1, $2)`, StateChannel, project); err != nil {
		return fmt.Errorf("announce the Legion state read of %s: %w", project, err)
	}
	return nil
}

// ObservationsLockKey is the first key of the observations' lock, the transaction advisory lock
// (ObservationsLockKey, 0) that every insert this build makes into legion_observations takes
// immediately before it draws its ids, and holds to its commit (QueueLockObservations): a whole
// read's (recordObservations), a batch of state events' (recordEvents), a seeded history's
// (legiontest's seeding.write) and the load-test seed's copy (dispatch-seed's
// copyLegionObservations). It is the change log's lock in shape (delivery's
// lockChangesStatement, (6900, 0)) under the next key, which no other lock of the module takes. An
// id this build draws is therefore drawn only once every row of this build below it has committed
// or rolled back, so a reader that pages the table by id, the Legion facts consumer's cursor
// (legionfacts' readObservationPage), never meets a row of this build below one it has read.
// Without it the intake's runners, one per project, insert at once, and a row of one project could
// commit after a higher id of another project that a reader had already passed. That is true of
// this build's writers alone: the previous release's intake takes no such lock, so while a process
// of that release serves, one of its inserts can commit below an id the cursor has passed. The
// Legion facts consumer covers it by reading each project whole once no live process serves
// another stamped build (legionfacts' legionProjects).
//
// After it a writer locks only what no transaction waiting for it holds, so the lock closes no
// cycle: its project's legion_current rows (the insert's trigger), which nothing but an insert into
// legion_observations writes, and so nothing before this lock; its project's cursor row and held
// parts, which an intake writer locked as its transaction began (lockPosition), and which no
// transaction writes without that cursor row, so two writers of one project take turns on it before
// either reaches this lock; FOR KEY SHARE on its projects row (its inserts' foreign keys), which
// waits only for FOR UPDATE, a delete or a change of the key, none of which a writer takes; and the
// notification queue's lock, which a transaction takes only as it commits.
const ObservationsLockKey int32 = 6901

// QueueLockObservations queues the observations' lock (ObservationsLockKey) into batch, so the
// insert queued after it runs under it in the batch's one round trip and holds it to the commit of
// the transaction the batch is sent in. Its wait lifts the session's default statement_timeout and
// keeps any bound the transaction set of its own (store.QueueLockWait): another write of
// observations ahead holds the lock to its commit.
func QueueLockObservations(batch *pgx.Batch) {
	store.QueueLockWait(batch, "take the Legion observations' lock", `select pg_advisory_xact_lock($1, 0)`, ObservationsLockKey)
}

func insertObservations(ctx context.Context, tx pgx.Tx, insert string, args ...any) (int64, error) {
	batch := &pgx.Batch{}
	QueueLockObservations(batch)
	var inserted int64
	batch.Queue(insert, args...).Exec(func(tag pgconn.CommandTag) error {
		inserted = tag.RowsAffected()
		return nil
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return 0, err
	}
	return inserted, nil
}

func scanSettings(row pgx.Row) (Settings, error) {
	var settings Settings
	var createdBy []byte
	if err := row.Scan(&settings.Project, &settings.StateURL, &createdBy, &settings.UpdatedAt); err != nil {
		return Settings{}, err
	}
	if err := json.Unmarshal(createdBy, &settings.CreatedBy); err != nil {
		return Settings{}, fmt.Errorf("decode the Legion setting's author: %w", err)
	}
	return settings, nil
}

func ListSettings(ctx context.Context, pool *store.Pool) ([]Settings, error) {
	rows, err := pool.Query(ctx, `select `+settingsColumns+` from legion_settings order by project`)
	if err != nil {
		return nil, fmt.Errorf("read the Legion settings: %w", err)
	}
	defer rows.Close()
	listed := []Settings{}
	for rows.Next() {
		settings, err := scanSettings(rows)
		if err != nil {
			return nil, err
		}
		listed = append(listed, settings)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the Legion settings: %w", err)
	}
	return listed, nil
}

func GetSettings(ctx context.Context, db store.Queryer, project string) (Settings, error) {
	settings, err := scanSettings(db.QueryRow(ctx, `select `+settingsColumns+` from legion_settings where project = $1`, project))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Settings{}, ErrNoSettings
		}
		return Settings{}, err
	}
	return settings, nil
}

func PutSettings(ctx context.Context, pool *store.Pool, project, stateURL string, actor model.Actor) (Settings, error) {
	createdBy, err := json.Marshal(actor)
	if err != nil {
		return Settings{}, fmt.Errorf("encode the Legion setting's author: %w", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Settings{}, fmt.Errorf("open the transaction of the Legion setting of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	settings, before, err := writeSetting(ctx, tx, project, stateURL, createdBy)
	if err != nil {
		return Settings{}, err
	}
	if err := settingWritten(ctx, tx, project, before, stateURL); err != nil {
		return Settings{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Settings{}, fmt.Errorf("commit the Legion setting of %s: %w", project, err)
	}
	return settings, nil
}

func writeSetting(ctx context.Context, tx pgx.Tx, project, stateURL string, createdBy []byte) (Settings, string, error) {
	for {
		var before string
		err := tx.QueryRow(ctx, `select state_url from legion_settings where project = $1 for update`, project).Scan(&before)
		if err == nil {
			settings, err := scanSettings(tx.QueryRow(ctx, `
				update legion_settings set state_url = $2, updated_at = now() where project = $1
				returning `+settingsColumns, project, stateURL))
			if err != nil {
				return Settings{}, "", fmt.Errorf("write the Legion setting of %s: %w", project, err)
			}
			return settings, before, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Settings{}, "", fmt.Errorf("read the Legion setting of %s before writing it: %w", project, err)
		}
		settings, err := scanSettings(tx.QueryRow(ctx, `
			insert into legion_settings (project, state_url, created_by, updated_at)
			values ($1, $2, $3, now())
			on conflict (project) do nothing
			returning `+settingsColumns, project, stateURL, createdBy))
		if err == nil {
			return settings, "", nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Settings{}, "", fmt.Errorf("write the Legion setting of %s: %w", project, err)
		}
	}
}

func DeleteSettings(ctx context.Context, pool *store.Pool, project string) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("open the transaction of the Legion setting of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var before string
	err = tx.QueryRow(ctx, `delete from legion_settings where project = $1 returning state_url`, project).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("delete the Legion setting of %s: %w", project, err)
	}
	if err := settingWritten(ctx, tx, project, before, ""); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the delete of the Legion setting of %s: %w", project, err)
	}
	return true, nil
}

func settingWritten(ctx context.Context, tx pgx.Tx, project, before, stateURL string) error {
	err := resetCursor(ctx, tx, project, before, stateURL)
	if err == nil {
		_, err = tx.Exec(ctx, `select pg_notify($2, $1)`, project, SettingsChannel)
	}
	if err != nil {
		return fmt.Errorf("forget where the Legion events of %s stood: %w", project, err)
	}
	return nil
}

func recordRead(ctx context.Context, tx pgx.Tx, project, reason string, read *wholeRead) (written int64, err error) {
	if read.observed {
		if written, err = recordObservations(ctx, tx, project, read.at, read.observations); err != nil {
			return 0, err
		}
	}
	var failure *string
	if read.failure != nil {
		text := read.failure.Error()
		failure = &text
	}
	if _, err := tx.Exec(ctx, insertRead, project, read.at, read.failure == nil, failure, readBytes(read.bytes), readKindRead, reason); err != nil {
		return 0, fmt.Errorf("store the Legion state read of %s: %w", project, err)
	}
	if err := NotifyRead(ctx, tx, project); err != nil {
		return 0, err
	}
	return written, nil
}

const insertRead = `
	insert into legion_reads (project, read_at, ok, error, bytes, kind, reason)
	values ($1, $2, $3, $4, $5, $6, $7)
`

func readBytes(size int64) int64 {
	return min(size, math.MaxInt32)
}

const (
	readKindRead   = "read"
	readKindEvents = "events"
)

var ReadKinds = []string{readKindRead, readKindEvents}

const ReadRetention = 7 * 24 * time.Hour

func PruneReads(ctx context.Context, pool *store.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, `
		delete from legion_reads old
		where old.read_at < now() - $1::interval
		  and exists (
		    select 1 from legion_reads newer
		    where newer.project = old.project and (newer.recorded_at, newer.id) > (old.recorded_at, old.id)
		  )
	`, ReadRetention)
	if err != nil {
		return 0, fmt.Errorf("prune the Legion state reads: %w", err)
	}
	return tag.RowsAffected(), nil
}

func recordObservations(ctx context.Context, tx pgx.Tx, project string, at time.Time, observations []Observation) (int64, error) {
	issueKeys, fields, values := observationColumns(observations)
	written, err := insertObservations(ctx, tx, `
		with found as (
			select observed.issue_key, observed.field, observed.value::jsonb as value
			from unnest($2::text[], $3::text[], $4::text[]) as observed(issue_key, field, value)
		), newest as (
			select issue_key, field, value
			from legion_current
			where project = $1
		), moment as (
			select greatest($5::timestamptz, max(observed_at) + interval '1 microsecond') as at
			from legion_current
			where project = $1
		)
		insert into legion_observations (project, issue_key, field, value, observed_at, changed_at)
		select $1, coalesce(found.issue_key, newest.issue_key), coalesce(found.field, newest.field),
			coalesce(found.value, 'null'::jsonb), moment.at, $5::timestamptz
		from found
		full join newest on newest.issue_key = found.issue_key and newest.field = found.field
		cross join moment
		where coalesce(newest.value, 'null'::jsonb) is distinct from coalesce(found.value, 'null'::jsonb)
	`, project, issueKeys, fields, values, at)
	if err != nil {
		return 0, fmt.Errorf("store the Legion observations of %s: %w", project, err)
	}
	return written, nil
}

func observationColumns(observations []Observation) (issueKeys, fields, values []string) {
	issueKeys = make([]string, len(observations))
	fields = make([]string, len(observations))
	values = make([]string, len(observations))
	for index, observation := range observations {
		issueKeys[index], fields[index], values[index] = observation.IssueKey, observation.Field, string(observation.Value)
	}
	return issueKeys, fields, values
}

type Newest struct {
	Observation
	ObservedAt time.Time
	ChangedAt  time.Time
}

type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type AdmissionBlock struct {
	Project    string     `json:"project"`
	Admission  *Admission `json:"admission"`
	ObservedAt *time.Time `json:"observed_at"`
}

func ListAdmissionBlocks(ctx context.Context, db Queryer) ([]AdmissionBlock, error) {
	rows, err := db.Query(ctx, `
		select s.project, c.value, c.observed_at
		from legion_settings s
		left join legion_current c on c.project = s.project
			and c.issue_key = $1 and c.field = $2 and c.value <> 'null'::jsonb
		order by s.project
	`, AdmissionKey, FieldAdmission)
	if err != nil {
		return nil, fmt.Errorf("read Legion admission blocks: %w", err)
	}
	defer rows.Close()
	projects := []AdmissionBlock{}
	for rows.Next() {
		var project AdmissionBlock
		var value []byte
		var observedAt *time.Time
		if err := rows.Scan(&project.Project, &value, &observedAt); err != nil {
			return nil, fmt.Errorf("scan a Legion admission block: %w", err)
		}
		if project.Admission = AdmissionOf(value); project.Admission != nil {
			project.ObservedAt = observedAt
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read Legion admission blocks: %w", err)
	}
	return projects, nil
}

type Current struct {
	// Newest is every field that holds a value: every field of every issue the newest good read
	// carried or a later state event gave a value, and the project's own under AdmissionKey. The
	// Legion board's cards are these.
	Newest []Newest
	// Reported is every issue the daemon reports, against the `tree` its newest observation names
	// for it, "" where it names none (ReadCurrent says which issues those are).
	Reported map[string]string
}

func ReadCurrent(ctx context.Context, db Queryer, project string) (Current, error) {
	return readCurrent(ctx, db, project, `
		select issue_key, field, nullif(value, 'null'::jsonb), observed_at, coalesce(changed_at, observed_at)
		from legion_current
		where project = $1 and (value <> 'null'::jsonb or field = $2)
	`, project, FieldPhase)
}

func ReadCurrentOf(ctx context.Context, db Queryer, project string, keys []string) (Current, error) {
	return readCurrent(ctx, db, project, `
		select issue_key, field, nullif(value, 'null'::jsonb), observed_at, coalesce(changed_at, observed_at)
		from legion_current
		where project = $1 and issue_key = any($3::text[]) and (value <> 'null'::jsonb or field = $2)
	`, project, FieldPhase, append(slices.Clip(keys), AdmissionKey))
}

func readCurrent(ctx context.Context, db Queryer, project, statement string, args ...any) (Current, error) {
	rows, err := db.Query(ctx, statement, args...)
	if err != nil {
		return Current{}, fmt.Errorf("read the current Legion state of %s: %w", project, err)
	}
	defer rows.Close()
	current := Current{Reported: map[string]string{}}
	for rows.Next() {
		var one Newest
		var value []byte
		if err := rows.Scan(&one.IssueKey, &one.Field, &value, &one.ObservedAt, &one.ChangedAt); err != nil {
			return Current{}, fmt.Errorf("scan a current Legion observation of %s: %w", project, err)
		}
		if one.IssueKey != AdmissionKey {
			tree := current.Reported[one.IssueKey]
			if one.Field == FieldTree {
				tree = JSONString(value)
			}
			current.Reported[one.IssueKey] = tree
		}
		if value == nil {
			continue
		}
		one.Value = value
		current.Newest = append(current.Newest, one)
	}
	if err := rows.Err(); err != nil {
		return Current{}, fmt.Errorf("read the current Legion state of %s: %w", project, err)
	}
	return current, nil
}
