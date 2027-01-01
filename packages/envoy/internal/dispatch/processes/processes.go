// Package processes is the registry of live envoy-dispatch server processes (migration
// 0135): one server_processes row per process that serves requests, written once the process has
// bound its port and before it serves anything, kept alive by a heartbeat, and deleted once its
// HTTP drain has ended. Which rows are live is measured on the database's clock, never a process's
// own, since two hosts' clocks differ by whatever theirs do.
//
// The registry is also where a process refuses to start beside a live process whose signing key
// set does not share its own both ways (Register, ErrKeySetMismatch): a session cookie minted by
// one process is presented to another on the next request, and a key one of them does not hold
// signs that person out. A process with no DISPATCH_SIGNING_KEY signs with a key it minted in its
// own data dir, which no other process holds, so it is refused beside any live peer, and so is a
// pod rolled with a changed secret beside pods that hold only the old one. A refusal stands only
// beside a process that stays live: Register waits up to LiveWindow and one HeartbeatInterval for
// the refusing process to stop heartbeating, so a process restarted after a kill, whose dead row
// still counts as live for up to LiveWindow, starts once that row lapses.
//
// Each row also records what the decisions over the fleet read (migration 20261101030537): the
// document schema numbers the process reads and creates, which the document socket's admission
// takes (docs.Service.authorize), its embedder's identity, and whether it stores files in a bucket;
// and the owner lock protocol it serialises an owner's writers by (migration 20261115100924).
// The database refuses registrations at protocol 0 (migration 20261221082654). The row also
// records whether the process takes the Legion daemons' observations from their state events
// (LegionStateIntake, migration 20261118212431), which the Legion intake reads before it takes a
// project's starting point (EarlierLegionIntake), and the cutoff of a process with an enabled merge
// bot (Instance.MergeableReadSince, migration 20270101033000), which the delivery readers take.
//
// What a build must know of the builds beside it is a column of server_processes, and the question
// ends when the rollback floor passes the release that added the column. Two such facts still have a
// table of their own: server_process_session_recording records whether the process records each use
// of an agent session (SessionRecording), which the start of the key fill waits for, and
// server_process_search_upkeep whether it keeps the search upkeep (Process.SearchUpkeep). admit
// writes each in the statement that writes the process's server_processes row, and deregister and
// prune delete each in the statement that deletes it.
package processes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// The registry's intervals. Variables rather than constants only so this package's serial tests,
// and dispatchd-test's boot under DISPATCH_TEST_PROCESS_HEARTBEAT before anything reads them, can
// shorten them; nothing else sets them. A test of another package runs beside tests that read
// them, so a reader it needs on another window takes the window as a value of its own, as the API
// server's CI reconcile passes route does (ciPassesWithin of package delivery).
var (
	// HeartbeatInterval is how often a registered process stamps its row's heartbeat_at.
	HeartbeatInterval = 5 * time.Second
	// LiveWindow is how recent a heartbeat must be, by the database's now(), for its process to
	// count as live: three heartbeats, so one slow or lost update does not drop a process that
	// still serves.
	LiveWindow = 15 * time.Second
	// PruneAge is how old a heartbeat must be before the prune loop deletes its row: a process
	// that died without deregistering (killed, out of memory, its node lost) leaves its row
	// behind until the next prune.
	PruneAge = 10 * time.Minute
	// PruneInterval is the prune loop's default ticker and lease period (duty.Exclusive).
	// RunPrune uses it with a zero interval. A nonzero interval, which only a test sets (the
	// server's DISPATCH_TEST_LEASE_INTERVAL), replaces both periods, including the first wait.
	PruneInterval = time.Minute
)

const heartbeatTimeout = 2 * time.Second

// LockRegistry takes the registry's lock (advisorystore.ProcessRegistry) in tx until tx ends, a
// wait that lifts the session's default statement_timeout and keeps any bound the transaction set
// of its own, as every registry take that waits does (advisorystore's lockwait.go): the admission
// or the renewal of another process, or the dashboard prune, ahead holds it through its whole
// transaction.
func LockRegistry(ctx context.Context, tx pgx.Tx) error {
	if _, err := advisorystore.LockProcessRegistry().Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock the server process registry: %w", err)
	}
	return nil
}

