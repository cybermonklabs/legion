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
// project's starting point (EarlierLegionIntake). Four registration tables hold
// facts whose migrations take no lock on server_processes: server_process_keyword_spec_vectors
// records whether the process reads an issue version that stores its spec's vector once whole
// (KeywordSpecVectors, migration 20261202072449), which the keyword pass reads before it narrows
// one (EarlierKeywordSpecVectors) or restores one whole (NarrowingKeywordVersions);
// server_process_excerpts_owed_by_document records whether it reads the excerpts a document owes
// from the document's owed row (Process.ExcerptsOwedByDocument, migration 20261205112557), which a
// version write that owes its document reads (ExcerptsOwedByRow); server_process_rank_lock_order
// records whether it takes the owner locks of an issue write before it tries the board rank keys
// (RankLockOrder, migration 20261217112819), which a board move between equal neighbours reads
// before it takes any lock (EarlierRankLockOrder); and server_process_version_forms records the
// highest version form the process reads (VersionForms, migration 20261222010750). admit writes
// each in the statement that writes the process's server_processes row, and deregister and prune
// delete each in the statement that deletes it.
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

// The registry's intervals. Variables rather than constants only so this package's serial tests,
// and cmd/dispatch's boot under DISPATCH_TEST_PROCESS_HEARTBEAT before anything reads them, can
// shorten them; nothing else sets them. A test of another package runs beside tests that read
// them, so a reader it needs on another window takes the window as a value of its own, as the API
// server's CI reconcile passes routes do (api's recentCIPasses and ciPassesWithin).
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
	// PruneInterval is the prune loop's period, and the period of its lease (duty.Exclusive).
	PruneInterval = time.Minute
)

const heartbeatTimeout = 2 * time.Second

const registryLock int64 = 0x4450524F43524547

// AnnounceLock serializes the mark with both publication and insertion of
// build announcements. Startup can already hold it when it needs the registry.
const AnnounceLock int64 = 0x44414E4E4F554E43

// LockRegistry takes registryLock in tx until tx ends, a wait that lifts the session's default
// statement_timeout and keeps any bound the transaction set of its own (store.ExecLockWait): the
// admission or the renewal of another process, or the dashboard prune, ahead holds it through its
// whole transaction.
func LockRegistry(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock($1)`, registryLock); err != nil {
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
// and what the decisions over the fleet read (migration 20261101030537); and the clock its own
// timers in the registry run on, which no row holds.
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

// Process is one row of the registry.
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
	// GraphTransactionProtocol is the graph transaction protocol the process's build advertises
	// (server_processes.graph_transaction_protocol). No build of this tree writes the column, so
	// every row reads its default, 0.
	GraphTransactionProtocol int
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
		coalesce((select k.keyword_spec_vectors from server_process_keyword_spec_vectors k where k.instance = server_processes.instance), 0),
		exists (select from server_process_excerpts_owed_by_document e where e.instance = server_processes.instance),
		graph_transaction_protocol
	from server_processes
	where heartbeat_at > now() - make_interval(secs => $1)
	order by started_at, instance`

// LegionStateIntake is the Legion state intake this build registers in server_processes
// (legion_state_intake, migration 20261118212431_legion_events; admit): 1, a build that writes the
// Legion observations from each daemon's state events (legion.Intake) and reads a daemon's state
// whole only for a reason it logs. A row at 0, the column's default, is written by a build before
// this one, whose sampler reads each daemon's state whole every minute and writes its rows at its
// own clock. What the intake does while such a row is in the fleet (EarlierLegionIntake) is the
// rule of legion's startBlocked.
const LegionStateIntake = 1

// VersionForms is the highest version form this build reads, which admit registers in
// server_process_version_forms (migration 20261222010750_server_processes_version_forms): 2, a
// delta row (artifact_version_forms.text_form 2) as well as a whole row. A live process with no
// row there is of a build before this one, which reads a delta row as a file version. Deregister
// and prune delete a process's row there with its server_processes row; a row that an earlier
// build's delete of a server_processes row leaves behind counts for nothing, since every reader
// reads from the live server_processes rows.
const VersionForms = 2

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
	return earlierInFleet(ctx, pool, selectEarlierLegionIntake, "read whether a Dispatch process of an earlier build is in the fleet")
}

// KeywordSpecVectors is how this build reads the keyword table's issue versions, which admit
// registers in server_process_keyword_spec_vectors (migration 20261202072449): 1, a build that
// reads an issue version whose row stores its spec's vector once (a row search_text_versions_spec
// marks 'version') whole, through store.TextVersions.SQL(). A process with no registration row,
// or a row at 0, reads each row's stored search as the version's whole vector: it would rank a
// narrowed row's spec words at 0 and miss its phrases. So the keyword table's pass narrows no row
// while such a process is in the fleet (EarlierKeywordSpecVectors).
const KeywordSpecVectors = 1

