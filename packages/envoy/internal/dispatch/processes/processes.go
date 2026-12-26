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
)

var (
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

const registryLock int64 = 0x4450524F43524547

func LockRegistry(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
		return fmt.Errorf("lock the server process registry: %w", err)
	}
	return nil
}

const pruneLease = "server-processes"

const MembershipChannel = "dispatch_server_processes"

var ErrKeySetMismatch = errors.New("this process's signing key set does not match a live server process's")

var ErrNotYet = errors.New("this server process is not ready to register")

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
}

type Process struct {
	ID                     string
	Commit                 string
	DashboardBuild         string
	SigningKeys            []string
	StartedAt              time.Time
	HeartbeatAt            time.Time
	SchemaVersion          int
	SchemaCreatable        int
	EmbedderIdentity       string
	FileStore              bool
	KeywordSpecVectors     int
	ExcerptsOwedByDocument bool
	SearchUpkeep           bool
}

func (p Process) PredatesFleetColumns() bool { return p.SchemaVersion == 0 }

func (p Process) Build() string { return "commit " + cmp.Or(p.Commit, "unstamped") }

const selectLive = `
	select instance::text, commit, dashboard_build, signing_keys, started_at, heartbeat_at,
		schema_version, schema_creatable, embedder_identity, coalesce(file_store, false),
		coalesce((select k.keyword_spec_vectors from server_process_keyword_spec_vectors k where k.instance = server_processes.instance), 0),
		exists (select from server_process_excerpts_owed_by_document e where e.instance = server_processes.instance),
		exists (select from server_process_search_upkeep s where s.instance = server_processes.instance)
	from server_processes
	where heartbeat_at > now() - make_interval(secs => $1)
	order by started_at, instance`

const LegionStateIntake = 1

const VersionForms = 2

const selectEarlierLegionIntake = `
	select exists (
		select from server_processes
		where legion_state_intake = 0
			and heartbeat_at > now() - make_interval(secs => $1))`

func EarlierLegionIntake(ctx context.Context, pool *store.Pool) (bool, error) {
	return earlierInFleet(ctx, pool, selectEarlierLegionIntake, "read whether a Dispatch process of an earlier build is in the fleet")
}

const KeywordSpecVectors = 1

const selectEarlierKeywordSpecVectors = `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and coalesce((select k.keyword_spec_vectors from server_process_keyword_spec_vectors k where k.instance = server_processes.instance), 0) = 0)`

func EarlierKeywordSpecVectors(ctx context.Context, db store.Queryer) (bool, error) {
	return earlierInFleet(ctx, db, selectEarlierKeywordSpecVectors,
		"read whether a Dispatch process of a build that reads no narrowed keyword version is in the fleet")
}

func earlierInFleet(ctx context.Context, db store.Queryer, query, what string) (bool, error) {
	var earlier bool
	if err := db.QueryRow(ctx, query, store.OwnerLockLegacyWindow.Seconds()).Scan(&earlier); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return earlier, nil
}

const RankLockOrder = 1

const selectEarlierRankLockOrder = `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and coalesce((select r.rank_lock_order from server_process_rank_lock_order r where r.instance = server_processes.instance), 0) = 0)`

func EarlierRankLockOrder(ctx context.Context, db store.Queryer) (bool, error) {
	var earlier bool
	if err := db.QueryRow(ctx, selectEarlierRankLockOrder, LiveWindow.Seconds()).Scan(&earlier); err != nil {
		return false, fmt.Errorf("read whether a live Dispatch process records no rank lock order: %w", err)
	}
	return earlier, nil
}

func Live(ctx context.Context, db store.Queryer) ([]Process, error) {
	rows, err := db.Query(ctx, selectLive, LiveWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the live server processes: %w", err)
	}
	return collectLive(rows)
}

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

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func QueueLive(b *pgx.Batch, live *[]Process) {
	b.Queue(selectLive, LiveWindow.Seconds()).Query(func(rows pgx.Rows) error {
		read, err := collectLive(rows)
		*live = read
		return err
	})
}

