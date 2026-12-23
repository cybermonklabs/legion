package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Settings is one project's Legion setting: the daemon Dispatch reads that project's state from.
type Settings struct {
	Project   string      `json:"project"`
	StateURL  string      `json:"state_url"`
	CreatedBy model.Actor `json:"created_by"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// settingsColumns is the legion_settings select list scanSettings reads, in scan order; every
// query that returns a setting selects exactly this.
const settingsColumns = `project, state_url, created_by, updated_at`

// ErrNoSettings is "this project names no Legion daemon": the intake reads nothing for it and
// drops its state events, the board has nothing to show, and an issue's own Legion read answers
// `configured` false rather than refusing (api/legion_issue.go).
var ErrNoSettings = errors.New("this project has no Legion daemon configured")

// StateChannel is the Postgres notification channel each record of a daemon's state announces
// itself on, with the project as its payload, in the shape of delivery.SettingsChannel: a batch of
// state events the intake applied, and a whole read (Intake.readWhole). Nothing in Dispatch's own
// event log announces a remote daemon's state, so the intake's own write is what an open Legion
// board hears (api/delivery_live_hub.go). A whole read announces itself whether or not it changed
// an observation, since the board's header carries the read itself — when it was made, and why it
// failed.
const StateChannel = "dispatch_legion_state"

// SettingsChannel is the Postgres notification channel a write of a Legion setting announces
// itself on at commit, with the project as its payload (PutSettings, DeleteSettings): the channel
// whose wake (pglisten.Hub) the server hands the intake, which reads the setting's daemon whole
// where the write left the project no starting point (Intake.SettingsChanged).
const SettingsChannel = "dispatch_legion_settings"

// Execer is what NotifyRead needs of its connection: the pool, or the transaction of the record it
// announces.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// NotifyRead announces a record of project's daemon's state on StateChannel. Inside the record's
// own transaction (applyBatch, recordRead) Postgres sends the announcement at the commit, so an
// open board hears each record that committed and no record that did not.
func NotifyRead(ctx context.Context, db Execer, project string) error {
	if _, err := db.Exec(ctx, `select pg_notify($1, $2)`, StateChannel, project); err != nil {
		return fmt.Errorf("announce the Legion state read of %s: %w", project, err)
	}
	return nil
}

// ObservationsLockKey is the first key of the observations' lock, the transaction advisory lock
// (ObservationsLockKey, 0) that every insert this build makes into legion_observations takes
// immediately before it draws its ids, and holds to its commit (insertObservations,
// QueueLockObservations): a whole read's (recordObservations), a batch of state events'
// (recordEvents) and a seeded history's (legiontest's seeding.write). It is the change log's lock
// in shape (delivery's lockChangesStatement, (6900, 0)) under the next key, which no other lock of
// the module takes. An id this build draws is therefore drawn only once every row of this build
// below it has committed or rolled back, so a reader that pages the table by id, the Legion facts
// consumer's cursor (legionfacts' readObservationPage), never meets a row of this build below one
// it has read. Without it the intake's runners, one per project, insert at once, and a row of one
// project could commit after a higher id of another project that a reader had already passed. That
// is true of this build's writers alone: the previous release's intake takes no such lock, so while
// a process of that release serves, one of its inserts can commit below an id the cursor has
// passed. The Legion facts consumer covers it by reading each project whole once no live process
// serves another stamped build (legionfacts' legionProjects).
//
// After it a writer locks only what no transaction waiting for it holds, so the lock closes no
// cycle: its project's legion_current rows (the insert's trigger), which nothing but an insert into
// legion_observations writes, and so nothing before this lock; its project's cursor row and held
// parts, which an intake writer locked as its transaction began (lockPosition), and which no
// transaction writes without that cursor row, so two writers of one project take turns on it before
// either reaches this lock; FOR KEY SHARE on its projects row (its inserts' foreign keys), which
// waits only for FOR UPDATE, a delete or a change of the key, none of which a writer takes; and the
// notification queue's lock, which a transaction takes only as it commits.
//
// The intake's writers never wait for the lock inside their transaction (writeObservations): each
// tries it in its place, and one that meets a holder rolls back and waits for it before it begins
// again (ObservationsKey).
const ObservationsLockKey int32 = 6901

// ObservationsKey is the observations' lock (ObservationsLockKey) in the spellings a hold takes it
// in (store.Pool.BeginHolding). Its Xact is the statement QueueLockObservations queues.
func ObservationsKey() store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the Legion observations",
		Session: `select pg_advisory_lock($1, 0)`,
		Xact:    `select pg_advisory_xact_lock($1, 0)`,
		Unlock:  `select pg_advisory_unlock($1, 0)`,
		Args:    []any{ObservationsLockKey},
	}
}

// QueueLockObservations queues the observations' lock (ObservationsLockKey) into batch, so the
// insert queued after it runs under it in the batch's one round trip and holds it to the commit of
// the transaction the batch is sent in. It waits for the lock: a writer that must not wait inside
// its transaction takes it with insertObservations.
func QueueLockObservations(batch *pgx.Batch) {
	key := ObservationsKey()
	store.QueueExec(batch, "take the Legion observations' lock", key.Xact, key.Args...)
}

// errObservationsBusy is insertObservations' try of the observations' lock finding another
// transaction holding it: its caller's transaction rolls back and is made again holding the lock
// from before it begins (writeObservations).
var errObservationsBusy = errors.New("another transaction holds the Legion observations' lock")

// insertObservations runs insert, a statement that inserts into legion_observations, in tx under
// the observations' lock, and answers how many rows it inserted. It tries the lock first
// (tryObservationsLock) and sends the insert only once it holds it.
func insertObservations(ctx context.Context, tx pgx.Tx, insert string, args ...any) (int64, error) {
	if err := tryObservationsLock(ctx, tx); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, insert, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// tryObservationsLock tries the observations' lock in tx in a statement of its own, answering
// errObservationsBusy where another transaction holds it. A transaction that began holding
// ObservationsKey holds the lock already, which the try is granted again.
func tryObservationsLock(ctx context.Context, tx pgx.Tx) error {
	var taken bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1, 0)`, ObservationsLockKey).Scan(&taken); err != nil {
		return fmt.Errorf("try the Legion observations' lock: %w", err)
	}
	if !taken {
		return errObservationsBusy
	}
	return nil
}

