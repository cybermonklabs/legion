package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Settings is one project's Legion setting: the address of the daemon Dispatch reads that project's
// state from where the daemon answers no snapshot request over the bus (ReadSource). RetiredAt is
// when the daemon's first good snapshot answer retired the address (recordWhole), nil for an
// address still typed (retiredAtColumn): a retired address is still the project's read source, and
// a reader tells the two apart by it. It is no member of the routes' answer, whose readers decide
// what a retired address answers.
type Settings struct {
	Project   string      `json:"project"`
	StateURL  string      `json:"state_url"`
	CreatedBy model.Actor `json:"created_by"`
	UpdatedAt time.Time   `json:"updated_at"`
	RetiredAt *time.Time  `json:"-"`
}

// retiredAtColumn is legion_settings.retired_at as every reader of the retirement reads it, its
// columns unqualified: when a good snapshot read retired the address, and null for an address
// still typed. A retirement keeps the updated_at of the row it retired (retired_updated_at,
// retireAddress), and the row counts as retired only while updated_at still equals it. A write of
// this release clears both columns, but a write of the release before it, which serves the same
// database while a release rolls and after a rollback, moves state_url and updated_at alone, and
// dates updated_at at its transaction's start, which can be before a retirement that committed
// while it waited for the row. So the rule compares the two values for equality, never their
// order: such a write types the address again, unless its transaction began in the same
// microsecond as the write whose updated_at the retirement kept, which leaves the row retired.
// Each select of a setting or a read source reads the column through it, and retireAddress
// retires where it is null.
const retiredAtColumn = `case when updated_at = retired_updated_at then retired_at end`

// settingsColumns is the legion_settings select list scanSettings reads, in scan order; every
// query that returns a setting selects exactly this.
const settingsColumns = `project, state_url, created_by, updated_at, ` + retiredAtColumn

// ErrNoSettings is "Dispatch reads no Legion daemon of this project" (ReadSourceOf): it has no
// address, typed or retired, and no good snapshot read of its daemon has been recorded since it
// was created or since a delete forgot its daemon (DeleteSettings). The board has nothing to show,
// and an issue's own Legion read answers `configured` false rather than refusing
// (api/legion_issue.go). GetSettings answers it for a project with no address.
var ErrNoSettings = errors.New("this project has no Legion daemon configured")

// BusIdentity is the daemon the cursor of a project with no address follows once a good read has
// read it (legion_event_cursors.state_url): whichever daemon answers the project's snapshot request
// over the bus (fetchSnapshot). It is no URL, and a setting holds only an absolute http(s) URL
// (api/settings_legion.go, legionStateURL), so no write of the setting names it.
const BusIdentity = "bus"

// ReadsDaemonOf is the SQL condition that Dispatch reads a Legion daemon of the project whose key
// key evaluates to: the project has an address, typed or retired (its legion_settings row), or its
// cursor follows BusIdentity with the store a good read gave it. Every reader of what the intake
// records decides a project's membership by it, written into its own statement: ReadSourceOf for
// one project, ListAdmissionBlocks for every project, and legionfacts' legionProjectsQuery for
// the projects it computes. key is a parameter or a column qualified by the caller's own alias,
// never by one of the condition's own (daemon_setting, daemon_cursor). Each table is keyed by
// project alone, so each probe reads at most one row through its primary key, and the cursor is
// read only for a project with no setting, since coalesce stops at its first answer.
func ReadsDaemonOf(key string) string {
	return `coalesce((select true from legion_settings daemon_setting where daemon_setting.project = ` + key + `),` +
		` (select true from legion_event_cursors daemon_cursor where daemon_cursor.project = ` + key +
		` and daemon_cursor.state_url = '` + BusIdentity + `' and daemon_cursor.state_id is not null), false)`
}

// ReadSource is where Dispatch reads one project's daemon from (readSource, ReadSourceOf): the
// project's address, the URL of its legion_settings row, typed or retired, or none. A whole read
// asks the daemon for a snapshot over the bus first and reads the address over HTTP only where no
// daemon accepts the request (fetchSnapshot), so a retired address is still the read's fallback,
// for a daemon rolled back to a release that answers no request. What the project's cursor follows
// from a good read on is Identity.
type ReadSource struct {
	Project string
	// StateURL is the project's address, typed or retired, and "" where it has none. RetiredAt is
	// when a good snapshot read retired it (Settings.RetiredAt), nil for a typed address and for
	// none.
	StateURL  string
	RetiredAt *time.Time
}

