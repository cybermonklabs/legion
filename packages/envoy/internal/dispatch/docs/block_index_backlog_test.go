package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestABuildsBacklogCountsOnlyTheDocumentsItLists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	rule, higherRule := service.markingRule, service.markingRule+1
	left := createOwedDocument(t, database, service, "CORE-1", "", "left", nestedSpec("left"), "")
	settle(t, database, left)
	drainBlockIndex(t, service, "seed")
	if _, err := database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, []string{left}, higherRule); err != nil {
		t.Fatalf("mark %s at marking rule %d: %v", left, higherRule, err)
	}
	lists := 2
	for index := range lists {
		createOwedDocument(t, database, service, "CORE-1", "", fmt.Sprintf("listed-%d", index), shipItSpec, "Ship it.\n")
	}
	if listed(t, service, left) {
		t.Fatalf("the build lists %s, which a mark of rule %d holds at its stand: this test proves nothing", left, higherRule)
	}

	tick := reconcileBlockIndex(t, service, "")
	var debts int
	if err := database.Pool.QueryRow(ctx, `select count(*) from (`+refs.OwedBlockIndexDebts+`) owed`, rule).Scan(&debts); err != nil {
		t.Fatalf("read the debts: %v", err)
	}
	for reader, got := range map[string]int{
		"the owed count the tick logs (ReconcileBlockIndex)": tick.OwedDocuments,
		"refs.OwedBlockIndexDebts":                           debts,
	} {
		if got != lists {
			t.Errorf("a build of marking rule %d counts %d owed document(s) in %s, want %d, the documents it lists, which leave out %s, whose mark is of rule %d and whose stand is at its version",
				rule, got, reader, lists, left, higherRule)
		}
	}
}

func dateOwedVersion(t *testing.T, database *store.Store, artifactID string, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set created_at = $2 where artifact_id = $1`, artifactID, at); err != nil {
		t.Fatalf("date the version of %s: %v", artifactID, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBlockIndexTickReportsTheBacklogAndTheAgeOfItsOldestDocument(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	ages := []time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour}
	owed := make([]string, len(ages))
	for index, age := range ages {
		owed[index] = createOwedDocument(t, database, service, "CORE-1", "", fmt.Sprintf("spec-%d", index), shipItSpec, "Ship it.\n")
		dateOwedVersion(t, database, owed[index], now.Add(-age))
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.OwedDocuments != len(ages) || tick.LiveAhead != len(ages) {
		t.Fatalf("tick = %#v, want %d documents owed and all of them skipped as live ahead", tick, len(ages))
	}
	oldest, newest := now.Add(-ages[0]), now.Add(-ages[len(ages)-1])
	if !tick.OldestOwedDocumentAt.Equal(oldest) {
		t.Fatalf("the oldest owed document is dated %s, want %s, the oldest of the three rather than the newest (%s)",
			tick.OldestOwedDocumentAt.UTC(), oldest, newest)
	}
	if age := tick.OldestOwedDocumentAge(now); age != ages[0] {
		t.Fatalf("the oldest debt is %s old, want %s", age, ages[0])
	}

	ctx := context.Background()
	for _, document := range owed {
		settle(t, database, document)
		live, _, err := service.TextWithBlocks(ctx, document)
		if err != nil {
			t.Fatalf("read the live text of %s: %v", document, err)
		}
		nextVersionRow(t, database, document, live)
	}
	drained := reconcileBlockIndex(t, service, "")
	if drained.Documents != len(ages) || drained.OwedDocuments != 0 {
		t.Fatalf("tick = %#v, want all %d documents indexed and none owed", drained, len(ages))
	}
	if !drained.OldestOwedDocumentAt.IsZero() || drained.OldestOwedDocumentAge(now) != 0 {
		t.Fatalf("the drained tick dates its oldest debt at %s, age %s, want no debt at all",
			drained.OldestOwedDocumentAt, drained.OldestOwedDocumentAge(now))
	}
}

// If this test fails because it is brittle, delete it.
func TestADocumentWithNoVersionIsDatedByItsOwnCreation(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	made := time.Now().UTC().Truncate(time.Microsecond).Add(-5 * time.Hour)
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ('CORE-1', 'CORE', 'empty', 'empty.md', 'doc', false, '{"kind":"user","id":"alice"}', $1)
		returning id::text
	`, made).Scan(&artifactID); err != nil {
		t.Fatalf("create a document with no version: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into document_block_versions (artifact_id) select id from artifacts where kind = 'doc'
		on conflict (artifact_id) do update set version = null
	`); err != nil {
		t.Fatalf("mark every document owed a block index: %v", err)
	}

	tick := reconcileBlockIndex(t, service, "")
	if tick.Documents != 0 || tick.OwedDocuments != 1 {
		t.Fatalf("tick = %#v, want the version-less document still owed and nothing indexed", tick)
	}
	if !tick.OldestOwedDocumentAt.Equal(made) {
		t.Fatalf("the oldest owed document is dated %s, want the document's own creation %s",
			tick.OldestOwedDocumentAt.UTC(), made)
	}
}

func TestASlowCountOfTheOwedWorkStandsForSomeTicks(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	createOwedDocument(t, database, service, "CORE-1", "", "spec", shipItSpec, "Ship it.\n")
	const before = 7
	for name, tc := range map[string]struct {
		took, ago time.Duration
		want      int
	}{
		"a quick count is made again": {took: time.Millisecond, want: 1},
		"a slow count stands":         {took: time.Minute, want: before},
		"a slow count gets old":       {took: time.Minute, ago: time.Hour, want: 1},
	} {
		last := OwedCount{documents: before, took: tc.took, countedAt: time.Now().Add(-tc.ago)}
		tick, err := service.ReconcileBlockIndex(t.Context(), BlockIndexCursors{Owed: last}, liveAheadDocuments{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if tick.OwedDocuments != tc.want || tick.Cursor.Owed.documents != tc.want {
			t.Errorf("%s: the tick reports %d owed documents and hands on %d, want %d", name, tick.OwedDocuments, tick.Cursor.Owed.documents, tc.want)
		}
	}

	slow := OwedCount{documents: before, took: time.Minute, countedAt: time.Now()}
	ended, end := context.WithCancel(t.Context())
	end()
	if tick, err := service.ReconcileBlockIndex(ended, BlockIndexCursors{Owed: slow}, liveAheadDocuments{}); err == nil || tick.Cursor.Owed != slow {
		t.Errorf("a tick that ended with %v hands on the count %+v, want an error and the count it was given, %+v", err, tick.Cursor.Owed, slow)
	}
}
