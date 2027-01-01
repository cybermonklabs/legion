package processes

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// olderAdmit, olderDeregister and olderPrune are the statements with which v69.0.0 registers,
// deregisters and prunes a process, and olderQuestions what it asks of the processes beside it: each
// reads true where one lacks the fact. v65.6.0, the rollback floor, sends the same but for the
// session recording.
const (
	olderAdmitFence = `
		insert into server_process_fence_protocols (instance, fence_protocol)
		values ($1, 1)
		on conflict (instance) do nothing`
	olderAdmit = `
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
		), recording as (
			insert into server_process_session_recording (instance, session_recording)
			select instance, $16::bigint from registered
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
		on conflict (instance) do update set read_since = excluded.read_since`
	olderDeregister = `
	with removed as (
		delete from server_processes where instance = $1
		returning instance
	), ranks as (
		delete from server_process_rank_lock_order r using removed where r.instance = removed.instance
	), recording as (
		delete from server_process_session_recording s using removed where s.instance = removed.instance
	), keywords as (
		delete from server_process_keyword_spec_vectors k using removed where k.instance = removed.instance
	), upkeep as (
		delete from server_process_search_upkeep s using removed where s.instance = removed.instance
	), forms as (
		delete from server_process_version_forms f using removed where f.instance = removed.instance
	), fences as (
		delete from server_process_fence_protocols f using removed where f.instance = removed.instance
	), barriers as (
		delete from server_process_mergeable_barriers b using removed where b.instance = removed.instance
	)
	delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`
	olderPrune = `
	with pruned as (
		delete from server_processes where heartbeat_at < now() - make_interval(secs => $1)
		returning instance
	), ranks as (
		delete from server_process_rank_lock_order r using pruned where r.instance = pruned.instance
	), recording as (
		delete from server_process_session_recording s using pruned where s.instance = pruned.instance
	), keywords as (
		delete from server_process_keyword_spec_vectors k using pruned where k.instance = pruned.instance
	), upkeep as (
		delete from server_process_search_upkeep s using pruned where s.instance = pruned.instance
	), forms as (
		delete from server_process_version_forms f using pruned where f.instance = pruned.instance
	), excerpts as (
		delete from server_process_excerpts_owed_by_document e using pruned where e.instance = pruned.instance
	), fences as (
		delete from server_process_fence_protocols f using pruned where f.instance = pruned.instance
	), barriers as (
		delete from server_process_mergeable_barriers b
		where b.instance in (select instance from pruned)
			or not exists (select from server_processes p where p.instance = b.instance)
	)
	select count(*) from pruned`
)

var olderQuestions = map[string]string{
	"EarlierKeywordSpecVectors": `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and coalesce((select k.keyword_spec_vectors from server_process_keyword_spec_vectors k where k.instance = server_processes.instance), 0) = 0)`,
	"EarlierRankLockOrder": `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and coalesce((select r.rank_lock_order from server_process_rank_lock_order r where r.instance = server_processes.instance), 0) = 0)`,
	"ExcerptsOwedByRow": `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and not exists (select from server_process_excerpts_owed_by_document e where e.instance = server_processes.instance))`,
	"LackingVersionForms": `
	select exists (
		select from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)
			and coalesce((select f.version_forms from server_process_version_forms f where f.instance = server_processes.instance), 0) < 2)`,
	"EarlierFenceBuilds": `
	select exists (
		select from server_processes
		where $1::float8 > 0
			and not exists (select from server_process_fence_protocols f where f.instance = server_processes.instance and f.fence_protocol = 1))`,
}

func registerOlder(t *testing.T, database *store.Store, id string, readSince *time.Time) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, olderAdmitFence, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, olderAdmit, id, "older", "build-older", fingerprints(t, "K0"), 3, 3, "", false,
			store.OwnerLockProtocol, LegionStateIntake, 1, 2, readSince, 1, 1, SessionRecording)
		return err
	})
	if err != nil {
		t.Fatalf("register a process as v69.0.0 does: %v", err)
	}
}

type factTables struct {
	process                     bool
	rank, keyword, forms, fence int
	excerpts                    bool
	barrier, cutoff             *time.Time
}

func readFactTables(t *testing.T, q store.Queryer, id string) factTables {
	t.Helper()
	var held factTables
	if err := q.QueryRow(context.Background(), `
		select exists (select from server_processes where instance = $1),
			coalesce((select rank_lock_order from server_process_rank_lock_order where instance = $1), 0),
			coalesce((select keyword_spec_vectors from server_process_keyword_spec_vectors where instance = $1), 0),
			coalesce((select version_forms from server_process_version_forms where instance = $1), 0),
			coalesce((select fence_protocol from server_process_fence_protocols where instance = $1), 0),
			exists (select from server_process_excerpts_owed_by_document where instance = $1),
			(select read_since from server_process_mergeable_barriers where instance = $1),
			(select mergeable_read_since from server_processes where instance = $1)`, id).Scan(
		&held.process, &held.rank, &held.keyword, &held.forms, &held.fence, &held.excerpts, &held.barrier, &held.cutoff); err != nil {
		t.Fatalf("read the fact tables of process %s: %v", id, err)
	}
	return held
}

