package docs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// guardedProcess is a document service on a second store on database's database, as a process of
// the release before this one runs: its store declares that release's schema version, and the
// guard's lines and the service's own go to the GuardLines it answers.
func guardedProcess(t *testing.T, database *store.Store) (*Service, *docstest.GuardLines) {
	t.Helper()
	guarded, lines := docstest.GuardedStore(t, database, pmdoc.SchemaVersion()-1)
	service := New(Deps{Store: guarded, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: lines.Logger()})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	return service, lines
}

// floorDocument raises artifactID's read floor to this release's schema version.
func floorDocument(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if err := NewPgVersioned(database).RaiseReadFloor(context.Background(), artifactID, pmdoc.SchemaVersion()); err != nil {
		t.Fatalf("raise the document's read floor: %v", err)
	}
}

// The storage guard's line is written by the store, for every statement it refuses whichever
// writer sent it, so no writer of this package can swallow it: through a store opened at the
// release before this one's schema version, each pass below meets a document whose read floor is
// this release's, is refused once, and the store writes one line naming the guarded table. A pass
// that answers its failure answers it marked ErrStorageGuard; the block index, window and excerpt
// passes log theirs and leave the document owed. The writers of package refs, api's comment
// actions and files' backfill are sampled in their own packages' rows of this name.
//
// Negative control (the refs and api rows): a line written by these passes alone, and not by the
// store, misses the refs and comment writers.
func TestEveryGuardRefusalWritesOneLineWhateverItsWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, writer := range []struct {
		name   string
		table  string
		mapped bool
		open   func(t *testing.T) (lines *docstest.GuardLines, write func() error)
	}{
		{name: "a compaction", table: "doc_updates", mapped: true, open: func(t *testing.T) (*docstest.GuardLines, func() error) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, holdSeed)
			history := newProofHistory(t, 101)
			appendUpdates(t, NewPgVersioned(database), artifactID, history.write(holdSeed), history.write(holdWidened))
			ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
			floorDocument(t, database, artifactID)
			service, lines := guardedProcess(t, database)
			return lines, func() error {
				_, err := NewPgVersioned(service.store).compactRoom(ctx, artifactID, tailRule, true)
				return err
			}
		}},
		{name: "a settlement", table: "artifact_versions", mapped: true, open: func(t *testing.T) (*docstest.GuardLines, func() error) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, holdSeed)
			history := newProofHistory(t, 101)
			appendUpdates(t, NewPgVersioned(database), artifactID, history.write(holdSeed), history.write(holdWidened))
			floorDocument(t, database, artifactID)
			service, lines := guardedProcess(t, database)
			return lines, func() error { return service.settleOwedNow(ctx, artifactID, time.Now().Add(time.Minute)) }
		}},
		{name: "the block index pass", table: "document_block_versions", mapped: true, open: func(t *testing.T) (*docstest.GuardLines, func() error) {
			database, declared := blockIndexService(t)
			artifactID := createOwedDocument(t, database, declared, "CORE-1", "", "owed", "This paragraph cites dispatch://CORE-2.\n", "")
			settle(t, database, artifactID)
			floorDocument(t, database, artifactID)
			service, lines := guardedProcess(t, database)
			return lines, func() error {
				_, _, err := service.indexOwedDocument(ctx, owedDocument{id: artifactID, version: 1}, nil)
				return err
			}
		}},
		{name: "the window pass", table: "embeddings", open: func(t *testing.T) (*docstest.GuardLines, func() error) {
			database, declared := blockIndexService(t)
			artifactID := createOwedDocument(t, database, declared, "CORE-1", "", "windowed", "This paragraph cites dispatch://CORE-2.\n", "")
			settle(t, database, artifactID)
			if indexed, _, err := declared.indexOwedDocument(ctx, owedDocument{id: artifactID, version: 1}, nil); err != nil || !indexed {
				t.Fatalf("index the document's blocks: indexed %t, %v", indexed, err)
			}
			floorDocument(t, database, artifactID)
			service, lines := guardedProcess(t, database)
			return lines, func() error {
				_, err := service.windowDocument(ctx, artifactID)
				return err
			}
		}},
		{name: "the excerpt pass", table: "refs", open: func(t *testing.T) (*docstest.GuardLines, func() error) {
			database, declared := blockIndexService(t)
			artifactID := writeIndexedDocument(t, database, declared, "cited", "Alpha cites dispatch://CORE-2.\n")
			settle(t, database, artifactID)
			// A version past the deferral bound writes no mention row, and its words change the
			// mention's excerpt, which the pass then records.
			uploadDocumentVersion(t, database, declared, artifactID, "Alpha now cites dispatch://CORE-2 in other words.\n\n"+largeListSuffix(deferBlockIndexBlocks))
			if owed := owedVersionOfDocument(t, database, artifactID); owed != 2 {
				t.Fatalf("the large upload left the document owed at %d, want 2", owed)
			}
			floorDocument(t, database, artifactID)
			service, lines := guardedProcess(t, database)
			return lines, func() error {
				recorded, _, err := service.ReconcileReferenceExcerpts(ctx)
				if err == nil && recorded != 0 {
					return errors.New("the excerpt pass recorded the floored document's excerpts")
				}
				return err
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			lines, write := writer.open(t)
			tables, err := lines.During(write)
			if !slices.Equal(tables, []string{writer.table}) {
				t.Errorf("%s wrote storage guard lines naming %v, want one naming %s (it answered %v)", writer.name, tables, writer.table, err)
			}
			if writer.mapped && !errors.Is(err, ErrStorageGuard) {
				t.Errorf("%s answered %v, want ErrStorageGuard", writer.name, err)
			}
		})
	}
}