func collectLive(rows pgx.Rows) ([]Process, error) {
	defer rows.Close()
	var live []Process
	for rows.Next() {
		var p Process
		if err := rows.Scan(&p.ID, &p.Commit, &p.DashboardBuild, &p.SigningKeys, &p.StartedAt, &p.HeartbeatAt,
			&p.SchemaVersion, &p.SchemaCreatable, &p.EmbedderIdentity, &p.FileStore, &p.KeywordSpecVectors,
			&p.ExcerptsOwedByDocument, &p.SearchUpkeep); err != nil {
			return nil, fmt.Errorf("read the live server processes: %w", err)
		}
		live = append(live, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live server processes: %w", err)
	}
	return live, nil
}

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

func LiveGoingRunShape(ctx context.Context, tx pgx.Tx) (int, error) {
	if err := LockRegistry(ctx, tx); err != nil {
		return 0, fmt.Errorf("lock the live run capability: %w", err)
	}
	var shape int
	if err := tx.QueryRow(ctx, `
		select coalesce(max(going_run_shape), 0) from server_processes
		where heartbeat_at > clock_timestamp() - make_interval(secs => $1)
	`, LiveWindow.Seconds()).Scan(&shape); err != nil {
		return 0, fmt.Errorf("read the live run capability: %w", err)
	}
	return shape, nil
}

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

func NarrowingKeywordVersions(ctx context.Context, db store.Queryer) ([]Process, error) {
	live, err := Live(ctx, db)
	if err != nil {
		return nil, err
	}
	var narrowing []Process
	for _, process := range live {
		if process.KeywordSpecVectors >= KeywordSpecVectors {
			narrowing = append(narrowing, process)
		}
	}
	return narrowing, nil
}

const selectExcerptsOwedByRow = `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and not exists (select from server_process_excerpts_owed_by_document e where e.instance = server_processes.instance))`

func ExcerptsOwedByRow(ctx context.Context, db store.Queryer) (bool, error) {
	rows, err := db.Query(ctx, selectExcerptsOwedByRow, LiveWindow.Seconds())
	if err != nil {
		return false, fmt.Errorf("read whether a live server process owes excerpts by row: %w", err)
	}
	byRow, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool])
	if err != nil {
		return false, fmt.Errorf("read whether a live server process owes excerpts by row: %w", err)
	}
	return byRow, nil
}

type Registration struct {
	ID       string
	mu       sync.Mutex
	instance Instance
	pool     *pgxpool.Pool
	stop     context.CancelFunc
	stopped  chan struct{}
	lost     chan error
}

type Precondition func(ctx context.Context, tx pgx.Tx) (bool, error)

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

func admit(ctx context.Context, tx pgx.Tx, id string, instance Instance) (refusal error, err error) {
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
				legion_state_intake, going_run_shape)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, nullif($15::integer, 0))
			on conflict (instance) do update set heartbeat_at = now()
			returning instance
		), ranks as (
			insert into server_process_rank_lock_order (instance, rank_lock_order)
			select instance, $14::integer from registered
			on conflict (instance) do nothing
		), keywords as (
			insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
			select instance, $11::integer from registered
			on conflict (instance) do nothing
		), upkeep as (
			insert into server_process_search_upkeep (instance)
			select instance from registered
			on conflict (instance) do nothing
		), forms as (
			insert into server_process_version_forms (instance, version_forms)
			select instance, $12::integer from registered
			on conflict (instance) do update set version_forms = excluded.version_forms
		), excerpts as (
			insert into server_process_excerpts_owed_by_document (instance)
			select instance from registered
			on conflict (instance) do nothing
		)
		insert into server_process_mergeable_barriers (instance, read_since)
		select instance, $13::timestamptz from registered where $13::timestamptz is not null
		on conflict (instance) do update set read_since = excluded.read_since`,
		id, instance.Commit, instance.DashboardBuild, instance.SigningKeys,
		instance.SchemaVersion, instance.SchemaCreatable, instance.EmbedderIdentity, instance.FileStore,
		store.OwnerLockProtocol, LegionStateIntake, KeywordSpecVectors, VersionForms, mergeableReadSince, RankLockOrder, instance.GoingRunShape); err != nil {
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
	ctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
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

func (r *Registration) Deregister(ctx context.Context) error {
	r.stop()
	<-r.stopped
	defer r.pool.Close()
	if err := deregister(ctx, r.pool, r.ID); err != nil {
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
	), ranks as (
		delete from server_process_rank_lock_order r using removed where r.instance = removed.instance
	), keywords as (
		delete from server_process_keyword_spec_vectors k using removed where k.instance = removed.instance
	), upkeep as (
		delete from server_process_search_upkeep s using removed where s.instance = removed.instance
	), forms as (
		delete from server_process_version_forms f using removed where f.instance = removed.instance
	), barriers as (
		delete from server_process_mergeable_barriers b using removed where b.instance = removed.instance
	)
	delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`

// RunPrune deletes, every interval until ctx ends, the rows whose heartbeat is older than
// PruneAge by the database's clock, with their feature registration rows (pruneStatement): what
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
	), ranks as (
		delete from server_process_rank_lock_order r using pruned where r.instance = pruned.instance
	), keywords as (
		delete from server_process_keyword_spec_vectors k using pruned where k.instance = pruned.instance
	), upkeep as (
		delete from server_process_search_upkeep s using pruned where s.instance = pruned.instance
	), forms as (
		delete from server_process_version_forms f using pruned where f.instance = pruned.instance
	), excerpts as (
		delete from server_process_excerpts_owed_by_document e using pruned where e.instance = pruned.instance
	), barriers as (
		delete from server_process_mergeable_barriers b
		where b.instance in (select instance from pruned)
			or not exists (select from server_processes p where p.instance = b.instance)
	)
	select count(*) from pruned`

func prune(ctx context.Context, db store.Queryer) (int64, error) {
	var pruned int64
	if err := db.QueryRow(ctx, pruneStatement, PruneAge.Seconds()).Scan(&pruned); err != nil {
		return 0, err
	}
	return pruned, nil
}