// Identity is the daemon the project's cursor follows from a good read of the source on (cursor.follows):
// its address where it has one, typed or retired, and BusIdentity where it has none. A retired
// address is the identity as a typed one is, so the retirement moves no cursor and resets nothing.
func (s ReadSource) Identity() string {
	if s.StateURL == "" {
		return BusIdentity
	}
	return s.StateURL
}

// typed reports whether the project's address is typed and not retired: the address a good
// snapshot read retires (recordWhole), and that a boot of the project's daemon and each take-over
// read the daemon whole for (ReadReasonAddress), so the address retires at the daemon's first good
// snapshot answer.
func (s ReadSource) typed() bool {
	return s.StateURL != "" && s.RetiredAt == nil
}

// The project's read-source lock is a transaction advisory lock, two keys: a hash of
// 'legion-read-source' and a hash of the project's key. A write of the project's setting takes it
// alone (lockReadSourceWrite) before it reads the row it writes (PutSettings, DeleteSettings), and
// each transaction that decides what it writes from the project's read source takes it shared
// before it reads that source (readSource where locked is set: applyBatch, judgeCrowded,
// recordWhole), so the two take turns whatever rows the project has. Each reads the source the
// other committed, never one a write commits while it waits on another lock. A project with no
// address has no legion_settings row a write could lock, and one with no cursor yet no cursor row
// either (lockCursor's insert), so the rows' own locks cannot order them. Shared, it orders no
// two applies of one project, which take turns on the cursor row. The lock of the address's row
// (`for share`) stays beside it for a write of an earlier build, which takes no such lock. The
// record of a good read over the bus of a project with an address, which may retire that address
// and so write its row, a late answer's record among them, takes the lock alone first
// (lockRecord). Two projects whose keys hash alike take turns needlessly, and nothing else.
const (
	lockReadSourceShared = `select pg_advisory_xact_lock_shared(hashtext('legion-read-source'), hashtext($1))`
	lockReadSourceWrite  = `select pg_advisory_xact_lock(hashtext('legion-read-source'), hashtext($1))`
)

// takeReadSourceLock takes project's read-source lock through db, the transaction that holds it
// until it ends: lock is lockReadSourceShared or lockReadSourceWrite.
func takeReadSourceLock(ctx context.Context, db store.Queryer, lock, project string) error {
	if err := db.QueryRow(ctx, lock, project).Scan(nil); err != nil {
		return fmt.Errorf("take the Legion read-source lock of %s: %w", project, err)
	}
	return nil
}

// readSourceStatement is the one statement that reads the read source of project $1 (readSource,
// ReadSourceOf): the URL of its address and when the address retired (retiredAtColumn), both null
// for a project with no address, then each of columns, and no row for a key that is no Dispatch
// project. lock is the row lock the address's row is read under, or "" for none.
func readSourceStatement(lock string, columns ...string) string {
	selected := `select s.state_url, s.retired_at`
	for _, column := range columns {
		selected += `, ` + column
	}
	return selected + `
		from projects p
		left join lateral (select state_url, ` + retiredAtColumn + ` as retired_at from legion_settings where project = p.key` + lock + `) s on true
		where p.key = $1`
}

// The three statements of readSourceStatement, each built once: readSource's, with the address's
// row read under no lock and `for share`, and ReadSourceOf's, which selects ReadsDaemonOf too.
var (
	readSourceQuery       = readSourceStatement("")
	readSourceLockedQuery = readSourceStatement(" for share")
	readSourceOfQuery     = readSourceStatement("", ReadsDaemonOf("p.key"))
)

// readSource reads project's read source through db, the pool or a transaction, and reports
// whether project is a Dispatch project at all (found): every legion table references
// projects(key), so a key that is none is given no row. Inside a transaction, where locked is set,
// it takes the project's read-source lock shared first (lockReadSourceShared), and the address's
// row `for share`. readPosition reads the cursor beside it; a reader of what the intake records
// reads the source through ReadSourceOf, by the same statement (readSourceStatement).
func readSource(ctx context.Context, db store.Queryer, project string, locked bool) (source ReadSource, found bool, err error) {
	query := readSourceQuery
	if locked {
		if err := takeReadSourceLock(ctx, db, lockReadSourceShared, project); err != nil {
			return ReadSource{}, false, err
		}
		query = readSourceLockedQuery
	}
	var stateURL *string
	err = db.QueryRow(ctx, query, project).Scan(&stateURL, &source.RetiredAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ReadSource{}, false, nil
	case err != nil:
		return ReadSource{}, false, fmt.Errorf("read the Legion read source of %s: %w", project, err)
	}
	source.Project = project
	if stateURL != nil {
		source.StateURL = *stateURL
	}
	return source, true, nil
}