// errPositionBusy is a write of a project's position - of legion_observations, of the cursor, or
// of the setting - finding the project's setting or cursor row held by another transaction
// (lockPosition, writeSetting, resetCursor): it rolls back, waits for the rows outside any
// transaction, and is made again (writeObservations, writeSettingRows).
var errPositionBusy = errors.New("another transaction holds the Legion project's position")

// errCursorMissing is a write of a project's position finding the project with no cursor row to
// lock (lockCursor): it rolls back, inserts the row outside any transaction, and is made again
// (writeObservations).
var errCursorMissing = errors.New("the Legion project has no cursor row")

// writeObservations makes write, a transaction of project that takes the project's position and
// may insert into legion_observations (applyBatch, recordWhole), or only writes the cursor
// (judgeCrowded), until it answers anything but a busy lock, and answers that. No attempt waits
// for a lock inside its transaction:
//
//   - Each takes the project's setting and cursor rows as it begins (lockPosition), without
//     waiting. Where another transaction holds either, the attempt rolls back and waits for them
//     outside any transaction (awaitPosition), in tries of store.SessionLockTry each a
//     transaction of its own, and the next attempt is made in the transaction's own order. A
//     writer of the same project, of this build or of one before it, holds them while it writes,
//     and one of a build before this one also while it waits for the observations' lock.
//   - A record that finds no cursor row (lockCursor) rolls back, inserts the row as a write of the
//     setting leaves it, following no daemon, in tries outside any transaction (startCursor), and
//     is made again: the insert inside the transaction would wait for another transaction's
//     insert of the row.
//   - Each tries the observations' lock where it inserts (insertObservations). Where another
//     transaction holds it, the attempt rolls back and the next one waits for the lock before it
//     begins (beginObservations with held set, store.Pool.BeginHolding), for as long as ctx lasts,
//     as the wait inside the transaction did. That attempt holds the lock before the rows, the
//     reverse of the transaction's own order, which is safe because it takes them without waiting
//     too; where they are held it rolls back, freeing the lock, and waits for them as above.
//
// Every row the transaction locks after the project's position until the insert is a row of that
// position (the cursor, the held parts) or no row at all, as ObservationsLockKey says of the rows
// after the lock.
func writeObservations[T any](ctx context.Context, pool *store.Pool, project string, write func(ctx context.Context, held bool) (T, error)) (T, error) {
	held := false
	for {
		answer, err := write(ctx, held)
		switch {
		case errors.Is(err, errObservationsBusy):
			held = true
		case errors.Is(err, errPositionBusy):
			held = false
			if err := awaitPosition(ctx, pool, project, positionReadiness...); err != nil {
				return answer, fmt.Errorf("wait for the position of %s: %w", project, err)
			}
		case errors.Is(err, errCursorMissing):
			held = false
			if err := awaitPosition(ctx, pool, project, startCursor); err != nil {
				return answer, fmt.Errorf("start where the Legion events of %s stand: %w", project, err)
			}
		default:
			return answer, err
		}
	}
}

