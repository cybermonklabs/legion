package store

import (
	"testing"
	"time"
)

func TestMergeBotFirstReadinessMigrationKeepsOnlyEffectiveHistory(t *testing.T) {
	t.Parallel()
	const version = 20261228024527
	db := openMigratedTestStore(t, version-1)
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
	if _, err := db.Pool.Exec(ctx, `insert into merge_bot_judgements(repo,judgement) values ($1,11)`, repo); err != nil {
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
	if err := db.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("apply first-readiness migration: %v", err)
	}
	var firstGroup, seenReady, seenUnknown time.Time
	var seenReadyID, seenUnknownID, rank, reason string
	if err := db.Pool.QueryRow(ctx, `select j.first_group_at,r.first_ready_at,r.first_ready_group::text,r.rank->>'board_rank',
		r.first_unknown_at,r.first_unknown_group::text,r.first_unknown_reason from merge_bot_first_readiness r
		join merge_bot_judgements j using (repo) where r.repo=$1 and r.number=7`, repo).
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
}