const pruneLease = "server-processes"

// MembershipChannel is the Postgres channel the registry notifies at the commit of each change of
// its members: a registration, a deregistration and a prune that found a row (migration
// 20261222175300_server_processes_membership_notify), and the rejoin of a lapsed process (renew).
// The heartbeat of a live process changes no member and notifies nothing. It is the wake of a loop
// that reads who the members are (internal/dispatch/startup's announcer).
const MembershipChannel = "dispatch_server_processes"

// ErrKeySetMismatch is Register refusing to start a process beside a live process whose signing
// key set does not share this process's both ways, or a heartbeat refusing to count a process that
// had dropped out of Live as live again beside one (Registration.Lost). The error wraps it and
// names the other process.
var ErrKeySetMismatch = errors.New("this process's signing key set does not match a live server process's")

// ErrNotYet means a prerequisite was absent, so registration wrote nothing and can be retried.
var ErrNotYet = errors.New("this server process is not ready to register")

// Instance is what a process registers: the build it serves, the keys it signs and verifies with,
// and what the decisions over the fleet read (migration 20261101030537); and what no row holds:
// the clock its own timers in the registry run on and the bound of each heartbeat (heartbeatTimeout
// where it is zero).
type Instance struct {
	Commit             string
	DashboardBuild     string
	SigningKeys        []string
	SchemaVersion      int
	SchemaCreatable    int
	EmbedderIdentity   string
	FileStore          bool
	GoingRunShape      int
	MergeableReadSince time.Time
	Clock              clock.Clock
	HeartbeatTimeout   time.Duration
}

// Process is one row of the registry.
type Process struct {
	ID               string
	Commit           string
	DashboardBuild   string
	SigningKeys      []string
	StartedAt        time.Time
	HeartbeatAt      time.Time
	SchemaVersion    int
	SchemaCreatable  int
	EmbedderIdentity string
	FileStore        bool
	SearchUpkeep     bool
}

// PredatesFleetColumns reports whether p is a process of a build that predates the columns migration
// 20261101030537_server_processes_schema added, whose row holds their defaults: no build that
// registers them reads schema version 0. It names such a process where a decision reads it as one
// that registers nothing: the file store's, which counts it as having no bucket (Bucketless,
// cmd/dispatch's bucketlessProcesses). The document socket's admission reads its schema numbers
// as they stand, 0 and 0, so no page creates at or under what it reads and every page is
// read-only while it lives (docs.readSchemaFleet).
func (p Process) PredatesFleetColumns() bool { return p.SchemaVersion == 0 }

// Build names the build p serves: "commit " and its commit, "unstamped" for an unstamped build.
func (p Process) Build() string { return "commit " + cmp.Or(p.Commit, "unstamped") }

const selectLive = `
	select instance::text, commit, dashboard_build, signing_keys, started_at, heartbeat_at,
		schema_version, schema_creatable, embedder_identity, coalesce(file_store, false),
		exists (select from server_process_search_upkeep s where s.instance = server_processes.instance)
	from server_processes
	where heartbeat_at > now() - make_interval(secs => $1)
	order by started_at, instance`

// LegionStateIntake is the Legion state intake this build registers in server_processes
// (legion_state_intake, migration 20261118212431_legion_events; admit): 1, a build that writes the
// Legion observations from each daemon's state events (legion.Intake) and reads a daemon's state
// whole only for a reason it logs. A row at 0, the column's default, is written by a build before
// this one, whose sampler reads each daemon's state whole every minute and writes its rows at its
// own clock. While such a row is in the fleet (EarlierLegionIntake) the intake takes no
// starting point, because that sampler can write over events applied after it.
const LegionStateIntake = 1

const selectEarlierLegionIntake = `
	select exists (
		select from server_processes
		where legion_state_intake = 0
			and heartbeat_at > now() - make_interval(secs => $1))`