// beginObservations begins the transaction of an attempt of writeObservations on pool: one that
// holds the observations' lock from before it begins where held is set.
func beginObservations(ctx context.Context, pool *store.Pool, held bool) (pgx.Tx, error) {
	if held {
		return pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(ObservationsKey()))
	}
	return pool.Begin(ctx)
}

// positionReadiness is what awaitPosition waits for before a write of legion_observations is made
// again after its position was held: the project's setting for share and its cursor for update,
// in the order the write takes them, each given back as the try's transaction ends.
var positionReadiness = []string{
	`select 1 from legion_settings where project = $1 for share`,
	`select 1 from legion_event_cursors where project = $1 for update`,
}

// startCursor inserts project's cursor row as lockCursor did inside the record's transaction: one
// that follows no daemon (an empty state_url, as a write of the setting leaves it), where the
// project has a setting and no row.
const startCursor = `
	insert into legion_event_cursors (project, state_url)
	select $1, '' where exists (select from legion_settings where project = $1)
	on conflict (project) do nothing`

// awaitPosition waits for each readiness statement in turn, in the order the write takes their
// rows, each in tries of its own on one connection of pool: every try is a transaction of its own,
// bounded whole (store.RowTryBound) by store.SessionLockTry, or what is left before ctx's deadline
// where that is less, set before the statement is parsed (store.BeginTry), so a try ends at its
// own bound, never at ctx's, and neither sequential statements nor sequential locks within one
// statement add up in one transaction. Readiness keeps no row: the real attempt takes them again
// in its own order. A try that ends at either bound (55P03, 57014) is followed by the next while
// ctx lasts.
func awaitPosition(ctx context.Context, pool *store.Pool, project string, statements ...string) error {
	return pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		deadline, bounded := ctx.Deadline()
		for _, statement := range statements {
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				bound := store.SessionLockTry
				if bounded {
					left := time.Until(deadline)
					if left <= 0 {
						<-ctx.Done()
						return ctx.Err()
					}
					bound = min(bound, left)
				}
				tx, err := store.BeginTry(ctx, conn, "", store.RowTryBound, strconv.FormatInt(store.StatementTimeout(bound).Milliseconds(), 10))
				if err == nil {
					_, err = conn.Exec(ctx, statement, project)
					err = store.EndTry(ctx, tx, true, err)
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if store.TryEndedAtBound(err) {
					continue
				}
				if err != nil {
					return err
				}
				break
			}
		}
		return nil
	})
}

