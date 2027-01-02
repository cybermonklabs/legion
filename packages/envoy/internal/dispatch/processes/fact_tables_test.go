package processes

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAProcessRegistersEndsAndIsPrunedWithNoTableOfItsFacts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	var left []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(held.name order by held.name), '{}') from (
			select relname::text as name from pg_class where relname in ('server_process_rank_lock_order',
				'server_process_keyword_spec_vectors', 'server_process_version_forms', 'server_process_fence_protocols',
				'server_process_excerpts_owed_by_document', 'server_process_mergeable_barriers')
			union all
			select tgname::text from pg_trigger where tgrelid = 'public.server_processes'::regclass
				and tgname in ('server_process_facts_kept', 'server_processes_legion_fence_activation')
			union all
			select proname::text from pg_proc where proname in ('server_process_facts_kept', 'legion_fence_activation')
			union all
			select attname::text from pg_attribute where attrelid = 'public.server_processes'::regclass
				and attname in ('keyword_spec_vectors', 'excerpts_owed_by_document')
		) held`).Scan(&left); err != nil {
		t.Fatalf("read what is left of the processes' facts: %v", err)
	}
	if len(left) != 0 {
		t.Errorf("the database still holds %q, want nothing of the processes' facts", left)
	}
	if _, err := database.Pool.Exec(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('FENCED', 'Fenced', 'alice') returning key)
		insert into legion_fences (project_key, epoch, raised_at, raised_by) select key, 3, now(), 'a-session' from project`); err != nil {
		t.Fatalf("raise a fence: %v", err)
	}

	held := clocktest.New(time.Now())
	ended := mustRegisterHolding(t, database, "ended", "K0", held)
	pruned := mustRegisterHolding(t, database, "pruned", "K0", held)
	underRegistryLock(t, database, func(tx pgx.Tx) { prunedRow(t, tx, ended.ID) })
	if refusal, err := ended.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("admit the ended process again: refusal=%v err=%v", refusal, err)
	}
	ageHeartbeat(t, database, pruned.ID, PruneAge+time.Second)
	if count, err := prune(ctx, database.Pool); err != nil || count != 1 {
		t.Fatalf("prune = %d, %v; want the one process silent past PruneAge", count, err)
	}
}