const selectEarlierKeywordSpecVectors = `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and coalesce((select k.keyword_spec_vectors from server_process_keyword_spec_vectors k where k.instance = server_processes.instance), 0) = 0)`

// EarlierKeywordSpecVectors reports whether a process whose keyword registration reads 0 (no
// row, or a row at 0) has heartbeated within store.OwnerLockLegacyWindow of the database's now(),
// the same duration as PruneAge. It stops counting when its heartbeat leaves that window or it is
// deregistered; no prune is needed. A build that registered only the unused
// server_processes.keyword_spec_vectors column also has no registration row and counts here.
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

// RankLockOrder is the rank lock order this build registers in server_process_rank_lock_order
// (migration 20261217112819; admit): 1, a move between equal neighbours takes the owner locks
// first and then only tries the board rank keys. A process with no registration row, or a row at
// 0, is of an earlier build, which takes its project's rank lock before the owner locks.
const RankLockOrder = 1

// SpecQueryHeadsReady locks admission through the mark's commit. Even a
// lapsed process can still serve. An active registry cannot establish that
// an older connection has stopped writing, so also check the database guard.
func SpecQueryHeadsReady(ctx context.Context, tx pgx.Tx) (bool, error) {
	if err := LockRegistry(ctx, tx); err != nil {
		return false, err
	}
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, AnnounceLock).Scan(&locked); err != nil || !locked {
		return false, err
	}
	var ready bool
	err := tx.QueryRow(ctx, `with protection as (
		select count(*)=6 and exists (
			select from pg_catalog.pg_trigger
			where tgrelid='public.spec_query_writer_fence'::regclass and tgname='spec_guard_mark'
			and tgtype=4 and tgenabled='A' and tgfoid=to_regprocedure('public.bump_spec_query_guard_epoch()')
		) and to_regclass('public.spec_query_guard_epoch') is not null as present
		from (values
			('public.graph_tuples'::regclass, 'spec_guard_graph_tuples_insert', 5),
			('public.graph_tuples'::regclass, 'spec_guard_graph_tuples_update', 17),
			('public.graph_tuples'::regclass, 'spec_guard_graph_tuples_delete', 9),
			('public.graph_nodes'::regclass, 'spec_guard_graph_nodes_insert', 5),
			('public.graph_nodes'::regclass, 'spec_guard_graph_nodes_update', 17),
			('public.graph_nodes'::regclass, 'spec_guard_graph_nodes_delete', 9)
		) expected(relation,name,events)
		join pg_catalog.pg_trigger t on t.tgrelid=expected.relation and t.tgname=expected.name and t.tgtype=expected.events
		where t.tgenabled='A' and t.tgdeferrable and t.tginitdeferred
		and t.tgfoid=to_regprocedure('public.check_spec_head_write()')
	), agreed as (
		select commit from server_build_announcements order by seq desc limit 1
	), supported as (
		select commit from server_build_spec_query_heads
		union select p.commit from server_processes p join server_process_spec_query_heads s using (instance)
		where p.commit<>''
	), ready as (
		select (select present from protection) and not exists (
			select commit from server_build_announcements except select commit from supported
		) and count(*)>0 and count(*)=count(s.instance) and
			bool_and(p.commit<>'' and p.commit=a.commit and
				p.heartbeat_at>statement_timestamp()-make_interval(secs => $1) and p.heartbeat_at<=statement_timestamp()) as ok
		from server_processes p cross join agreed a left join server_process_spec_query_heads s on s.instance=p.instance
	), fence as (
		insert into spec_query_writer_fence (singleton) select true from ready where ok on conflict do nothing
	)
	select ok from ready`, LiveWindow.Seconds()).Scan(&ready)
	return ready, err
}

const selectEarlierRankLockOrder = `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and coalesce((select r.rank_lock_order from server_process_rank_lock_order r where r.instance = server_processes.instance), 0) = 0)`

// EarlierRankLockOrder reports whether a live process of a build before RankLockOrder serves: a
// server_processes row with no rank registration, or one at 0, whose heartbeat is within
// LiveWindow of the database's now(), as Live counts a process. A row whose heartbeat has lapsed
// does not count, so the refusal it drives (boardrank.ProbeOlderRelease) ends with the roll rather
// than with the prune. It is a rollout refusal and no lock-safety rule: an earlier process can
// register after the read, or serve on with a lapsed heartbeat.
func EarlierRankLockOrder(ctx context.Context, db store.Queryer) (bool, error) {
	var earlier bool
	if err := db.QueryRow(ctx, selectEarlierRankLockOrder, LiveWindow.Seconds()).Scan(&earlier); err != nil {
		return false, fmt.Errorf("read whether a live Dispatch process records no rank lock order: %w", err)
	}
	return earlier, nil
}