// scanSettings decodes one settingsColumns row.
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

// ListSettings is every project's Legion setting, by project key; a deployment with none reads an
// empty list.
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

// GetSettings is one project's setting, or ErrNoSettings when it has none.
// A caller reading the setting alongside the intake's state passes its existing transaction
// so both answers use the same snapshot (api/legion_issue.go's readLegionIssue).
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

// PutSettings sets the daemon a project is read from, and answers the row as it stands. created_by
// is the actor that first set the project's setting: a later write changes the URL and the time
// and keeps it.
//
// In the same transaction the write resets the project's cursor or leaves it as it is
// (settingWritten), by the rule resetCursor holds whole, which says too when the intake then reads
// the daemon whole. The write reads the URL the setting named before it under a lock of its row
// (writeSetting), a new setting's included, so two writes of one project take turns and each
// compares its URL with the one the write before it left. It waits for no lock inside that
// transaction (writeSettingRows): where another transaction holds the setting's or the cursor's
// row, or is inserting the project's first setting, the attempt rolls back, the write waits for
// that transaction with no transaction of its own open, and it is made again, for as long as ctx
// lasts.
func PutSettings(ctx context.Context, pool *store.Pool, project, stateURL string, actor model.Actor) (Settings, error) {
	createdBy, err := json.Marshal(actor)
	if err != nil {
		return Settings{}, fmt.Errorf("encode the Legion setting's author: %w", err)
	}
	return writeSettingRows(ctx, pool, project, createdBy, func(ctx context.Context) (Settings, error) {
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
	})
}

// errSettingInserted is a first write of a project's setting finding another transaction inserting
// that project's setting, which it does not wait for inside its transaction (insertSetting): it
// rolls back and waits for that insert outside it (awaitSettingInsert).
var errSettingInserted = errors.New("another transaction is inserting the Legion project's setting")

// settingReadiness is what a write of a project's setting waits for outside its transaction before
// it is made again after it found the setting's row or the cursor's held: the setting's row as the
// write locks it, `for update`, and then the cursor's, in the order the write takes them, each given
// back as its try's transaction ends (awaitPosition).
var settingReadiness = []string{
	`select 1 from legion_settings where project = $1 for update`,
	`select 1 from legion_event_cursors where project = $1 for update`,
}

// writeSettingRows makes write, a transaction that writes project's setting (PutSettings,
// DeleteSettings), until it answers anything but a row it could not take without waiting, and
// answers that: where the setting's or the cursor's row was held (errPositionBusy), it waits for
// them outside any transaction (awaitPosition, settingReadiness); where another transaction was
// inserting the project's first setting (errSettingInserted), it waits for that insert to end
// outside its own transaction (awaitSettingInsert). createdBy is the author a probe of the insert
// writes, the write's own.
func writeSettingRows[T any](ctx context.Context, pool *store.Pool, project string, createdBy []byte, write func(context.Context) (T, error)) (T, error) {
	for {
		answer, err := write(ctx)
		switch {
		case errors.Is(err, errPositionBusy):
			if err := awaitPosition(ctx, pool, project, settingReadiness...); err != nil {
				return answer, fmt.Errorf("wait for the Legion setting of %s: %w", project, err)
			}
		case errors.Is(err, errSettingInserted):
			if err := awaitSettingInsert(ctx, pool, project, createdBy); err != nil {
				return answer, fmt.Errorf("wait for the Legion setting of %s: %w", project, err)
			}
		default:
			return answer, err
		}
	}
}