// ReadSourceOf is project's read source for a reader of what the intake records: the board and its
// live view, an issue's Legion read, the pull-request closer and the rest. A project is configured
// where Dispatch reads a daemon of it (ReadsDaemonOf): it has an address, typed or retired, or its
// cursor follows BusIdentity with the store a good read gave it. A project with neither, of whose
// daemon no good snapshot read has been recorded since it was created or since a delete forgot its
// daemon, answers ErrNoSettings, and so does a key that is no Dispatch project. It reads the
// address and the condition in one statement (readSourceStatement), so the two answer the same
// moment. db is the pool, or a transaction a reader holds open so its other reads answer the same
// moment.
func ReadSourceOf(ctx context.Context, db store.Queryer, project string) (ReadSource, error) {
	source := ReadSource{Project: project}
	var stateURL *string
	var reads bool
	err := db.QueryRow(ctx, readSourceOfQuery, project).Scan(&stateURL, &source.RetiredAt, &reads)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !reads:
		return ReadSource{}, ErrNoSettings
	case err != nil:
		return ReadSource{}, fmt.Errorf("read the Legion read source of %s: %w", project, err)
	}
	if stateURL != nil {
		source.StateURL = *stateURL
	}
	return source, nil
}

// readSourceProjects is the key of every project whose starting point a take-over and a write's
// wake queue (Intake.queueStartingPoints): each project with an address, typed or retired, and each
// whose cursor follows BusIdentity, recorded from a snapshot or owing the read that would record
// it. A project with neither has nothing the read rule owes it: its next message makes its starting
// read.
func readSourceProjects(ctx context.Context, db store.Queryer) ([]string, error) {
	rows, err := db.Query(ctx, `
		select project from legion_settings
		union
		select project from legion_event_cursors where state_url = $1
		order by project
	`, BusIdentity)
	if err != nil {
		return nil, fmt.Errorf("read the projects of a Legion read source: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects of a Legion read source: %w", err)
	}
	return projects, nil
}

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
// immediately before it draws its ids, and holds to its commit (QueueLockObservations): a whole
// read's (recordObservations), a batch of state events' (recordEvents) and a seeded history's
// (legiontest's seeding.write). It is the change log's lock in shape (delivery's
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
// the transaction the batch is sent in.
func QueueLockObservations(batch *pgx.Batch) {
	store.QueueExec(batch, "take the Legion observations' lock", `select pg_advisory_xact_lock($1, 0)`, ObservationsLockKey)
}

// insertObservations runs insert, a statement that inserts into legion_observations, in tx under
// the observations' lock (QueueLockObservations), the two in one round trip, and answers how many
// rows it inserted.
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

// scanSettings decodes one settingsColumns row.
func scanSettings(row pgx.Row) (Settings, error) {
	var settings Settings
	var createdBy []byte
	if err := row.Scan(&settings.Project, &settings.StateURL, &createdBy, &settings.UpdatedAt, &settings.RetiredAt); err != nil {
		return Settings{}, err
	}
	if err := json.Unmarshal(createdBy, &settings.CreatedBy); err != nil {
		return Settings{}, fmt.Errorf("decode the Legion setting's author: %w", err)
	}
	return settings, nil
}

// GetSettings is one project's setting, typed or retired (Settings.RetiredAt), or ErrNoSettings
// when it has none.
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