// Live returns the live processes: those whose last heartbeat is within LiveWindow of the
// database's now(), the oldest first.
func Live(ctx context.Context, db store.Queryer) ([]Process, error) {
	rows, err := db.Query(ctx, selectLive, LiveWindow.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the live server processes: %w", err)
	}
	return collectLive(rows)
}

// EveryLiveServes reports whether every live process (Live) serves commit, comparing each
// process's commit with it as it is: an unstamped build's empty commit is one build with every
// other unstamped one, so a fleet of test binaries or devbox builds serves one build, and a fleet
// that mixes stamped and unstamped processes does not. A step whose effect a process of another
// build would undo or misread waits while this answers false: the check states settler's backlog
// (api's checkStatesSettler.pass) and the move of the parent pull requests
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

// QueueLive queues in b the read Live makes, for a caller that sends it beside other reads in one
// round trip: once b has run, live holds what Live would have returned. The fleet guard of an ask
// block's write is its one caller (docs' blockWriteReads).
//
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
			&p.ExcerptsOwedByDocument, &p.GraphTransactionProtocol); err != nil {
			return nil, fmt.Errorf("read the live server processes: %w", err)
		}
		live = append(live, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live server processes: %w", err)
	}
	return live, nil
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

// LiveGoingRunShape returns the highest saved command-bar run shape a live process can work,
// or 0 when none can. It holds registryLock until tx ends, serializing the decision with
// registration and renewal. Read the database's clock after taking the lock so a heartbeat
// that lapsed while this transaction waited no longer protects queued work.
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

// NarrowingKeywordVersions returns the live processes (Live) whose keyword registration is
// KeywordSpecVectors or later: their build reads a narrowed issue version whole and its keyword
// fill runs the pass that narrows them. The pass's restore (textversions.RestoreSpecVectors)
// names them when it refuses. A process with no keyword registration row, or one at 0, is not
// among them. The oldest comes first.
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

// ExcerptsOwedByRow reports whether a live process (one Live returns) is of a build that reads
// the excerpts a document owes from each of its refs rows alone (a null excerpt_version), not from
// the document's owed row (reference_excerpt_owed): one that registers no row in
// server_process_excerpts_owed_by_document, a build before migration 20261205112557. While one
// lives, a version that owes its document also sets each of its mention rows null (docs'
// replaceVersionRefs, refs.ClearExcerpts), so such a process serves no excerpt of an older version
// and its reconciliation finds the document. A process of a build that registered the same fact
// in the column server_processes.excerpts_owed_by_document, the text 20261205112557 first shipped
// with, registers no row either, and counts here as such a build.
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

// Registration is this process's row in the registry, kept live by a heartbeat until Deregister.
type Registration struct {
	ID       string
	mu       sync.Mutex
	instance Instance
	pool     *pgxpool.Pool
	stop     context.CancelFunc
	stopped  chan struct{}
	lost     chan error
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
// The insert that writes the row is a graph arrival (migration
// 20261224201635_graph_transaction_arrivals): it only tries the graph arrival gate, which a
// dashboard publish holds through its asset write, and is refused at once with arrivalGateBusy
// where the gate is held, so a try never waits for the gate under registryLock, which every
// heartbeat takes. Register waits on that refusal as on a key set's, between tries, within the
// same bound, and returns it, with how many tries were refused, where the gate is still held then.
//
// Each admission is one transaction under registryLock (admit), so two processes booting at once
// are serialised: the second reads the first's row and is refused if the two do not share. A row
// whose heartbeat is older than LiveWindow is a process gone, and refuses nothing; should that
// process resume, its heartbeat checks its keys against this one before it counts as live again
// (Registration.renew).
//
// The registry's statements, especially the heartbeat, run on a separate pool. Register opens it
// from the shared pool's configuration, sets its size from [store.RegistryPoolSize], and
// Deregister closes it. A heartbeat queued behind requests waiting on a writer's lock can run
// late, and missed heartbeats make a process that still serves look gone. Also, cmd/dispatch's
// shutdown decides whether the database has stopped answering from the shared pool's
// connections (store.Pool.Use): a heartbeat timing out there every few seconds hands a connection
// back each time, which reads as a database still answering, and the process would never exit.
func Register(ctx context.Context, pool *store.Pool, instance Instance, check Precondition) (*Registration, error) {
	if len(instance.SigningKeys) == 0 {
		return nil, errors.New("register this server process: it names no signing key")
	}
	config := pool.Config()
	config.MaxConns = store.RegistryPoolSize()
	config.MinConns = 0
	config.MinIdleConns = 0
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
	refusals := 0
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
			if refusals > 0 {
				slog.Info("dispatch: this server process was admitted to the registry after refused tries",
					"instance", id, "refusals", refusals)
			}
			return nil
		}
		refusals++
		now := clk.Now()
		if giveUp.IsZero() {
			giveUp = now.Add(LiveWindow + HeartbeatInterval)
		}
		gate := arrivalGateHeld(refusal)
		if gate {
			slog.Warn("dispatch: graph arrival gate refused this server process's registration",
				"instance", id, "refusal", refusal, "refusals", refusals, "gives_up_in", giveUp.Sub(now).Round(time.Millisecond))
		}
		if !now.Before(giveUp) {
			if gate {
				return fmt.Errorf("register this server process: %d refused tries within the admission bound of %s; last refusal: %w",
					refusals, LiveWindow+HeartbeatInterval, refusal)
			}
			return refusal
		}
		if !gate && refusal.Error() != logged {
			slog.Warn("dispatch: a live server process refuses this one's signing keys; waiting for its heartbeat to lapse, as a process killed without deregistering lets it, before this one refuses to start",
				"instance", id, "refusal", refusal, "refusals", refusals, "gives_up_in", giveUp.Sub(now).Round(time.Millisecond))
		}
		logged = refusal.Error()
		if err := clk.Sleep(ctx, HeartbeatInterval); err != nil {
			return fmt.Errorf("register this server process: %w", err)
		}
	}
}

