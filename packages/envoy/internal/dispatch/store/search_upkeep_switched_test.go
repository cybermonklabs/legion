package store

import (
	"context"
	"testing"
)

const (
	upkeepSwitchedVersion = 20261230225100
	upkeepSwitchedFile    = "20261230225100_search_upkeep_switched"
)

func TestTheSwitchRecordFollowsTheActivationItsMigrationFinds(t *testing.T) {
	t.Parallel()
	requireSwitchRecordAfter(t, upkeepSwitchedVersion, []switchMigrationCase{
		{name: "never activated", switched: "false"},
		{name: "activated before", before: []string{activateUpkeep}, switched: "true"},
		{name: "an activation open across it", activationOpen: true, switched: "true"},
	})
}

func TestTheSwitchRecordAloneLeavesTheOlderUpkeepOn(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, upkeepSwitchedVersion)
	seedSwitchProject(t, store)
	switchExec(t, store.Pool, activateUpkeep)
	requireSwitchText(t, store.Pool, "the switch record", "true", upkeepSwitched)
	requireSwitchText(t, store.Pool, "whether the kept triggers stand", "true", keptTriggersStand)
	insertSwitchIssue(t, store.Pool, 1, "Written after the activation")
	requireSwitchText(t, store.Pool, "the older shape of the issue", "Written after the activation",
		`select coalesce(max(text_snapshot), '') from embeddings where kind = 'issue'`)
	switchExec(t, store.Pool, registerOlderProcess)
	requireSwitchText(t, store.Pool, "the state after an older registration", "marking=false active=false older_seen=true", upkeepSwitchState)
}

func TestTheSwitchRecordsDownFileUndoesItBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, upkeepSwitchedVersion)
	seedSwitchProject(t, store)
	if err := runDownScript(t, store, upkeepSwitchedFile, psqlStops); err != nil {
		t.Fatalf("%s.down.sql before the switch: %v", upkeepSwitchedFile, err)
	}
	if tableExists(t, store, "search_upkeep_switched") {
		t.Error("search_upkeep_switched outlived its down file")
	}
	switchExec(t, store.Pool, activateUpkeep)
	insertSwitchIssue(t, store.Pool, 1, "Written after the down file")
	requireSwitchText(t, store.Pool, "the older shape after the down file", "Written after the down file",
		`select text_snapshot from embeddings where kind = 'issue' and id = 'SWIT-1'`)
	if err := store.migrate(context.Background(), migrationsThrough(t, upkeepSwitchedVersion)); err != nil {
		t.Fatalf("apply the migration again: %v", err)
	}
	requireSwitchText(t, store.Pool, "the switch record once applied again", "true", upkeepSwitched)
}

func TestTheSwitchRecordsDownFileChangesNothingOnceSwitched(t *testing.T) {
	t.Parallel()
	requireSwitchDownChangesNothing(t, upkeepSwitchedFile, upkeepSwitchedVersion)
}

func TestTheSwitchRecordsDownFileLetsAnOpenActivationCommitAndRefuses(t *testing.T) {
	t.Parallel()
	requireSwitchDownRefusedAfterOpenActivation(t, upkeepSwitchedFile, upkeepSwitchedVersion)
}