// EarlierLegionIntake reports whether a process of a build before LegionStateIntake is in the
// fleet: a server_processes row at legion_state_intake 0 that has heartbeated within
// store.OwnerLockLegacyWindow of the database's now(), the same duration as PruneAge.
// It stops counting when its heartbeat leaves that window or it is deregistered; no prune is needed.
func EarlierLegionIntake(ctx context.Context, pool *store.Pool) (bool, error) {
	var earlier bool
	if err := pool.QueryRow(ctx, selectEarlierLegionIntake, store.OwnerLockLegacyWindow.Seconds()).Scan(&earlier); err != nil {
		return false, fmt.Errorf("read whether a Dispatch process of an earlier build is in the fleet: %w", err)
	}
	return earlier, nil
}

// SessionRecording is what this build registers in server_process_session_recording (admit): 1, each
// use of an agent session is recorded in agent_sessions before the request writes anything. A
// process with no row there is of an earlier build, which records no use.
const SessionRecording = 1

// Live returns the live processes: those whose last heartbeat is within LiveWindow of the
// database's now(), the oldest first.
func Live(ctx context.Context, db store.Queryer) ([]Process, error) {
	rows, err := db.Query(ctx, selectLive, LiveWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the live server processes: %w", err)
	}
	defer rows.Close()
	var live []Process
	for rows.Next() {
		var p Process
		if err := rows.Scan(&p.ID, &p.Commit, &p.DashboardBuild, &p.SigningKeys, &p.StartedAt, &p.HeartbeatAt,
			&p.SchemaVersion, &p.SchemaCreatable, &p.EmbedderIdentity, &p.FileStore, &p.SearchUpkeep); err != nil {
			return nil, fmt.Errorf("read the live server processes: %w", err)
		}
		live = append(live, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live server processes: %w", err)
	}
	return live, nil
}

// EveryLiveServes reports whether every live process (Live) serves commit, comparing each
// process's commit with it as it is: an unstamped build's empty commit is one build with every
// other unstamped one, so a fleet of test binaries or devbox builds serves one build, and a fleet
// that mixes stamped and unstamped processes does not. A step whose effect a process of another
// build would undo or misread waits while this answers false: the check states settler's backlog
// (api's checkStatesSettler.pass), the file text extractor's backlog lane (api's
// RunFileTextExtractor) and the move of the parent pull requests
// (delivery.Reconcile.ReadParentPullRequests).
func EveryLiveServes(ctx context.Context, db store.Queryer, commit string) (bool, error) {
	live, err := Live(ctx, db)
	if err != nil {
		return false, err
	}
	for _, process := range live {
		if process.Commit != commit {
			return false, nil
		}
	}
	return true, nil
}

// LiveDashboardBuilds returns the distinct non-empty dashboard build IDs from Live, in the same
// order. With no live dashboard builds it returns an empty slice, not SQL null when bound.
func LiveDashboardBuilds(ctx context.Context, db store.Queryer) ([]string, error) {
	live, err := Live(ctx, db)
	if err != nil {
		return nil, err
	}
	builds := make([]string, 0, len(live))
	for _, process := range live {
		if process.DashboardBuild != "" && !slices.Contains(builds, process.DashboardBuild) {
			builds = append(builds, process.DashboardBuild)
		}
	}
	return builds, nil
}

// Bucketless returns the live processes (Live) with no bucket: each one started without
// DISPATCH_FILE_STORE_BUCKET, or of a build that predates the fleet columns (PredatesFleetColumns),
// which registers no file_store and so reads as having none. The oldest comes first.
func Bucketless(ctx context.Context, db store.Queryer) ([]Process, error) {
	live, err := Live(ctx, db)
	if err != nil {
		return nil, err
	}
	var bucketless []Process
	for _, process := range live {
		if !process.FileStore {
			bucketless = append(bucketless, process)
		}
	}
	return bucketless, nil
}

// Registration is this process's row in the registry, kept live by a heartbeat until Deregister.
type Registration struct {
	ID       string
	mu       sync.Mutex
	instance Instance
	pool     *pgxpool.Pool
	stop     context.CancelFunc
	stopped  chan struct{}
	lost     chan error
	hooks    registrationHooks
}

// Precondition reads whether admission may proceed in the transaction holding the registry lock.
// It must not take the dashboard asset lock. A false result makes Register return ErrNotYet.
type Precondition func(ctx context.Context, tx pgx.Tx) (bool, error)

// Register records this process and starts its heartbeat. A nil check skips the admission
// prerequisite. If the prerequisite or a named dashboard build is missing, Register returns
// ErrNotYet without recording a process.
//
// If a live process's signing key set does not share this one's, Register records nothing and returns an error wrapping
// ErrKeySetMismatch. Sharing means both ways: the other process's current key (the one its new
// cookies are signed with) is among this process's keys, and this process's current key is among
// the other's, so a cookie either one mints verifies on the other. "K1 K0" beside "K0 K1" shares;
// a process that minted a key of its own beside any other does not.
//
// A refusal stands only beside a process that stays live. A process killed without deregistering
// (SIGKILL, out of memory, its node lost) leaves a row that counts as live for up to LiveWindow
// after its last heartbeat, and a process started in that window with another key set - a dev
// sign-in server restarted after a kill, since its key is minted per process, or a pod replaced
// with a changed secret - would be refused by a process that no longer runs. So Register waits
// (waitForAdmission): a refusal is logged at WARN, naming the refusing process, and the admission
// is tried again every HeartbeatInterval until it is admitted, once the refusing rows have
// lapsed, or until LiveWindow and one HeartbeatInterval have passed since the first refusal, which
// a live process outlasts by heartbeating every HeartbeatInterval: then Register returns that last
// refusal. The caller serves nothing meanwhile, since it serves only once Register returns, and
// ctx ending ends the wait with ctx's error.
//
// Each admission is one transaction under the registry's lock (admit, LockRegistry), so two
// processes booting at once are serialised: the second reads the first's row and is refused if the
// two do not share. A row whose heartbeat is older than LiveWindow is a process gone, and refuses
// nothing; should that process resume, its heartbeat checks its keys against this one before it
// counts as live again (Registration.renew).
//
// The registry's statements, especially the heartbeat, run on a separate pool. Register opens it
// from the configuration the shared pool gives it (store.Pool.RegistryConfig), and Deregister
// closes it. A heartbeat queued behind requests waiting on a writer's lock can run late, and missed
// heartbeats make a process that still serves look gone. Also, cmd/dispatch's
// shutdown decides whether the database has stopped answering from the shared pool's
// connections (store.Pool.Use): a heartbeat timing out there every few seconds hands a connection
// back each time, which reads as a database still answering, and the process would never exit.
func Register(ctx context.Context, pool *store.Pool, instance Instance, check Precondition) (*Registration, error) {
	if len(instance.SigningKeys) == 0 {
		return nil, errors.New("register this server process: it names no signing key")
	}
	config, err := pool.RegistryConfig()
	if err != nil {
		return nil, fmt.Errorf("open the server process registry's pool: %w", err)
	}
	own, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open the server process registry's pool: %w", err)
	}
	id := uuid.NewString()
	clk := cmp.Or[clock.Clock](instance.Clock, clock.Real())
	if err := waitForAdmission(ctx, clk, own, id, instance, check); err != nil {
		own.Close()
		return nil, err
	}
	beating, stop := context.WithCancel(context.Background())
	registration := &Registration{ID: id, instance: instance, pool: own, stop: stop, stopped: make(chan struct{}), lost: make(chan error, 1)}
	go registration.heartbeat(beating, clk)
	return registration, nil
}

