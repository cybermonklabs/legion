package store

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMergeBotFirstReadinessMigrationKeepsOnlyEffectiveHistory(t *testing.T) {
	t.Parallel()
	phaseStart := time.Now()
	var phases []string
	phase := func(name string) {
		now := time.Now()
		phases = append(phases, fmt.Sprintf("%s=%d", name, now.Sub(phaseStart).Nanoseconds()))
		phaseStart = now
	}
	t.Cleanup(func() {
		phase("cleanup")
		t.Logf("STORE_CUT_PHASES name=%s %s", t.Name(), strings.Join(phases, " "))
	})
	const before, version = 20270101190417, 20270101190419
	db := openMigratedTestStore(t, before)
	phase("open_before")
	ctx := t.Context()
	const (
		repo      = "acme/widgets"
		unknownID = "00000000-0000-0000-0000-000000000001"
		staleID   = "00000000-0000-0000-0000-000000000002"
		readyID   = "00000000-0000-0000-0000-000000000003"
		laterID   = "00000000-0000-0000-0000-000000000004"
	)
	unknownAt := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	staleAt := unknownAt.Add(24 * time.Hour)
	readyAt := staleAt.Add(24 * time.Hour)
	stageAt := staleAt.Add(12 * time.Hour)
	if _, err := db.Pool.Exec(ctx, `insert into merge_bot_marks(repo,kind,judgement) values ($1,'judgement',11)`, repo); err != nil {
		t.Fatal(err)
	}
	writeGroup := func(id string, at time.Time, judgement int, members, leftOut string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `insert into merge_bot_groups (repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
			values ($1,$2,$3,$4,'base',$5,4,$6,'stage')`, repo, id, at, judgement, members, leftOut); err != nil {
			t.Fatalf("insert proposal %s: %v", id, err)
		}
	}
	writeGroup(unknownID, unknownAt, 10, `[]`, `[{"number":7,"reason":"stack_not_proven","own_readiness":"fact_not_read"}]`)
	writeGroup(staleID, staleAt, 9, `[{"number":7,"rank":{"board_rank":"stale"}},{"number":9}]`, `[]`)
	writeGroup(readyID, readyAt, 11, `[]`, `[{"number":7,"reason":"beyond_size","rank":{"board_rank":"ready"}}]`)
	if _, err := db.Pool.Exec(ctx, `insert into merge_bot_stagings (repo,id,group_id,base_sha,members,commits,started_at)
		values ($1,'00000000-0000-0000-0000-000000000011',$2,'base',
		  '[{"number":8,"head":"0123456789abcdef0123456789abcdef01234567","rank":{"board_rank":"staging"}}]','[]',$3)`, repo, unknownID, stageAt); err != nil {
		t.Fatal(err)
	}
	phase("seed_history")
	if err := db.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("apply first-readiness migration: %v", err)
	}
	phase("backfill")
	var firstGroup, seenReady, seenUnknown time.Time
	var seenReadyID, seenUnknownID, rank, reason string
	if err := db.Pool.QueryRow(ctx, `select j.first_group_at,r.first_ready_at,r.first_ready_group::text,r.rank->>'board_rank',
		r.first_unknown_at,r.first_unknown_group::text,r.first_unknown_reason from merge_bot_first_readiness r
		join merge_bot_marks j on j.repo=r.repo and j.kind='judgement' where r.repo=$1 and r.number=7`, repo).
		Scan(&firstGroup, &seenReady, &seenReadyID, &rank, &seenUnknown, &seenUnknownID, &reason); err != nil ||
		!firstGroup.Equal(unknownAt) || !seenReady.Equal(readyAt) || seenReadyID != readyID || rank != "ready" ||
		!seenUnknown.Equal(unknownAt) || seenUnknownID != unknownID || reason != "stack_not_proven" {
		t.Fatalf("backfill of #7 = group %v, ready %v %s %q, unknown %v %s %q, err %v", firstGroup, seenReady, seenReadyID, rank, seenUnknown, seenUnknownID, reason, err)
	}
	if err := db.Pool.QueryRow(ctx, `select first_ready_at,first_ready_group::text,rank->>'board_rank'
		from merge_bot_first_readiness where repo=$1 and number=8`, repo).Scan(&seenReady, &seenReadyID, &rank); err != nil ||
		!seenReady.Equal(stageAt) || seenReadyID != unknownID || rank != "staging" {
		t.Fatalf("backfill of #8 = ready %v %s %q, err %v", seenReady, seenReadyID, rank, err)
	}
	var stalePresent bool
	if err := db.Pool.QueryRow(ctx, `select exists(select from merge_bot_first_readiness where repo=$1 and number=9)`, repo).
		Scan(&stalePresent); err != nil || stalePresent {
		t.Fatalf("backfill from lower judgement = %t, %v, want absent", stalePresent, err)
	}
	phase("check_history")
	laterAt := readyAt.Add(time.Hour)
	writeGroup(laterID, laterAt, 12, `[{"number":7},{"number":9}]`, `[]`)
	for _, want := range []struct {
		number int
		at     time.Time
		id     string
	}{{7, readyAt, readyID}, {9, laterAt, laterID}} {
		if err := db.Pool.QueryRow(ctx, `select first_ready_at,first_ready_group::text from merge_bot_first_readiness
			where repo=$1 and number=$2`, repo, want.number).Scan(&seenReady, &seenReadyID); err != nil ||
			!seenReady.Equal(want.at) || seenReadyID != want.id {
			t.Errorf("first readiness of #%d after old writer's insert = %v %s %v, want %v %s", want.number, seenReady, seenReadyID, err, want.at, want.id)
		}
	}
	phase("write_and_check_later_group")
}