// writeSetting writes project's setting naming stateURL inside tx, and answers the row as it
// stands and before, the URL the setting named before the write, "" for a new setting. It reads
// before under the lock of the setting's row (`for update`), taken without waiting
// (errPositionBusy where another transaction holds it), and writes the row while it holds that
// lock. A project with no setting has no row to lock, so the write inserts one and holds the lock
// of the row it inserted (insertSetting), or answers errSettingInserted where another transaction
// is inserting the row meanwhile: the next attempt, once that insert has ended, finds the row that
// insert left. So no write takes a setting another write left as new: two first writes of one URL
// take turns, and the second finds the URL the first wrote.
func writeSetting(ctx context.Context, tx pgx.Tx, project, stateURL string, createdBy []byte) (Settings, string, error) {
	var before string
	err := tx.QueryRow(ctx, `select state_url from legion_settings where project = $1 for update nowait`, project).Scan(&before)
	if store.IsLockNotAvailable(err) {
		return Settings{}, "", errPositionBusy
	}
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
	settings, err := insertSetting(ctx, tx, project, stateURL, createdBy)
	if err != nil {
		return Settings{}, "", err
	}
	return settings, "", nil
}

// insertSettingStatement inserts project $1's first setting, naming $2, by $3, and returns its
// row; it inserts nothing where the row stands already.
const insertSettingStatement = `
	insert into legion_settings (project, state_url, created_by, updated_at)
	values ($1, $2, $3, now())
	on conflict (project) do nothing
	returning ` + settingsColumns

// insertSetting inserts project's first setting inside tx without waiting for another
// transaction's insert of the same row: Postgres has no NOWAIT form of the insert, so it runs under
// a lock_timeout of 1 ms, local to tx, and restores the transaction's own setting after it, both in
// statements of their own. An insert another transaction holds back, or one that finds the row
// stands (a row committed since the read above), answers errSettingInserted, and the attempt is made
// again once that transaction has ended.
func insertSetting(ctx context.Context, tx pgx.Tx, project, stateURL string, createdBy []byte) (Settings, error) {
	if _, err := tx.Exec(ctx, `select set_config('legion.setting_lock_timeout', current_setting('lock_timeout'), true), set_config('lock_timeout', '1ms', true)`); err != nil {
		return Settings{}, fmt.Errorf("bound the insert of the Legion setting of %s: %w", project, err)
	}
	settings, err := scanSettings(tx.QueryRow(ctx, insertSettingStatement, project, stateURL, createdBy))
	if errors.Is(err, pgx.ErrNoRows) || store.IsLockNotAvailable(err) {
		return Settings{}, errSettingInserted
	}
	if err != nil {
		return Settings{}, fmt.Errorf("write the Legion setting of %s: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', current_setting('legion.setting_lock_timeout'), true)`); err != nil {
		return Settings{}, fmt.Errorf("restore the lock bound of the Legion setting of %s: %w", project, err)
	}
	return settings, nil
}

// awaitSettingInsert waits, with no transaction of the caller's open, until no other transaction
// is inserting project's first setting: in tries each of one probe transaction that runs the same
// insert under a lock_timeout and a statement_timeout of store.SessionLockTry, or what is left
// before ctx's deadline where that is less, and always rolls back, never writing. A try that ends
// at either bound (55P03, 57014) is followed by the next while ctx lasts; one that ends otherwise
// answers.
func awaitSettingInsert(ctx context.Context, pool *store.Pool, project string, createdBy []byte) error {
	deadline, bounded := ctx.Deadline()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bound := store.SessionLockTry
		if bounded {
			left := time.Until(deadline)
			if left <= 0 {
				<-ctx.Done()
				return ctx.Err()
			}
			bound = min(bound, left)
		}
		err := probeSettingInsert(ctx, pool, project, createdBy, strconv.FormatInt(store.StatementTimeout(bound).Milliseconds(), 10))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if store.TryEndedAtBound(err) {
			continue
		}
		return err
	}
}

// probeSettingInsert is one try of awaitSettingInsert: a transaction of its own, bounded by timeout
// milliseconds, that runs the insert of project's first setting and rolls back.
func probeSettingInsert(ctx context.Context, pool *store.Pool, project string, createdBy []byte, timeout string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, store.RowTryBound, timeout); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, insertSettingStatement, project, "", createdBy)
	return err
}