func waitForAdmission(ctx context.Context, clk clock.Clock, pool *pgxpool.Pool, id string, instance Instance, check Precondition) error {
	var giveUp time.Time
	logged := ""
	for {
		refusal, err := tryRegister(ctx, pool, id, instance, check)
		if errors.Is(err, ErrNotYet) {
			return err
		}
		if err != nil {
			if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
				return fmt.Errorf("register this server process: %w: %w", ctx.Err(), err)
			}
			return fmt.Errorf("register this server process: %w", err)
		}
		if refusal == nil {
			return nil
		}
		now := clk.Now()
		if giveUp.IsZero() {
			giveUp = now.Add(LiveWindow + HeartbeatInterval)
		}
		if !now.Before(giveUp) {
			return refusal
		}
		if refusal.Error() != logged {
			logged = refusal.Error()
			slog.Warn("dispatch: a live server process refuses this one's signing keys; waiting for its heartbeat to lapse, as a process killed without deregistering lets it, before this one refuses to start",
				"instance", id, "refusal", refusal, "gives_up_in", giveUp.Sub(now).Round(time.Millisecond))
		}
		if err := clk.Sleep(ctx, HeartbeatInterval); err != nil {
			return fmt.Errorf("register this server process: %w", err)
		}
	}
}

func tryRegister(ctx context.Context, pool *pgxpool.Pool, id string, instance Instance, check Precondition) (refusal error, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockRegistry(ctx, tx); err != nil {
		return nil, err
	}
	if check != nil {
		ok, err := check(ctx, tx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotYet
		}
	}
	if refusal, err := admit(ctx, tx, id, instance); refusal != nil || err != nil {
		return refusal, err
	}
	if instance.DashboardBuild != "" {
		tag, err := tx.Exec(ctx, `
			update dashboard_builds b
			set last_started_at = now(),
			    first_started_at = case when last_live_at is null and not exists (
			        select from server_processes p
			        where p.dashboard_build = b.build and p.instance <> $2
			          and p.heartbeat_at > now() - make_interval(secs => $3)
			    ) then now() else first_started_at end
			where b.build = $1`, instance.DashboardBuild, id, LiveWindow.Seconds())
		if err != nil {
			return nil, fmt.Errorf("stamp dashboard build %s's serving start: %w", instance.DashboardBuild, err)
		}
		if tag.RowsAffected() == 0 {
			return nil, ErrNotYet
		}
	}
	return nil, tx.Commit(ctx)
}

