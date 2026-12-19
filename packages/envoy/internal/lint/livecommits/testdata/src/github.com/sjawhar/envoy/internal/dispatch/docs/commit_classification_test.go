package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

// liveCommitRow is one row of the classification test: its name, the functions of the package it
// exercises that commit into a room, and what it does.
type liveCommitRow struct {
	name      string
	exercises []string
	run       func(t *testing.T)
}

// publishedWriteRows is what the rows of a published live write exercise.
var publishedWriteRows = []string{"Service.publishLiveWrite", "Service.publishLiveUpdate", "Service.applyCaptured"}

// repairRows is what every repair row exercises.
var repairRows = []string{"Service.applySuppressed", "rewriteLiveWith"}

// computedExercises is a list of exercises the rule cannot read.
func computedExercises() []string { return []string{"Service.computed"} }

// liveCommitRows are the rows of the classification test.
func liveCommitRows() []liveCommitRow {
	return []liveCommitRow{
		{name: "a browser update", run: func(t *testing.T) {}},
		{name: "the apply of a published agent edit", exercises: publishedWriteRows},
		{name: "the catch-up", exercises: []string{"Service.catchUpRoom", "Service.applyRemoteBatch"}},
		{name: "settlement's typed-block repair", exercises: append([]string{"settlement.commitRepairs", "rewriteLive"}, repairRows...)},
		{name: "the id backfill", exercises: append([]string{"Service.backfillBlockIDs"}, "stampBlockIDs")},
		{name: "a row of computed exercises", exercises: computedExercises()}, // want `^livecommits: a row of liveCommitRows whose exercises the rule cannot read as string constants, a package-level list of them or an append of those, so no function it exercises is held to it$`
		{"the bootstrap from the store", []string{"Service.onLoadDocument"}, nil},
	}
}

// strayRow is a row literal that liveCommitRows does not return, so the classification test never
// runs it.
var strayRow = liveCommitRow{name: "a stray row", exercises: []string{"Service.strayWrite"}}

func TestEveryCommitIntoALiveRoomIsClassifiedOnce(t *testing.T) {
	for _, row := range liveCommitRows() {
		if row.run != nil {
			t.Run(row.name, row.run)
		}
	}
}

// testCommit is a test file's commit into a document, which the rule does not read.
func testCommit(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {}) // allowed: a test file's transaction
}