// DeleteSettings removes a project's setting and reports whether it had one. The project's reads
// and observations stay: they are what was observed, and nothing re-reads them. The delete reads
// the URL the setting named under the row's lock, taken without waiting, deletes the row, and where
// it had one it resets the project's cursor in the same transaction (settingWritten), by the rule
// resetCursor and cursor.reset hold whole (read-rule-cases row 6.5). Where another transaction
// holds the setting's or the cursor's row, the attempt rolls back and the delete waits for them
// outside any transaction before it is made again (writeSettingRows).
func DeleteSettings(ctx context.Context, pool *store.Pool, project string) (bool, error) {
	return writeSettingRows(ctx, pool, project, nil, func(ctx context.Context) (bool, error) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return false, fmt.Errorf("open the transaction of the Legion setting of %s: %w", project, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var before string
		err = tx.QueryRow(ctx, `select state_url from legion_settings where project = $1 for update nowait`, project).Scan(&before)
		if store.IsLockNotAvailable(err) {
			return false, errPositionBusy
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read the Legion setting of %s before deleting it: %w", project, err)
		}
		if _, err := tx.Exec(ctx, `delete from legion_settings where project = $1`, project); err != nil {
			return false, fmt.Errorf("delete the Legion setting of %s: %w", project, err)
		}
		if err := settingWritten(ctx, tx, project, before, ""); err != nil {
			return false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("commit the delete of the Legion setting of %s: %w", project, err)
		}
		return true, nil
	})
}

// settingWritten is what every write of project's setting, a delete included, does in its own
// transaction, before being the URL the setting named before the write ("" for a new setting) and
// stateURL the daemon the setting names from the write on, "" for a delete. It resets the
// project's cursor or leaves it as it is (resetCursor), by the rule that resetCursor and
// cursor.reset hold whole (read-rule-cases rows 6.1 to 6.5), and notifies SettingsChannel, which
// reaches the intake at the write's commit (Intake.SettingsChanged).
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

// recordRead is the step every whole read's record takes inside its transaction (recordWhole):
// the read's observations where it observed them (recordObservations), its legion_reads row of
// kind `read` at the read's time, naming reason, its failure and its size (readBytes), and its
// announcement on StateChannel (NotifyRead). It answers how many observations it wrote.
//
// The board's header reads the newest legion_reads row as the last read, and its columns read the
// newest observations, so the two commit together or not at all: a read whose observations
// Postgres refuses leaves no row saying it succeeded over data it did not store.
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

// insertRead appends one legion_reads row: project, read_at, ok, error, bytes, kind and reason.
// recorded_at is the transaction's own time, its default.
const insertRead = `
	insert into legion_reads (project, read_at, ok, error, bytes, kind, reason)
	values ($1, $2, $3, $4, $5, $6, $7)
`

// readBytes is a whole read's size as its legion_reads row records it. bytes is an integer column
// (migration 20261103170923_legion_state), so a size past what it holds, the Content-Length of an
// answer over the cap, is recorded as math.MaxInt32, the most the column holds. The row's error
// names the size whole (responseTooLarge), and the row is written all the same.
func readBytes(size int64) int64 {
	return min(size, math.MaxInt32)
}

// The kinds of legion_reads row (migration 20261118212431): a whole read of a daemon's state, and
// one transaction of state events the intake applied, which its last message writes (applyBatch).
const (
	readKindRead   = "read"
	readKindEvents = "events"
)

// ReadKinds are the kinds of read recorded for the Legion board.
var ReadKinds = []string{readKindRead, readKindEvents}

// ReadRetention is how long legion_reads keeps a read of a daemon. The Legion board reads the
// newest row of a project and nothing reads an older one, so the rest are a week of history for
// whoever asks why a daemon stopped answering, or how late its events reached Dispatch
// (recorded_at beside read_at). The table gains a row for each transaction of state events the
// intake applies, which its last message writes (applyBatch), and one for each whole read.
const ReadRetention = 7 * 24 * time.Hour