func lockInstanceRow(ctx context.Context, tx pgx.Tx, id string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from server_processes where instance = $1 for update`, id)
}

func admit(ctx context.Context, tx pgx.Tx, id string, instance Instance) (refusal error, err error) {
	if err := lockInstanceRow(ctx, tx, id); err != nil {
		return nil, err
	}
	live, err := Live(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, peer := range live {
		if peer.ID == id {
			continue
		}
		if err := keySetsShared(peer, instance.SigningKeys); err != nil {
			return err, nil
		}
	}
	var mergeableReadSince *time.Time
	if !instance.MergeableReadSince.IsZero() {
		mergeableReadSince = &instance.MergeableReadSince
	}
	if _, err := tx.Exec(ctx, `
		with registered as (
			insert into server_processes (instance, commit, dashboard_build, signing_keys,
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
				legion_state_intake, going_run_shape, mergeable_read_since)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, nullif($11::integer, 0), $12)
			on conflict (instance) do update set heartbeat_at = now(), mergeable_read_since = excluded.mergeable_read_since
			returning instance
		), recording as (
			insert into server_process_session_recording (instance, session_recording)
			select instance, $13::bigint from registered
			on conflict (instance) do nothing
		)
		insert into server_process_search_upkeep (instance)
		select instance from registered
		on conflict (instance) do nothing`,
		id, instance.Commit, instance.DashboardBuild, instance.SigningKeys,
		instance.SchemaVersion, instance.SchemaCreatable, instance.EmbedderIdentity, instance.FileStore,
		store.OwnerLockProtocol, LegionStateIntake, instance.GoingRunShape, mergeableReadSince, SessionRecording); err != nil {
		return nil, err
	}
	return nil, nil
}

const rotationAdvice = "give every server process the same DISPATCH_SIGNING_KEY (a process started without one " +
	"signs with a key of its own from its data dir, which no other process holds); to rotate the key, first add " +
	"the new key second to every process's setting and roll them all, then move it first and roll again"

func keySetsShared(peer Process, mine []string) error {
	if len(peer.SigningKeys) == 0 || !slices.Contains(mine, peer.SigningKeys[0]) {
		return fmt.Errorf("%w: live server process %s (%s) signs its cookies with a key this process does not hold: %s",
			ErrKeySetMismatch, peer.ID, describe(peer), rotationAdvice)
	}
	if !slices.Contains(peer.SigningKeys, mine[0]) {
		return fmt.Errorf("%w: live server process %s (%s) does not hold the key this process would sign its cookies with: %s",
			ErrKeySetMismatch, peer.ID, describe(peer), rotationAdvice)
	}
	return nil
}

func describe(peer Process) string {
	return fmt.Sprintf("%s, started %s", peer.Build(), peer.StartedAt.UTC().Format(time.RFC3339))
}

func (r *Registration) heartbeat(ctx context.Context, clk clock.Clock) {
	defer close(r.stopped)
	ticks := clock.NewTicker(clk, HeartbeatInterval, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			if refusal := r.beat(ctx); refusal != nil {
				r.lost <- refusal
				return
			}
			ticks.Next()
		}
	}
}

// Lost delivers, at most once, the error wrapping ErrKeySetMismatch with which a heartbeat refused
// to count this process as live again beside a live process whose key set it does not share
// (beat). The heartbeat has stopped by then and recorded nothing: the process no longer counts as
// live, and must stop serving, since each of the two would refuse the cookies the other mints.
func (r *Registration) Lost() <-chan error { return r.lost }

// PoolStat reports the connection counts of the registry's own one-connection pool, or nil on a
// nil or zero Registration.
func (r *Registration) PoolStat() *pgxpool.Stat {
	if r == nil || r.pool == nil {
		return nil
	}
	return r.pool.Stat()
}

func (r *Registration) beat(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(r.instance.HeartbeatTimeout, heartbeatTimeout))
	defer cancel()
	refusal, err := r.renew(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.Error("dispatch: server process heartbeat", "instance", r.ID, "error", err)
		}
		return nil
	}
	return refusal
}

func (r *Registration) renew(ctx context.Context) (refusal error, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockRegistry(ctx, tx); err != nil {
		return nil, err
	}
	var live bool
	err = tx.QueryRow(ctx, `
		select heartbeat_at > clock_timestamp() - make_interval(secs => $2)
		from server_processes where instance = $1`, r.ID, LiveWindow.Seconds()).Scan(&live)
	gone := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !gone {
		return nil, err
	}
	if live {
		if _, err := tx.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1`, r.ID); err != nil {
			return nil, err
		}
		return nil, tx.Commit(ctx)
	}
	r.mu.Lock()
	instance := r.instance
	r.mu.Unlock()
	refusal, err = admit(ctx, tx, r.ID, instance)
	if err != nil {
		return nil, err
	}
	if refusal != nil {
		return fmt.Errorf("this server process's heartbeat lapsed, and it cannot count as live again: %w", refusal), nil
	}
	if !gone {
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MembershipChannel); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	row := "lapsed"
	if gone {
		row = "gone"
	}
	slog.Warn("dispatch: this server process's heartbeat had lapsed; it shares its signing keys with every live server process and rejoined the registry",
		"instance", r.ID, "row", row)
	return nil, nil
}