func TestMergeBotFirstReadinessTriggerMatchesBackfill(t *testing.T) {
	t.Parallel()
	const before, version = 20270101190417, 20270101190419
	ctx := t.Context()
	live := openMigratedTestStore(t, before)
	history := openMigratedTestStore(t, before)
	migrations := migrationsThrough(t, version)

	if err := live.migrate(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	recordGroup := func(db *Store, values string) {
		t.Helper()
		execFixture(t, ctx, db, "record a group", `insert into merge_bot_groups
			(repo,id,pass_at,judgement,base_sha,members,size,left_out,mode) values `+values)
	}
	for _, db := range []*Store{live, history} {
		execFixture(t, ctx, db, "seed latest judgement", `insert into merge_bot_marks(repo,kind,judgement) values ('acme/widgets','judgement',13)`)
		for _, values := range []string{
			`('acme/widgets','00000000-0000-0000-0000-000000000001','2026-10-01 UTC',10,'base','[{"number":7}]',4,'[]','stage')`,
			`('acme/widgets','00000000-0000-0000-0000-000000000003','2026-10-03 UTC',12,'base','[{"number":8,"rank":{"board_rank":"ready"}}]',4,'[]','stage')`,
			`('acme/widgets','00000000-0000-0000-0000-000000000002','2026-10-02 UTC',11,'base','[{"number":9}]',4,'[]','stage')`,
			`('acme/widgets','00000000-0000-0000-0000-000000000004','2026-10-04 UTC',11,'base','[{"number":10,"rank":{"board_rank":"stale"}}]',4,'[]','stage')`,
			`('acme/widgets','00000000-0000-0000-0000-000000000005','2026-10-03 UTC',11,'base','[]',4,'[{"number":11,"reason":"fact_not_read"}]','stage')`,
			`('acme/widgets','00000000-0000-0000-0000-000000000000','2026-10-03 UTC',12,'base','[{"number":12}]',4,'[]','stage')`,
			`('acme/widgets','00000000-0000-0000-0000-000000000006','2026-10-05 UTC',12,'base','[{"number":10,"rank":{"board_rank":"rechecked"}}]',4,'[]','stage')`,
		} {
			recordGroup(db, values)
		}
		execFixture(t, ctx, db, "seed retroactive judgement", `insert into merge_bot_marks(repo,kind,judgement) values ('acme/retro','judgement',10)`)
		recordGroup(db, `('acme/retro','00000000-0000-0000-0000-00000000000a','2026-10-01 UTC',10,'base',
			'[{"number":21,"rank":{"board_rank":"pruned"}}]',4,'[{"number":22,"reason":"not_judged","rank":{"board_rank":"pruned"}}]','stage')`)
		recordGroup(db, `('acme/retro','00000000-0000-0000-0000-00000000000d','2026-10-01 12:00 UTC',10,'base',
			'[{"number":24}]',4,'[{"number":23,"reason":"not_judged"}]','stage')`)
		recordGroup(db, `('acme/retro','00000000-0000-0000-0000-00000000000c','2026-10-03 UTC',10,'recheck',
			'[{"number":20,"rank":{"board_rank":"stale"}},{"number":22,"rank":{"board_rank":"stale"}},{"number":23,"rank":{"board_rank":"stale"}},{"number":26,"rank":{"board_rank":"stale"}}]',4,
			'[{"number":24,"reason":"fact_not_read","rank":{"board_rank":"stale"}},{"number":28,"reason":"fact_not_read"},{"number":30,"reason":"not_ready","rank":{"board_rank":"stale"}},{"number":31,"reason":"fact_not_read"}]','stage')`)
		execFixture(t, ctx, db, "record staging independently of its proposal", `
			insert into merge_bot_stagings (repo,id,group_id,base_sha,members,commits,started_at)
			values ('acme/retro','00000000-0000-0000-0000-00000000000e','00000000-0000-0000-0000-00000000000c',
			  'base','[{"number":25,"rank":{"board_rank":"staged"}},{"number":26,"rank":{"board_rank":"staged"}},{"number":28,"rank":{"board_rank":"staged"}}]','[]','2026-10-04 UTC')`)
		if db == live {
			execFixture(t, ctx, db, "prune the first proposal after its evidence is saved",
				`delete from merge_bot_groups where repo='acme/retro' and id='00000000-0000-0000-0000-00000000000a'`)
		}
		execFixture(t, ctx, db, "advance judgement before writing the newly judged pass",
			`update merge_bot_marks set judgement=11 where repo='acme/retro' and kind='judgement'`)
		recordGroup(db, `('acme/retro','00000000-0000-0000-0000-00000000000b','2026-10-02 UTC',11,'base',
			'[{"number":21},{"number":23},{"number":25,"rank":{"board_rank":"judged"}}]',4,'[]','stage')`)
		recordGroup(db, `('acme/retro','00000000-0000-0000-0000-00000000000f','2026-10-05 UTC',11,'base',
			'[]',4,'[{"number":32,"reason":"not_judged"}]','stage')`)
		recordGroup(db, `('acme/retro','00000000-0000-0000-0000-000000000010','2026-10-05 UTC',11,'base',
			'[{"number":33}]',4,'[]','stage')`)
	}
	if err := history.migrate(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	read := func(db *Store, repo string) ([]int32, string) {
		t.Helper()
		var numbers []int32
		var rows string
		err := db.Pool.QueryRow(ctx, `
			select array_agg(number order by number), coalesce(jsonb_agg(to_jsonb(r) order by number)::text,'[]')
			from merge_bot_first_readiness r where repo=$1`, repo).Scan(&numbers, &rows)
		if err != nil {
			t.Fatal(err)
		}
		return numbers, rows
	}
	for repo, want := range map[string][]int32{
		"acme/widgets": {7, 8, 9, 10},
		"acme/retro":   {21, 22, 23, 24, 25, 26, 28, 33},
	} {
		numbers, backfill := read(history, repo)
		if !reflect.DeepEqual(numbers, want) {
			t.Fatalf("%s backfill kept pull requests %v, want %v", repo, numbers, want)
		}
		liveNumbers, recorded := read(live, repo)
		if recorded != backfill {
			t.Errorf("%s live pull requests %v differ from backfill %v\nlive: %s\nbackfill: %s", repo, liveNumbers, numbers, recorded, backfill)
		}
	}
}

func TestMergeBotFirstReadinessFillLetsReadsAndSavesRunAndRepairsADisplacedProposal(t *testing.T) {
	t.Parallel()
	const tables, fill = 20270101190418, 20270101190419
	db := openMigratedTestStore(t, tables-1)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()

	execFixture(t, ctx, db, "seed the proposal that the fill reads", `
		insert into pull_request_heads (repo,number,head_sha,state) values ('acme/widgets',7,'head-7','open');
		insert into merge_bot_marks (repo,kind,judgement) values ('acme/widgets','judgement',10);
		insert into merge_bot_groups (repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
		values ('acme/widgets','00000000-0000-0000-0000-000000000001','2026-10-01 UTC',10,'base','[{"number":7}]',4,'[]','stage');
		-- An earlier proposal that no later judgement displaces: #10 is in it, and #11 cools down, which counts as ready.
		insert into merge_bot_groups (repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
		values ('acme/widgets','00000000-0000-0000-0000-000000000005','2026-09-30 UTC',10,'base','[{"number":10}]',4,
			'[{"number":11,"head":"head-11","reason":"cooling_down"}]','stage');`)
	if err := db.migrate(ctx, migrationsThrough(t, tables)); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "install a pause after the fill reads the history", `
		create function test_pause_readiness_fill() returns event_trigger language plpgsql as $$
		begin
			if exists (select from pg_event_trigger_ddl_commands() where object_identity like '%.merge_bot_fill_readiness') then
				perform pg_advisory_xact_lock(672253567);
			end if;
		end $$;
		create event trigger test_pause_readiness_fill on ddl_command_end
		when tag in ('CREATE TABLE AS') execute function test_pause_readiness_fill();`)
	gate, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	defer func() {
		cancel()
		_ = gate.Rollback(context.Background())
		running.Wait()
	}()
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(672253567)`); err != nil {
		t.Fatal(err)
	}
	gatePID := int32(BackendPID(gate))
	migrated := make(chan error, 1)
	running.Go(func() { migrated <- db.migrate(ctx, migrationsThrough(t, fill)) })
	testwait.Until(t, "the fill to read the history and wait on the advisory lock", func() (uint32, bool) {
		select {
		case err := <-migrated:
			t.Fatalf("migration returned before reaching the fill pause: %v", err)
		default:
		}
		var pid uint32
		err := db.Pool.QueryRow(ctx, `
			select coalesce((select l.pid from pg_locks l where l.locktype='advisory' and not l.granted
				and l.pid in (`+runnerBackend+`) and $2=any(pg_blocking_pids(l.pid))),0)`, migrationLockKey, gatePID).Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})

	// While the fill has read the history and not yet written it, reads and saves wait for
	// nothing: a save that waited 3 s would break the migration off.
	for _, query := range []string{
		"select count(*) from pull_request_heads where repo='acme/widgets'",
		"select count(*) from merge_bot_marks where repo='acme/widgets'",
		// A newer judgement of the first pass displaces the proposal that gave #7 its first
		// readiness in the history that the fill read.
		`insert into merge_bot_groups (repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
		 values ('acme/widgets','00000000-0000-0000-0000-000000000004','2026-10-01 UTC',11,'base','[]',4,'[]','stage')`,
		`insert into merge_bot_groups (repo,id,pass_at,judgement,base_sha,members,size,left_out,mode)
		 values ('acme/widgets','00000000-0000-0000-0000-000000000002','2026-10-02 UTC',12,'base','[{"number":8}]',4,'[]','stage')`,
		`insert into merge_bot_stagings (repo,id,group_id,base_sha,members,commits,started_at)
		 values ('acme/widgets','00000000-0000-0000-0000-000000000003','00000000-0000-0000-0000-000000000001',
			'base','[{"number":9}]','[]','2026-10-03 UTC')`,
		// A repository holds one staging in flight at a time, so ...0003 ends before the next starts.
		`update merge_bot_stagings set ended_at='2026-10-03 UTC'
		 where repo='acme/widgets' and id='00000000-0000-0000-0000-000000000003'`,
		// A later staging of #10 writes its row first; the fill keeps the earlier time of the history.
		`insert into merge_bot_stagings (repo,id,group_id,base_sha,members,commits,started_at)
		 values ('acme/widgets','00000000-0000-0000-0000-000000000006','00000000-0000-0000-0000-000000000005',
			'base','[{"number":10}]','[]','2026-10-04 UTC')`,
	} {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `set local lock_timeout='1s'`); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, query); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s while the fill holds its history: %v, want no wait", query, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the fill to commit", migrated); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Pool.Query(ctx, `select number, coalesce(first_ready_group::text,''),
		coalesce(to_char(first_ready_at at time zone 'UTC','YYYY-MM-DD'),'') from merge_bot_first_readiness
		where repo='acme/widgets' order by number`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var number int
		var group, readyOn string
		if err := rows.Scan(&number, &group, &readyOn); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("#%d %s %s", number, group, readyOn))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// #7's proposal was displaced before the fill wrote it, so #7 keeps no first readiness; #10
	// keeps the history's time, earlier than its staging's; #11 was ready while it cooled down.
	want := []string{
		"#8 00000000-0000-0000-0000-000000000002 2026-10-02",
		"#9 00000000-0000-0000-0000-000000000001 2026-10-03",
		"#10 00000000-0000-0000-0000-000000000005 2026-09-30",
		"#11 00000000-0000-0000-0000-000000000005 2026-09-30",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("first readiness after the fill = %q, want %q", got, want)
	}
}