// PruneReads deletes every read older than ReadRetention that is not its project's newest, and
// answers how many it deleted: the table is append-only, a row per batch of state events and per
// whole read, and the intake runs this after a batch at most once an hour (Intake.pruneHourly), as
// delivery.PruneChanges keeps delivery_changes from the loop that writes it.
//
// Each project keeps its newest read whatever its age, because that row is the freshness the
// board's header shows: a daemon nobody has read for a week reads as a stale read, never as a
// daemon that was never read. The newest is the newest Dispatch wrote, by recorded_at and then id,
// as the header reads it (api/legion_board.go): a batch's read_at is the daemon's clock and a whole
// read's is Dispatch's, so read_at does not order the two kinds. The cutoff is the database's own
// now(), so one clock decides whichever replica prunes.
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

// recordObservations appends, inside the transaction of the read that found them, a row for each
// observation whose value differs from the newest row that project, issue and field already hold,
// and a `null` row for each issue and field whose newest row holds a value and that the read does
// not carry: an issue gone from the daemon's state, a role's claim gone from an issue, a tree the
// daemon stopped naming. It answers how many rows it wrote. An unchanged value writes nothing, and
// a first observation whose value is null writes nothing either: nothing moved from nothing.
//
// The `null` row is what makes the newest row of every field the newest good read's own: the
// board's cards (ReadCurrent) read a field the read no longer carries as absent, and the record
// keeps when it left, which is where the metrics' observed timeline ends the issue's phase.
//
// The newest rows it compares against are legion_current's: the trigger of migration
// 20261117022936 keeps that table in the same transaction as every insert here, so the comparison
// reads one row per field rather than the project's whole history. A field whose newest row is
// `null` compares as `null`, as a field with no row does.
//
// Every row is observed at one moment: the read's time, or 1 µs after the project's newest row
// where that is later, the `null` rows included. So a read's rows are always their fields' newest,
// and legion_current, which moves only forward, holds them; and every row of the read shares its
// moment, which is how the metrics tell an issue the read dropped (a `null` phase and a `null`
// slot at one moment) from a slot released (metrics' slotSpans). A row an event wrote (the
// intake's recordEvents) is observed at the daemon's commit time, which can be past Dispatch's
// clock when the daemon's runs ahead, and a whole read made after it is the newer state all the
// same; the events follow the same rule the other way round, field by field, so whichever of the
// two Dispatch writes last is the newest. The read's own legion_reads row keeps the read's time,
// and each row it writes carries that time as its changed_at, the moment the read saw the value
// change, whatever moment the row's order took.
//
// One statement, run under the observations' lock in the same round trip (insertObservations), so a
// read of some hundreds of fields is one round trip, and Postgres's own jsonb comparison decides
// what changed: a Go encoding that ordered an object's keys differently from jsonb would otherwise
// write a row at every read for a value that never moved. A row another process already wrote is
// therefore not written twice, even where two holders of the intake's durable overlapped.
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

// observationColumns is observations as the three arrays recordObservations and recordEvents
// unnest, in the observations' order: the issue keys, the fields and the values' JSON text.
func observationColumns(observations []Observation) (issueKeys, fields, values []string) {
	issueKeys = make([]string, len(observations))
	fields = make([]string, len(observations))
	values = make([]string, len(observations))
	for index, observation := range observations {
		issueKeys[index], fields[index], values[index] = observation.IssueKey, observation.Field, string(observation.Value)
	}
	return issueKeys, fields, values
}

// Newest is one field's newest value, never `null`, when Dispatch recorded it, and when the field
// took that value. ObservedAt is the newest row's moment, which the intake stamps its next rows
// after and the metrics order their observations by. ChangedAt is legion_current.changed_at: the
// moment the intake saw the field take its value, the state message's `at` for a change an event
// carried (recordEvents) and the read's own time for one a whole read found, a field's first value
// included, which Dispatch saw at its first sight; ObservedAt where the row holds none, a row of the
// build before this one. It is the moment a card's phase began (IssueState.Observe takes it).
type Newest struct {
	Observation
	ObservedAt time.Time
	ChangedAt  time.Time
}

