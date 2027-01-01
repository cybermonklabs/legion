package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestScratchTheSwitchFunctionsApplyBehindLaterMigrations(t *testing.T) {
	t.Parallel()
	const all = 99991231235959
	const bodies = `select count(*) || ' ' || md5(string_agg(pg_get_functiondef(p.oid), '' order by p.oid::regprocedure::text))
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind = 'f'
		and (p.proname like 'search\_%' or p.proname like 'embedding%')`
	late := openEmptyTestStore(t)
	without := migrationsThrough(t, all)
	for name := range without {
		if strings.Contains(name, "20261230232000_") {
			delete(without, name)
		}
	}
	if err := late.migrate(t.Context(), without); err != nil {
		t.Fatal(err)
	}
	switchExec(t, late.Pool, activateUpkeep)
	requireSwitchText(t, late.Pool, "the later versions stand without this one", "34 later, this one false",
		`select count(*) filter (where version > 20261230232000) || ' later, this one ' || bool_or(version = 20261230232000) from schema_migrations`)
	requireSwitchText(t, late.Pool, "the older triggers before", "true", keptTriggersStand)
	if err := late.migrate(t.Context(), migrationsThrough(t, all)); err != nil {
		t.Fatal(err)
	}
	requireSwitchText(t, late.Pool, "this version after", "true", `select bool_or(version = 20261230232000)::text from schema_migrations`)
	requireSwitchText(t, late.Pool, "the older triggers after", "false", keptTriggersStand)
	requireSwitchText(t, late.Pool, "the bodies against a database migrated in order", readText(t, openTestStore(t), bodies), bodies)
}

func TestScratchAFirstActivationOpenAcrossTheFunctionsKeepsTheTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, upkeepSwitchedVersion)
	seedSwitchProject(t, store)
	insertSwitchIssue(t, store.Pool, 1, "First title")
	enqueueSwitchWindows(t, store.Pool, switchWindow{"w", "First window", []string{"w"}})
	const waiting = "embeddings document_block: First window; embeddings issue: First title; queue document_block: First window"
	requireSwitchText(t, store.Pool, "the switch before", "false", upkeepSwitched)
	requireSwitchText(t, store.Pool, "the texts before", waiting, switchTexts)
	activation := beginSwitchTx(t, store)
	switchExec(t, activation, activateUpkeep)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, migrationsThrough(t, upkeepSwitchFunctionsVersion)) }()
	waitForQueuedLock(t, store, migrationLockKey, "search_upkeep_state", "ShareRowExclusiveLock")
	requireSwitchText(t, store.Pool, "the switch while the activation is open", "false", upkeepSwitched)
	if err := activation.Commit(ctx); err != nil {
		t.Fatalf("commit the first activation: %v", err)
	}
	if err := testwait.Receive(t, "the migration to end", migrated); err != nil {
		t.Fatalf("migrate past an open first activation: %v", err)
	}
	requireSwitchText(t, store.Pool, "the switch after", "true", upkeepSwitched)
	requireSwitchText(t, store.Pool, "whether the kept triggers stand", "false", keptTriggersStand)
	requireSwitchText(t, store.Pool, "the texts after", waiting, switchTexts)
	switchExec(t, store.Pool, `update issues set title = 'Second title' where key = 'SWIT-1'`)
	enqueueSwitchWindows(t, store.Pool, switchWindow{"w", "Second window", []string{"w"}})
	requireSwitchText(t, store.Pool, "the texts written afterwards",
		"embeddings document_block: First window; embeddings issue: First title; queue document_block: Second window", switchTexts)
	requireSwitchText(t, store.Pool, "the newest mark of the issue's text", "Second title",
		`select title from search_upkeep_marks where source = 'issue_text' and key = 'SWIT-1' order by id desc limit 1`)
}
