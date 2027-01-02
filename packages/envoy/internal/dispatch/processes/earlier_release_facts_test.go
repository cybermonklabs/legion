package processes

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheDatabaseKeepsWhatAnEarlierReleaseReadsOfEachProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	want := func(when string, processes int) {
		t.Helper()
		var found, upkeep, recording, lacking int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from server_processes),
				(select count(*) from server_process_search_upkeep),
				(select count(*) from server_process_session_recording where session_recording = 1),
				(select count(*) from server_processes p
					where not exists (select from server_process_search_upkeep s where s.instance = p.instance)
						or not exists (select from server_process_session_recording r where r.instance = p.instance and r.session_recording = 1))`,
		).Scan(&found, &upkeep, &recording, &lacking); err != nil {
			t.Fatalf("%s: read the facts: %v", when, err)
		}
		if found != processes || upkeep != processes || recording != processes || lacking != 0 {
			t.Errorf("%s: %d processes, %d search upkeep facts, %d session recording facts and %d processes that lack one, want %d, %[6]d, %[6]d and 0",
				when, found, upkeep, recording, lacking, processes)
		}
	}
	want("before any process", 0)
	first := mustRegisterHolding(t, database, "c1", "K0", fake)
	second := mustRegisterHolding(t, database, "c1", "K0", clocktest.New(time.Now()))
	want("two processes of this build", 2)

	var earlier string
	if err := database.Pool.QueryRow(ctx, `
		with registered as (
			insert into server_processes (instance, commit, signing_keys, owner_lock_protocol, legion_state_intake, schema_version)
			values (gen_random_uuid(), 'earlier', $1, $2, 1, 25)
			on conflict (instance) do update set heartbeat_at = now()
			returning instance
		), recording as (
			insert into server_process_session_recording (instance, session_recording)
			select instance, 1 from registered
			on conflict (instance) do nothing
		), upkeep as (
			insert into server_process_search_upkeep (instance)
			select instance from registered
			on conflict (instance) do nothing
		)
		select instance::text from registered`, fingerprints(t, "K0"), store.OwnerLockProtocol).Scan(&earlier); err != nil {
		t.Fatalf("register a process as an earlier release does: %v", err)
	}
	want("beside a process of an earlier release", 3)
	if _, err := database.Pool.Exec(ctx, `
		with removed as (
			delete from server_processes where instance = $1
			returning instance
		), recording as (
			delete from server_process_session_recording s using removed where s.instance = removed.instance
		)
		delete from server_process_search_upkeep s using removed where s.instance = removed.instance`, earlier); err != nil {
		t.Fatalf("deregister the process as an earlier release does: %v", err)
	}
	want("once the earlier release's process has deregistered", 2)

	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, first.ID) })
	want("once one process's rows are gone", 1)
	requireLiveAfterHeartbeat(t, database, first.ID, fake, "a pruned process admitted again")
	want("once that process is admitted again", 2)

	if err := second.Deregister(ctx); err != nil {
		t.Fatal(err)
	}
	want("once the other process has deregistered", 1)
	processestest.AgeHeartbeat(t, database, first.ID, PruneAge+time.Minute)
	if _, err := prune(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	want("after a prune", 0)
}