// RefreshSchema writes the document schema numbers current answers - the version this process
// reads and the highest since among the elements it may create, as pmdoc.SchemaVersion and
// pmdoc.SchemaCreatable count them - into this process's row, where they differ from what it holds.
// The row is written once at Register, and a reinstall of the store's schema can move either
// number while the process runs: a type migration the store takes, at or below this build's
// version, moves the version it installs, and a type the store adds or retires moves what it may
// create. Every process's document socket admission reads the rows (docs.readSchemaFleet), this
// process's own among them, so the server refreshes the row on each reinstall that moved the
// schema, before it closes its document sockets, and the reconnects are admitted against the
// numbers it serves now. current is called under the registration's lock, so of two refreshes
// that race the one that read last writes last.
//
// The registry's pool holds one connection, and this takes it before r.mu, which is the order
// renew takes the two: renew begins its transaction on that connection and only then reads
// r.instance under r.mu, so a refresh holding r.mu while it waited for the connection would
// wait on a heartbeat that waits on it. Both waits would then run out - the heartbeat at
// heartbeatTimeout, holding the registry's advisory lock all the while, so every other process
// misses a beat - and the numbers this writes would stay stale until the next switch.
func (r *Registration) RefreshSchema(ctx context.Context, current func() (version, creatable int)) error {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("refresh this server process's schema numbers: %w", err)
	}
	defer conn.Release()
	r.mu.Lock()
	defer r.mu.Unlock()
	version, creatable := current()
	if version == r.instance.SchemaVersion && creatable == r.instance.SchemaCreatable {
		return nil
	}
	if _, err := conn.Exec(ctx, `
		update server_processes set schema_version = $2, schema_creatable = $3 where instance = $1`,
		r.ID, version, creatable); err != nil {
		return fmt.Errorf("refresh this server process's schema numbers: %w", err)
	}
	r.instance.SchemaVersion, r.instance.SchemaCreatable = version, creatable
	return nil
}