// requireFactTables reads id's rows through q: with a process, the value of each fact that every
// build from the rollback floor on registers, and the cutoff since in both of its places; without
// one, no row at all.
func requireFactTables(t *testing.T, q store.Queryer, id, what string, process bool, since *time.Time) {
	t.Helper()
	held := readFactTables(t, q, id)
	want := factTables{}
	if process {
		want = factTables{process: true, rank: 1, keyword: 1, forms: 2, fence: 1, excerpts: true}
	}
	same := func(at *time.Time) bool {
		if since == nil || !process {
			return at == nil
		}
		return at != nil && at.Equal(*since)
	}
	if !same(held.barrier) || !same(held.cutoff) {
		t.Errorf("%s: process %s holds the cutoff %v in server_process_mergeable_barriers and %v in its column, want %v in both", what, id, held.barrier, held.cutoff, since)
	}
	held.barrier, held.cutoff = nil, nil
	if held != want {
		t.Errorf("%s: process %s holds %+v, want %+v", what, id, held, want)
	}
}

func requireNoOlderQuestionNamesAProcess(t *testing.T, database *store.Store, what string) {
	t.Helper()
	for name, question := range olderQuestions {
		var lacking bool
		if err := database.Pool.QueryRow(context.Background(), question, LiveWindow.Seconds()).Scan(&lacking); err != nil {
			t.Fatalf("%s: ask %s as v69.0.0 does: %v", what, name, err)
		}
		if lacking {
			t.Errorf("%s: %s of v69.0.0 finds a process without the fact, want none", what, name)
		}
	}
}

func readClock(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return at
}

// This build writes server_processes alone, and the database keeps the six fact tables of the process
// for the builds that still read them (migration 20270101033000): they come and go with the
// process's row, through an admission, a readmission, a deregistration and a prune, whether the
// change commits or rolls back, and no question of an older build finds the process wanting.
//
// Negative control: without the trigger server_process_facts_kept, the first committed
// registration holds no row in any of the six.
func TestTheDatabaseKeepsTheFactTablesOfAProcessForOlderBuilds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	since := readClock(t, database)
	held := clocktest.New(time.Now())
	register := func(commit string) *Registration {
		t.Helper()
		instance := instanceHolding(t, commit, "K0", held)
		instance.DashboardBuild, instance.MergeableReadSince = "", since
		registration, err := Register(ctx, database.Pool, instance, nil)
		if err != nil {
			t.Fatalf("register %s: %v", commit, err)
		}
		t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
		return registration
	}

	unstored := uuid.NewString()
	rolledBack(t, database, func(tx pgx.Tx) {
		if refusal, err := admit(ctx, tx, unstored, Instance{SigningKeys: fingerprints(t, "K0"), MergeableReadSince: since}); refusal != nil || err != nil {
			t.Fatalf("admit in the transaction to roll back: refusal=%v err=%v", refusal, err)
		}
		requireFactTables(t, tx, unstored, "inside an uncommitted admission", true, &since)
	})
	requireFactTables(t, database.Pool, unstored, "after a rolled-back admission", false, nil)

	gone, pruned, kept := register("gone"), register("pruned"), register("kept")
	for _, registration := range []*Registration{gone, pruned, kept} {
		requireFactTables(t, database.Pool, registration.ID, "after a registration", true, &since)
	}
	without := mustRegisterHolding(t, database, "without-a-bot", "K0", held)
	requireFactTables(t, database.Pool, without.ID, "after the registration of a process with no merge bot", true, nil)
	requireNoOlderQuestionNamesAProcess(t, database, "beside four processes of this build")

	rolledBack(t, database, func(tx pgx.Tx) {
		if err := deregister(ctx, tx, gone.ID); err != nil {
			t.Fatalf("deregister in the transaction to roll back: %v", err)
		}
		requireFactTables(t, tx, gone.ID, "inside an uncommitted deregistration", false, nil)
	})
	requireFactTables(t, database.Pool, gone.ID, "after a rolled-back deregistration", true, &since)
	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, gone.ID) })
	requireFactTables(t, database.Pool, gone.ID, "after a deregistration", false, nil)
	if refusal, err := gone.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("admit the process again: refusal=%v err=%v", refusal, err)
	}
	requireFactTables(t, database.Pool, gone.ID, "after its readmission", true, &since)

	processestest.AgeHeartbeat(t, database, pruned.ID, PruneAge+time.Second)
	processestest.AgeHeartbeat(t, database, kept.ID, PruneAge-time.Minute)
	if count, err := prune(ctx, database.Pool); err != nil || count != 1 {
		t.Fatalf("prune = %d, %v; want the one process silent past PruneAge", count, err)
	}
	requireFactTables(t, database.Pool, pruned.ID, "after a prune", false, nil)
	requireFactTables(t, database.Pool, kept.ID, "after a prune, of a process silent for less than PruneAge", true, &since)
}