// PutSettings sets the address a project's daemon is read from where it answers no snapshot
// request, and answers the row as it stands. A write names the address again: it clears the
// retirement of the address it replaces (writeSetting). created_by is the actor that first set the
// project's setting: a later write changes the URL and the time and keeps it.
//
// In the same transaction the write resets the project's cursor, or leaves it where it stands and
// owes the read of the address it names again (settingWritten), by the rule resetCursor holds
// whole, which says too when the intake then reads the daemon whole. It takes the project's
// read-source lock first (lockReadSourceWrite), so it takes turns with each write of the project's
// observations, and with each other write of the setting. It reads the URL the setting named
// before it under a lock of its row (writeSetting), a new setting's included, so two writes of one
// project, one of an earlier build among them, take turns and each compares its URL with the one
// the write before it left. A project with no address before the write had the bus as its source
// (BusIdentity).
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
	if err := takeReadSourceLock(ctx, tx, lockReadSourceWrite, project); err != nil {
		return Settings{}, err
	}
	settings, before, err := writeSetting(ctx, tx, project, stateURL, createdBy)
	if err != nil {
		return Settings{}, err
	}
	if before == "" {
		before = BusIdentity
	}
	if err := settingWritten(ctx, tx, project, before, stateURL); err != nil {
		return Settings{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Settings{}, fmt.Errorf("commit the Legion setting of %s: %w", project, err)
	}
	return settings, nil
}

