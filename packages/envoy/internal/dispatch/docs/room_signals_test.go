//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestEachCommittedDocumentChangeSendsItsSignals: a transaction that announces a change of a
// document's stored state sends the change on the room bus once it has committed. A head signal
// carries the generation and the head that doc_room_state then holds. A prune commits twice and
// announces twice. A transaction that rolls back sends nothing.
func TestEachCommittedDocumentChangeSendsItsSignals(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rooms := docstest.NewSignalRecorder()
	service := newMeteredService(t, database, metrics.New(), func(deps *Deps) { deps.Rooms = rooms })
	released := make(chan string, 64)
	service.persistence.pgVersioned().afterAppendRelease = func(room string) {
		select {
		case released <- room:
		default:
			t.Errorf("the test read no append release note for %s", room)
		}
	}
	writer := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	paragraph := []model.EditOp{{Op: "insert", After: "end", Markdown: "Another paragraph."}}

	written := func(t *testing.T, artifactID string) {
		t.Helper()
		seedServiceText(t, service, artifactID, "First.\n")
		if _, err := joinedApplyOps(service, artifactID, paragraph, writer, nil); err != nil {
			t.Fatalf("write the document's second update: %v", err)
		}
	}
	unidentified := func(t *testing.T, artifactID string) {
		t.Helper()
		seedUnidentifiedProofDocument(t, database, artifactID, "Unidentified.")
	}
	rows := []struct {
		name    string
		seed    func(t *testing.T, artifactID string)
		write   func(t *testing.T, artifactID string)
		changes []roombus.Change
	}{
		{
			name: "a joined write", seed: written, changes: []roombus.Change{roombus.ChangeHead},
			write: func(t *testing.T, artifactID string) {
				if _, err := joinedApplyOps(service, artifactID, paragraph, writer, nil); err != nil {
					t.Fatalf("the joined write: %v", err)
				}
			},
		},
		{
			name: "a joined write that rolls back", seed: written,
			write: func(t *testing.T, artifactID string) {
				refused := errors.New("the write rolls back")
				if err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.ApplyOps(ctx, artifactID, paragraph, writer, nil); err != nil {
						return err
					}
					return refused
				}); !errors.Is(err, refused) {
					t.Fatalf("the joined write answered %v, want its own refusal", err)
				}
			},
		},
		{
			name: "a browser append", changes: []roombus.Change{roombus.ChangeHead},
			seed: func(t *testing.T, artifactID string) {
				written(t, artifactID)
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				waitForLandedAppends(t, service, artifactID)
			},
			write: func(t *testing.T, artifactID string) {
				editAsPeer(t, service, artifactID, appendBlocks(t, "A browser's paragraph.\n"))
				for testwait.Receive(t, "the browser append to return", released) != artifactID {
				}
			},
		},
		{
			name: "an append outside a room", seed: written, changes: []roombus.Change{roombus.ChangeHead},
			write: func(t *testing.T, artifactID string) {
				if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, paragraphUpdate()); err != nil {
					t.Fatalf("the append: %v", err)
				}
			},
		},
		{
			name: "a settlement's stamp", seed: unidentified, changes: []roombus.Change{roombus.ChangeHead},
			write: func(t *testing.T, artifactID string) { settleCurrentGeneration(t, service, artifactID) },
		},
		{
			name: "a block-id backfill's stamp", seed: unidentified, changes: []roombus.Change{roombus.ChangeHead},
			write: func(t *testing.T, artifactID string) {
				if report := service.backfillBlockIDs(context.Background(), artifactID); report.Err != nil || report.Stamped == 0 {
					t.Fatalf("the backfill answered %+v, want a stamp", report)
				}
			},
		},
		{
			name: "a joined rebuild", seed: written, changes: []roombus.Change{roombus.ChangeHead},
			write: func(t *testing.T, artifactID string) {
				generation, head := docRoomStateRow(t, database, artifactID)
				if err := joinedWrite(service, func(ctx context.Context) error {
					tx := ledgerFrom(ctx).tx
					_, err := service.persistence.RebuildTx(ctx, tx, artifactID, persistence.Version(head), generation, paragraphUpdate(),
						judged(t, service.persistence.pgVersioned(), tx, artifactID))
					return err
				}); err != nil {
					t.Fatalf("the joined rebuild: %v", err)
				}
			},
		},
		{
			name: "a prune", seed: written, changes: []roombus.Change{roombus.ChangeHead, roombus.ChangeHead},
			write: func(t *testing.T, artifactID string) {
				if err := service.persistence.pgVersioned().PruneAfter(context.Background(), artifactID, 1, nil); err != nil {
					t.Fatalf("the prune: %v", err)
				}
			},
		},
		{
			name: "a history delete", seed: written, changes: []roombus.Change{roombus.ChangeHead},
			write: func(t *testing.T, artifactID string) {
				if err := service.persistence.pgVersioned().Delete(context.Background(), artifactID); err != nil {
					t.Fatalf("the history delete: %v", err)
				}
			},
		},
		{
			name: "a joined removal", seed: written, changes: []roombus.Change{roombus.ChangeRemoved},
			write: func(t *testing.T, artifactID string) {
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := AnnounceDocumentRemoved(ctx, ledgerFrom(ctx).tx, artifactID)
					return err
				}); err != nil {
					t.Fatalf("the joined removal: %v", err)
				}
			},
		},
		{
			name: "a removal that no ledger knows", seed: written, changes: []roombus.Change{roombus.ChangeRemoved},
			write: func(t *testing.T, artifactID string) {
				ctx := testwait.Context(t)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the removal: %v", err)
				}
				defer tx.Rollback(ctx)
				removed, err := AnnounceDocumentRemoved(ctx, tx, artifactID)
				if err != nil {
					t.Fatalf("announce the removal: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the removal: %v", err)
				}
				service.PublishRoomSignals(removed)
			},
		},
		{
			name: "a joined retirement", seed: written, changes: []roombus.Change{roombus.ChangeRetired},
			write: func(t *testing.T, artifactID string) {
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := RetireDocument(ctx, ledgerFrom(ctx).tx, events.NewBroker(), artifactID, writer, "The test retires it.")
					return err
				}); err != nil {
					t.Fatalf("the joined retirement: %v", err)
				}
			},
		},
	}

	sent := func(t *testing.T) []roombus.Signal {
		t.Helper()
		fence := roombus.Signal{Room: uuid.NewString(), Change: roombus.ChangeHead}
		service.roomBus.PublishSignal(fence)
		return rooms.TakeBefore(t, fence)
	}
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			artifactID := createIssueDocument(t, database, index+1, "# Signalled")
			row.seed(t, artifactID)
			sent(t)
			row.write(t, artifactID)
			got := sent(t)

			generation, head := docRoomStateRow(t, database, artifactID)
			var want []roombus.Signal
			for _, change := range row.changes {
				signal := roombus.Signal{Room: artifactID, Sender: service.processID, Change: change}
				if change == roombus.ChangeHead {
					signal.Generation, signal.Head = generation, uint64(head)
				}
				want = append(want, signal)
			}
			if !slices.Equal(got, want) {
				t.Errorf("the bus carried %+v, want %+v", got, want)
			}
		})
	}
}