// The migration 20270101033000 copies the cutoff of each process that already runs into its column,
// so this build's merge bot reads it before that process registers again.
//
// Negative control: without the migration's last update, the running process's column holds no
// cutoff.
func TestTheFactsMigrationCopiesTheCutoffOfAProcessThatAlreadyRuns(t *testing.T) {
	t.Parallel()
	const serverProcessFacts = 20270101033000
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, serverProcessFacts))
	since := readClock(t, database)
	withABot, without := uuid.NewString(), uuid.NewString()
	registerOlder(t, database, withABot, &since)
	registerOlder(t, database, without, nil)
	if err := storetest.MigrateThrough(context.Background(), database, serverProcessFacts); err != nil {
		t.Fatalf("migrate beside two processes that run: %v", err)
	}
	requireFactTables(t, database.Pool, withABot, "after the migration", true, &since)
	requireFactTables(t, database.Pool, without, "after the migration of a process with no merge bot", true, nil)
	requireNoOlderQuestionNamesAProcess(t, database, "after the migration beside two older processes")
}

// A process of an older build keeps its own rows of the fact tables, and the database copies its
// cutoff into server_processes, where this build reads it (migration 20270101033000). Each build's
// deregistration and prune leave no row of a process of the other.
//
// Negative control: without the trigger server_process_barrier_copied, the older process's column
// holds no cutoff.
func TestAnOlderBuildsProcessHasItsCutoffInItsColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	first, second := readClock(t, database), readClock(t, database)
	older := uuid.NewString()
	registerOlder(t, database, older, &first)
	requireFactTables(t, database.Pool, older, "after the older build's registration", true, &first)
	registerOlder(t, database, older, &second)
	requireFactTables(t, database.Pool, older, "after its readmission at a later cutoff", true, &second)
	requireNoOlderQuestionNamesAProcess(t, database, "beside an older process")

	mine := mustRegisterHolding(t, database, "this-build", "K0", clocktest.New(time.Now()))
	if _, err := database.Pool.Exec(ctx, olderDeregister, mine.ID); err != nil {
		t.Fatalf("deregister this build's process as v69.0.0 does: %v", err)
	}
	requireFactTables(t, database.Pool, mine.ID, "after the older build's deregistration of it", false, nil)
	if refusal, err := mine.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("admit this build's process again: refusal=%v err=%v", refusal, err)
	}
	processestest.AgeHeartbeat(t, database, mine.ID, PruneAge+time.Second)
	var pruned int
	if err := database.Pool.QueryRow(ctx, olderPrune, PruneAge.Seconds()).Scan(&pruned); err != nil || pruned != 1 {
		t.Fatalf("v69.0.0's prune = %d, %v; want this build's one lapsed process", pruned, err)
	}
	requireFactTables(t, database.Pool, mine.ID, "after the older build's prune of it", false, nil)

	processestest.AgeHeartbeat(t, database, older, PruneAge+time.Second)
	if count, err := prune(ctx, database.Pool); err != nil || count != 1 {
		t.Fatalf("prune = %d, %v; want the older build's one lapsed process", count, err)
	}
	requireFactTables(t, database.Pool, older, "after this build's prune of it", false, nil)
}

// A standing Legion fence refuses no registration, since every build from the rollback floor on
// checks the fence. This build writes no fence row of its own before its server_processes row, which
// the function of migration 20261208055908 refused beside a fence.
func TestAProcessRegistersBesideAStandingFence(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		with project as (insert into projects (key, name, default_assignee) values ('FENCED', 'Fenced', 'alice') returning key)
		insert into legion_fences (project_key, epoch, raised_at, raised_by) select key, 3, now(), 'a-session' from project`); err != nil {
		t.Fatalf("raise a fence: %v", err)
	}
	registration := mustRegister(t, database, "c1", "K0")
	requireFactTables(t, database.Pool, registration.ID, "beside a standing fence", true, nil)
	registerOlder(t, database, uuid.NewString(), nil)
}