// writeSetting writes project's setting naming stateURL inside tx, typed (retired_at and
// retired_updated_at null: retiredAtColumn), and answers the row as it stands and before, the URL
// the setting named before the write, "" for a new setting. It reads before under the lock of the
// setting's row (`for update`), and writes the row while it holds that lock. A project with no
// setting has no row to lock, so the write inserts one and holds the lock of the row it inserted.
// Where another transaction inserted the row meanwhile, the insert waits for it and does nothing,
// and writeSetting reads that row again under its lock. So no write takes a setting another write
// left as new: two first writes of one URL take turns, and the second finds the URL the first
// wrote.
func writeSetting(ctx context.Context, tx pgx.Tx, project, stateURL string, createdBy []byte) (Settings, string, error) {
	for {
		var before string
		err := tx.QueryRow(ctx, `select state_url from legion_settings where project = $1 for update`, project).Scan(&before)
		if err == nil {
			settings, err := scanSettings(tx.QueryRow(ctx, `
				update legion_settings set state_url = $2, updated_at = now(), retired_at = null, retired_updated_at = null where project = $1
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

// DeleteSettings forgets project's daemon, and reports whether it had one to forget: an address,
// typed or retired, which it deletes, or a cursor that follows the bus (BusIdentity), recorded from
// a snapshot or still owing its starting read. Either way it resets the project's cursor in the
// same transaction to follow no daemon (settingWritten), by the rule resetCursor and cursor.reset
// hold whole: the project's source is the bus from then on, and its next state message makes a
// starting read over the bus, so a project whose daemon answers the snapshot request is recorded
// again at its daemon's first good snapshot answer, with no write, and one whose daemon's release
// answers no request is read no more until an address is named again. The project's reads and
// observations stay: they are what was observed. It takes the project's read-source lock first,
// as a write does (PutSettings), and deletes the row under the row's lock.
func DeleteSettings(ctx context.Context, pool *store.Pool, project string) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("open the transaction of the Legion setting of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := takeReadSourceLock(ctx, tx, lockReadSourceWrite, project); err != nil {
		return false, err
	}
	var before string
	err = tx.QueryRow(ctx, `delete from legion_settings where project = $1 returning state_url`, project).Scan(&before)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		var follows bool
		if err := tx.QueryRow(ctx, `
			select exists (select from legion_event_cursors where project = $1 and state_url = $2)
		`, project, BusIdentity).Scan(&follows); err != nil {
			return false, fmt.Errorf("read whether the Legion cursor of %s follows the bus: %w", project, err)
		}
		if !follows {
			return false, nil
		}
		before = BusIdentity
	case err != nil:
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

// settingWritten is what every write of project's setting, a delete included, does in its own
// transaction, before being the daemon the project's read source named before the write (its
// address, or BusIdentity where it had none: ReadSource.Identity) and stateURL the address the
// write names, "" for a delete. It resets the project's cursor, or leaves it where it stands and
// owes the read of the address a write of the same address names (resetCursor), by the rule that
// resetCursor and cursor.reset hold whole, and notifies SettingsChannel, which reaches the intake
// at the write's commit (Intake.SettingsChanged).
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

// retireAddress retires project's typed address inside tx, the transaction of the good snapshot
// read that retires it (recordWhole), which holds the project's read-source lock alone
// (lockRecord), and reports whether it retired one: an address a read retired since the setting's
// last write is left as it is (retiredAtColumn). One statement writes retired_at, the time of the
// retirement, and retired_updated_at, the updated_at of the row it retires, so the address reads
// retired from its commit on, until a write types it again (retiredAtColumn): a write of this
// release clears both columns, and one of the release before it moves updated_at to its
// transaction's start, which differs from the value the retirement kept unless that transaction
// began in the same microsecond as the write whose updated_at the retirement kept. The row stays,
// so the address is still the project's identity and its read's fallback (ReadSource).
func retireAddress(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		update legion_settings set retired_at = now(), retired_updated_at = updated_at where project = $1 and `+retiredAtColumn+` is null
	`, project)
	if err != nil {
		return false, fmt.Errorf("retire the typed Legion address of %s: %w", project, err)
	}
	return tag.RowsAffected() == 1, nil
}

// recordRead is the step every whole read's record takes inside its transaction (recordWhole):
// the read's observations where it observed them and observe is set (recordObservations), its
// legion_reads row of kind `read` at the read's time, naming reason, its failure and its size
// (readBytes), and its announcement on StateChannel (NotifyRead). It answers how many observations
// it wrote. A read that leaves the cursor where it stands records none: they wait pending until
// the events reach the read's sequence (cursor.keeps, keepPending).
//
// The board's header reads the newest legion_reads row as the last read, and its columns read the
// newest observations, so the two commit together or not at all: a read whose observations
// Postgres refuses leaves no row saying it succeeded over data it did not store.
func recordRead(ctx context.Context, tx pgx.Tx, project, reason string, read *wholeRead, observe bool) (written int64, err error) {
	if read.observed && observe {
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

// lastMoveDelivered reports whether project's cursor last moved by a message the stream delivered:
// of its legion_reads rows of kind events and its good reads, the newest by insertion order (id) is
// of kind events and was written within ReadRetention. Each message that moves the cursor writes
// such a row in the transaction that moves it (takeMessage), and each good whole read one of kind
// read (recordRead), both under the cursor's lock, so id orders the moves. read_at does not: a
// batch's is the daemon's clock and a read's Dispatch's. A newer good read, one that kept the
// cursor included, answers false, and so does a batch written before ReadRetention, though
// PruneReads keeps a project's newest row whatever its age.
func lastMoveDelivered(ctx context.Context, db store.Queryer, project string) (bool, error) {
	var delivered bool
	err := db.QueryRow(ctx, `
		select kind = $2 and recorded_at > now() - $3::interval
		from legion_reads
		where project = $1 and (kind = $2 or ok)
		order by id desc
		limit 1
	`, project, readKindEvents, ReadRetention).Scan(&delivered)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read how the Legion cursor of %s last moved: %w", project, err)
	}
	return delivered, nil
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
// two Dispatch writes last is the newest. The read's own legion_reads row keeps the read's time.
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
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select $1, coalesce(found.issue_key, newest.issue_key), coalesce(found.field, newest.field),
			coalesce(found.value, 'null'::jsonb), moment.at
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

// pendingObservation is one observation as legion_pending_observations holds it, in the JSON array
// of its observations column: the issue key, the field and the value as legion_observations holds
// it.
type pendingObservation struct {
	IssueKey string          `json:"issue_key"`
	Field    string          `json:"field"`
	Value    json.RawMessage `json:"value"`
}

// pendingRead is the snapshot of a read that left the cursor where it stood (cursor.keeps), kept in
// legion_pending_observations for the events the stream still holds before it: the store it was
// taken in, its state sequence, the read's time and its observations.
type pendingRead struct {
	stateID      string
	seq          int64
	at           time.Time
	observations []Observation
}

// keepPending writes read's snapshot as project's pending one inside tx, the transaction of the
// read's record (recordWhole), over the one a read before it kept: read is a good read that left
// the cursor where it stood (cursor.keeps), at a stateSeq above the cursor's. The batch that moves
// the cursor to that sequence or past it records the observations after the events before them
// (takePending, applyBatch).
func keepPending(ctx context.Context, tx pgx.Tx, project string, read *wholeRead) error {
	pending := make([]pendingObservation, len(read.observations))
	for index, observation := range read.observations {
		pending[index] = pendingObservation(observation)
	}
	encoded, err := json.Marshal(pending)
	if err != nil {
		return fmt.Errorf("encode the pending Legion observations of %s: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into legion_pending_observations (project, state_id, seq, read_at, observations)
		values ($1, $2, $3, $4, $5::jsonb)
		on conflict (project) do update set state_id = excluded.state_id, seq = excluded.seq,
			read_at = excluded.read_at, observations = excluded.observations
	`, project, *read.stateID, *read.stateSeq, read.at, string(encoded)); err != nil {
		return fmt.Errorf("keep the pending Legion observations of %s: %w", project, err)
	}
	return nil
}

// takePending deletes project's pending snapshot inside tx where its sequence is at or below
// through, the sequence the batch of tx moves the cursor to (applyBatch), and answers it, or nil
// where the project has none or one above through, which stays for a later batch. The caller
// records what it answers or drops it, and either way the row is gone: a batch that reaches the
// snapshot's sequence is the last that can record it.
func takePending(ctx context.Context, tx pgx.Tx, project string, through int64) (*pendingRead, error) {
	var pending pendingRead
	var encoded []byte
	err := tx.QueryRow(ctx, `
		delete from legion_pending_observations where project = $1 and seq <= $2
		returning state_id, seq, read_at, observations
	`, project, through).Scan(&pending.stateID, &pending.seq, &pending.at, &encoded)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("take the pending Legion observations of %s: %w", project, err)
	}
	var observations []pendingObservation
	if err := json.Unmarshal(encoded, &observations); err != nil {
		return nil, fmt.Errorf("decode the pending Legion observations of %s: %w", project, err)
	}
	pending.observations = make([]Observation, len(observations))
	for index, observation := range observations {
		pending.observations[index] = Observation(observation)
	}
	return &pending, nil
}

// dropPending deletes project's pending snapshot inside tx, unrecorded: a later good read
// supersedes it (recordWhole), and a reset of the cursor ends what it waited for (resetCursor).
func dropPending(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, `delete from legion_pending_observations where project = $1`, project); err != nil {
		return fmt.Errorf("drop the pending Legion observations of %s: %w", project, err)
	}
	return nil
}

// Newest is one field's newest value, never `null`, and when Dispatch recorded it: when the
// field took that value, since a row is written only where a value moved.
type Newest struct {
	Observation
	ObservedAt time.Time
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

// ListAdmissionBlocks reads every project Dispatch reads a daemon of (ReadsDaemonOf), by key, and
// only their admission rows: each project with an address, typed or retired, and each with none of
// whose daemon a good snapshot read has been recorded since it was created or since a delete forgot
// its daemon.
func ListAdmissionBlocks(ctx context.Context, db Queryer) ([]AdmissionBlock, error) {
	rows, err := db.Query(ctx, listAdmissionBlocksQuery, AdmissionKey, FieldAdmission)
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

// listAdmissionBlocksQuery is ListAdmissionBlocks' read ($1: AdmissionKey; $2: FieldAdmission).
var listAdmissionBlocksQuery = `
	select p.key, c.value, c.observed_at
	from projects p
	left join legion_current c on c.project = p.key
		and c.issue_key = $1 and c.field = $2 and c.value <> 'null'::jsonb
	where ` + ReadsDaemonOf("p.key") + `
	order by p.key`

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
// an issue that is in its state, or that Dispatch observed a phase of: an issue with a field whose
// newest row holds a value, which is the newest good read carrying it or a state event giving it
// one, or with a `phase` row at all.
// Neither a whole read nor a state event writes a first `null`, so a field that has a row was once
// given a value, and an issue that left the daemon's state keeps its `phase` row, written `null`
// when it left: it stays a Legion issue, so a child of it climbs through it to the tree above,
// while it carries no card and no tree, since its `tree` was written `null` with the rest. The
// rows under AdmissionKey belong to no issue — the admission block and the daemon's settings —
// so they report nothing.
func ReadCurrent(ctx context.Context, db Queryer, project string) (Current, error) {
	rows, err := db.Query(ctx, `
		select issue_key, field, nullif(value, 'null'::jsonb), observed_at
		from legion_current
		where project = $1 and (value <> 'null'::jsonb or field = $2)
	`, project, FieldPhase)
	if err != nil {
		return Current{}, fmt.Errorf("read the current Legion state of %s: %w", project, err)
	}
	defer rows.Close()
	current := Current{Reported: map[string]string{}}
	for rows.Next() {
		var one Newest
		var value []byte
		if err := rows.Scan(&one.IssueKey, &one.Field, &value, &one.ObservedAt); err != nil {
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
