package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A drain's walk queues a repair for each of meaningVectorsDefaultDrainRows owners, many passes'
// worth, before a new owner's repair is queued. A writer holds five of the oldest owners through the
// first pass, which skips them, so that each later pass finds them observed before the owners it
// observes itself: a pass that took the newest observed owner first would leave them to the last
// pass, after the new owner. The passes take the queue oldest first: each owner is repaired once,
// and the new owner's repair ends after the repair of every owner queued ahead of it, with the
// queue empty after one pass for each MeaningVectorOwnerRepairBatch owners of the backlog and one
// for the new owner.
func TestAnOwnerQueuedBehindADrainsBacklogIsRepairedAfterEveryOwnerAheadOfIt(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	const backlog, held = meaningVectorsDefaultDrainRows, 5
	execFixture(t, ctx, db, "seed BKLG", `insert into projects (key, name, default_assignee) values ('BKLG', 'Backlog', 'alice@d.example')`)
	stageDefaultRows(t, db, "BKLG", 1, backlog, 1)
	execFixture(t, ctx, db, "forget the repairs the seed queued", `delete from meaning_vectors_owner_repairs`)
	mark, err := db.markMeaningVectorsDefaultWalk(ctx)
	if err != nil {
		t.Fatalf("mark the walk: %v", err)
	}
	if rows, _, err := db.queueMeaningVectorsDefaultOwners(ctx, meaningVectorsDefaultKey{}); err != nil || rows != backlog {
		t.Fatalf("the walk walked %d rows, %v; want the %d staged", rows, err, backlog)
	}
	if truncated, err := db.truncateMeaningVectorsDefault(ctx, mark); err != nil || !truncated {
		t.Fatalf("the truncate truncated %t, %v; want the partition truncated", truncated, err)
	}
	attachMeaningVectorPartitions(t, db)
	if queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); queued != backlog {
		t.Fatalf("the walk queued %d repairs, want one for each of its %d owners", queued, backlog)
	}
	execFixture(t, ctx, db, "give LABL-1 a copy with no source", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		values ('LABL', 'issue', 'LABL-1', 'LABL-1', 'user', 'old', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536))`)
	execFixture(t, ctx, db, "queue LABL-1's repair behind the backlog", `select meaning_vectors_sync_owner('issue', 'LABL-1')`)
	behind := repairCount(t, db, `select id from meaning_vectors_owner_repairs where kind = 'issue' and owner_id = 'LABL-1'`)
	execFixture(t, ctx, db, "record each repair as it ends", `
		create table public.test_repairs_ended (seq bigint generated always as identity, entry bigint not null, kind text not null, owner_id text not null);
		create function public.test_record_repair_ended() returns trigger language plpgsql as $$
		begin insert into public.test_repairs_ended (entry, kind, owner_id) values (old.id, old.kind, old.owner_id); return old; end $$;
		create trigger test_record_repair_ended after delete on public.meaning_vectors_owner_repairs
		for each row execute function public.test_record_repair_ended()`)

	holder, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	var heldIDs []int64
	if err := holder.QueryRow(ctx, `select array_agg(q.id) from (
			select id, kind, owner_id from meaning_vectors_owner_repairs order by id limit $1
		) q cross join lateral (select pg_advisory_lock(`+meaningVectorOwnerHash("q.kind", "q.owner_id")+`)) l`, held).Scan(&heldIDs); err != nil {
		t.Fatalf("hold the oldest owners: %v", err)
	}
	pass := func(n int) {
		t.Helper()
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch, DefaultMeaningVectorOwnerRepairCopies); err != nil {
			t.Fatalf("pass %d: %v", n, err)
		}
	}
	pass(1)
	if queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where id = any($1)`, heldIDs); queued != held {
		t.Fatalf("the first pass left %d of the %d held owners queued, want all of them", queued, held)
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
		t.Fatal(err)
	}
	passes := (backlog+MeaningVectorOwnerRepairBatch-1)/MeaningVectorOwnerRepairBatch + 1
	for n := 2; n <= passes; n++ {
		pass(n)
	}

	var ended, entries, owners, left int
	if err := db.Pool.QueryRow(ctx, `select count(*), count(distinct entry), count(distinct (kind, owner_id)),
		(select count(*) from meaning_vectors_owner_repairs) from test_repairs_ended`).Scan(&ended, &entries, &owners, &left); err != nil {
		t.Fatal(err)
	}
	if ended != backlog+1 || entries != backlog+1 || owners != backlog+1 || left != 0 {
		t.Fatalf("after %d passes %d repairs ended, of %d entries and %d owners, and %d entries are still queued; want each of the %d owners repaired once and none queued",
			passes, ended, entries, owners, left, backlog+1)
	}
	if early := repairCount(t, db, `select count(*) from test_repairs_ended
		where entry < $1 and seq > (select seq from test_repairs_ended where entry = $1)`, behind); early != 0 {
		t.Fatalf("LABL-1's repair ended before the repairs of %d owners queued ahead of it", early)
	}
	if copies := repairCount(t, db, `select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1'`); copies != 0 {
		t.Fatalf("LABL-1 keeps %d copies with no source after its repair, want none", copies)
	}
}