// Deregister stops the heartbeat, deletes the process's row and, with it, its registration
// rows (deregister) and closes the registry's pool. It is called once the process's HTTP drain has
// ended, and at most once. Only the testhooks build has a registration that also notifies on the
// delete (deregistration_testhooks.go).
func (r *Registration) Deregister(ctx context.Context) error {
	r.stop()
	<-r.stopped
	defer r.pool.Close()
	if err := r.deleteRow(ctx); err != nil {
		return fmt.Errorf("deregister server process %s: %w", r.ID, err)
	}
	return nil
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func deregister(ctx context.Context, db execer, id string) error {
	_, err := db.Exec(ctx, deregisterStatement, id)
	return err
}

const deregisterStatement = `
	with removed as (
		delete from server_processes where instance = $1
		returning instance
	), recording as (
		delete from server_process_session_recording s using removed where s.instance = removed.instance
	)
	delete from server_process_search_upkeep s using removed where s.instance = removed.instance`

// RunPrune deletes, every interval until ctx ends, the rows whose heartbeat is older than
// PruneAge by the database's clock, with their registration rows (pruneStatement): what
// processes that died without deregistering left behind. A zero interval uses PruneInterval.
// Each pass runs under pruneLease, so one process prunes per period however many serve the
// database. The ticks are duty.RunLeased's, a ticker's: the first one interval after the call,
// then one each interval; the first tick a pass overran comes at once with the moment it was due,
// and only the ones after it are dropped.
func RunPrune(ctx context.Context, pool *store.Pool, leases duty.Leases, interval time.Duration) {
	runPruneOn(ctx, pool, leases, clock.Real(), interval)
}

func runPruneOn(ctx context.Context, pool *store.Pool, leases duty.Leases, clk clock.Clock, interval time.Duration) {
	interval = cmp.Or(interval, PruneInterval)
	duty.RunLeasedOn(ctx, clk, nil, leases, pruneLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pruned, err := prune(ctx, pool)
		if err != nil {
			slog.Warn("dispatch: prune the server process registry", "error", err)
		} else if pruned > 0 {
			slog.Info("dispatch: pruned server processes gone without deregistering", "rows", pruned)
		}
	})
}

const pruneStatement = `
	with pruned as (
		delete from server_processes where heartbeat_at < now() - make_interval(secs => $1)
		returning instance
	), recording as (
		delete from server_process_session_recording s using pruned where s.instance = pruned.instance
	), upkeep as (
		delete from server_process_search_upkeep s using pruned where s.instance = pruned.instance
	)
	select count(*) from pruned`

func prune(ctx context.Context, db store.Queryer) (int64, error) {
	var pruned int64
	if err := db.QueryRow(ctx, pruneStatement, PruneAge.Seconds()).Scan(&pruned); err != nil {
		return 0, err
	}
	return pruned, nil
}