// Queryer is what ReadCurrent needs of its connection: the pool, or a transaction a reader holds
// open on it so its other reads of what the intake writes answer the same moment — the Legion
// board's header (api/legion_board.go's readRecorded) and the metrics' observations (theirs).
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AdmissionBlock is the newest admission block of a configured project, or nil if it has none.
type AdmissionBlock struct {
	Project    string     `json:"project"`
	Admission  *Admission `json:"admission"`
	ObservedAt *time.Time `json:"observed_at"`
}

// ListAdmissionBlocks reads the same projects as ListSettings and only their admission rows.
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

// Current is what project's legion_current holds as of the newest good read and every batch of
// state events applied after it. A caller that reads it beside another of the intake's tables
// does so in one repeatable-read transaction (Queryer), which is what makes one answer one
// snapshot; ReadCurrent is the one statement of which issues the daemon reports.
type Current struct {
	// Newest is every field that holds a value: every field of every issue the newest good read
	// carried or a later state event gave a value, and the project's own under AdmissionKey. The
	// Legion board's cards are these.
	Newest []Newest
	// Reported is every issue the daemon reports, against the `tree` its newest observation names
	// for it, "" where it names none (ReadCurrent says which issues those are).
	Reported map[string]string
}

// ReadCurrent reads project's legion_current in one statement, one row per field and none of the
// history: every row that holds a value, and every `phase` row. A field the newest good read no
// longer carries, and every field of an issue gone from the daemon's state, has a `null` newest
// row (recordObservations), and so has a field a state event set to none (recordEvents), so it is
// in no Newest.
//
// Reported is the daemon's half of what makes an issue a Legion issue (TreeNode), which the Legion
// board and the metrics both read here, so the two place an issue in one tree. The daemon reports
// an issue that is in its state, or that Dispatch observed a phase of (dispatch://INFRA-1077's
// spec, "The top issue of a tree"): an issue with a field whose newest row holds a value, which is
// the newest good read carrying it or a state event giving it one, or with a `phase` row at all.
// Neither a whole read nor a state event writes a first `null`, so a field that has a row was once
// given a value, and an issue that left the daemon's state keeps its `phase` row, written `null`
// when it left: it stays a Legion issue, so a child of it climbs through it to the tree above,
// while it carries no card and no tree, since its `tree` was written `null` with the rest. The
// rows under AdmissionKey belong to no issue — the admission block and the daemon's settings —
// so they report nothing.
func ReadCurrent(ctx context.Context, db Queryer, project string) (Current, error) {
	return readCurrent(ctx, db, project, `
		select issue_key, field, nullif(value, 'null'::jsonb), observed_at, coalesce(changed_at, observed_at)
		from legion_current
		where project = $1 and (value <> 'null'::jsonb or field = $2)
	`, project, FieldPhase)
}

// ReadCurrentOf is ReadCurrent of the named issues of project alone, with the project's own rows
// under AdmissionKey: the same rule over the same rows of each issue it names, read through the
// primary key one issue at a time, so a reader that needs a few trees of a large project reads
// their rows and none of the rest (the Legion facts' narrow read, metrics.ReadIssues). Reported
// holds no issue it was not given, whatever the daemon reports of the rest.
func ReadCurrentOf(ctx context.Context, db Queryer, project string, keys []string) (Current, error) {
	return readCurrent(ctx, db, project, `
		select issue_key, field, nullif(value, 'null'::jsonb), observed_at, coalesce(changed_at, observed_at)
		from legion_current
		where project = $1 and issue_key = any($3::text[]) and (value <> 'null'::jsonb or field = $2)
	`, project, FieldPhase, append(slices.Clip(keys), AdmissionKey))
}

// readCurrent runs one of the two reads of legion_current, statement with args, each row an
// issue's field as ReadCurrent states it, and answers what those rows report.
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
			// A `phase` written `null`, which reports its issue and holds no value.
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