const arrivalGateBusy = "GX012"

func arrivalGateHeld(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == arrivalGateBusy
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
		if arrivalGateHeld(err) {
			return err, nil
		}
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
			returning instance, commit
		), spec_build as (
			insert into server_build_spec_query_heads (commit)
			select commit from registered where commit=$2 and commit<>''
			on conflict (commit) do nothing
		), spec_heads as (
			insert into server_process_spec_query_heads (instance)
			select instance from registered
			on conflict (instance) do nothing
		), ranks as (
			insert into server_process_rank_lock_order (instance, rank_lock_order)
			select instance, $14::integer from registered
			on conflict (instance) do nothing
		), keywords as (
			insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
			select instance, $11::integer from registered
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

// RefreshSchema writes the document schema numbers current answers - the version this process
// reads and the highest since among the elements it may create (pmdoc.SchemaVersion,
// pmdoc.SchemaCreatable) - into this process's row, where they differ from what the row holds.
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

// Deregister stops the heartbeat, deletes the process's row and its feature registration rows
// (deregister) and closes the registry's pool. It is called once the process's HTTP drain has
// ended, and at most once.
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
	), spec_heads as (
		delete from server_process_spec_query_heads s using removed where s.instance = removed.instance
	), ranks as (
		delete from server_process_rank_lock_order r using removed where r.instance = removed.instance
	), keywords as (
		delete from server_process_keyword_spec_vectors k using removed where k.instance = removed.instance
	), forms as (
		delete from server_process_version_forms f using removed where f.instance = removed.instance
	), barriers as (
		delete from server_process_mergeable_barriers b using removed where b.instance = removed.instance
	)
	delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`

// RunPrune deletes, every PruneInterval until ctx ends, the rows whose heartbeat is older than
// PruneAge by the database's clock, with their feature registration rows (pruneStatement): what
// processes that died without deregistering left behind.
// Each pass runs under pruneLease, so one process prunes per period however many serve the
// database. The ticks are duty.RunLeased's, a ticker's: the first one interval after the call,
// then one each interval; the first tick a pass overran comes at once with the moment it was due,
// and only the ones after it are dropped.
func RunPrune(ctx context.Context, pool *store.Pool, leases duty.Leases) {
	runPruneOn(ctx, pool, leases, clock.Real())
}

func runPruneOn(ctx context.Context, pool *store.Pool, leases duty.Leases, clk clock.Clock) {
	duty.RunLeasedOn(ctx, clk, nil, leases, pruneLease, PruneInterval, duty.TickAfterInterval, func(ctx context.Context) {
		pruned, err := PruneExpired(ctx, pool)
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
	), spec_heads as (
		delete from server_process_spec_query_heads s using pruned where s.instance = pruned.instance
	), ranks as (
		delete from server_process_rank_lock_order r using pruned where r.instance = pruned.instance
	), keywords as (
		delete from server_process_keyword_spec_vectors k using pruned where k.instance = pruned.instance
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

// PruneExpired removes the expired registrations and their capability rows together.
func PruneExpired(ctx context.Context, db store.Queryer) (int64, error) {
	var pruned int64
	if err := db.QueryRow(ctx, pruneStatement, PruneAge.Seconds()).Scan(&pruned); err != nil {
		return 0, err
	}
	return pruned, nil
}
