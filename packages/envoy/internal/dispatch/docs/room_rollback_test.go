package docs

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type rollbackRoomState struct {
	vector   []byte
	live     string
	stored   string
	versions int
}

func rollbackCapture(t *testing.T, service *Service, artifactID string) rollbackRoomState {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	return rollbackRoomState{
		vector:   crdt.EncodeStateVector(room.StateVector()),
		live:     documentText(t, service, artifactID),
		stored:   storedMarkdown(t, service.store, artifactID),
		versions: latestVersionNumber(t, service, artifactID),
	}
}

func (before rollbackRoomState) requireUnchanged(t *testing.T, what string, after rollbackRoomState) {
	t.Helper()
	if !bytes.Equal(before.vector, after.vector) {
		t.Errorf("after %s the room's state vector moved; want the room as it was", what)
	}
	if before.live != after.live {
		t.Errorf("after %s the room renders\n%s\nwant\n%s", what, after.live, before.live)
	}
	if before.stored != after.stored {
		t.Errorf("after %s the stored document renders\n%s\nwant\n%s", what, after.stored, before.stored)
	}
	if before.versions != after.versions {
		t.Errorf("after %s the document is at version %d, want %d", what, after.versions, before.versions)
	}
}

// TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged: a refusal made after the operation's
// change, a panic after its change, and a rollback of the transaction after its write phase each
// leave the room, the stored document and its versions as they were, and the operation after a
// refusal or a panic in the same transaction is taken on the document the room holds.
func TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged(t *testing.T) {
	t.Parallel()
	next := []model.EditOp{{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph still holds"}}
	rolled := errors.New("the row rolls its transaction back, so nothing it took commits")

	t.Run("a refusal after the change", func(t *testing.T) {
		t.Parallel()
		service, artifactID := readPointGuardWarmService(t)
		before := rollbackCapture(t, service, artifactID)
		heavy := model.Actor{Kind: "user", ID: "s" + strings.Repeat("a", maxAnchorBytes)}
		err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy", By: heavy}, "Alpha paragraph holds", nil); !errors.Is(err, ErrDocumentTooLarge) {
				t.Fatalf("the heavy mark answered %v, want the growth refusal", err)
			}
			before.requireUnchanged(t, "the refused mark", rollbackCapture(t, service, artifactID))
			outcome, err := service.ApplyOps(ctx, artifactID, next, readPointGuardAgent, nil)
			if err != nil || !outcome.Changed {
				t.Fatalf("the operation after the refusal answered %v (changed %t), want it taken", err, outcome.Changed)
			}
			return rolled
		})
		if !errors.Is(err, rolled) {
			t.Fatalf("the row's transaction answered %v, want it rolled back", err)
		}
		before.requireUnchanged(t, "the rolled-back transaction", rollbackCapture(t, service, artifactID))
	})

	t.Run("a panic after the change", func(t *testing.T) {
		t.Parallel()
		const marker = "PANICKED"
		service, artifactID := readPointGuardWarmService(t)
		before := rollbackCapture(t, service, artifactID)
		err := joinedWrite(service, func(ctx context.Context) error {
			panicking := func() { panic("the row panics after the speculative mutation") }
			service.afterSpeculativeMutation.Store(&panicking)
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: marker + " Alpha paragraph holds"}}, readPointGuardAgent, nil)
			service.afterSpeculativeMutation.Store(nil)
			if err == nil || !strings.Contains(err.Error(), "document mutation panicked") {
				t.Fatalf("the panicking edit answered %v, want the panic", err)
			}
			before.requireUnchanged(t, "the panicked edit", rollbackCapture(t, service, artifactID))
			outcome, err := service.ApplyOps(ctx, artifactID, next, readPointGuardAgent, nil)
			if err != nil || !outcome.Changed {
				t.Fatalf("the operation after the panic answered %v (changed %t), want it taken", err, outcome.Changed)
			}
			if strings.Contains(outcome.Written, marker) {
				t.Fatalf("the operation after the panic read back %q, which holds the panicked text", outcome.Written)
			}
			return rolled
		})
		if !errors.Is(err, rolled) {
			t.Fatalf("the row's transaction answered %v, want it rolled back", err)
		}
		before.requireUnchanged(t, "the rolled-back transaction", rollbackCapture(t, service, artifactID))
	})

	t.Run("a SQL rollback after the write phase", func(t *testing.T) {
		t.Parallel()
		service, artifactID := readPointGuardWarmService(t)
		before := rollbackCapture(t, service, artifactID)
		ctx := context.Background()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the row's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph firmly holds"}}, readPointGuardAgent, nil); err != nil {
			t.Fatalf("the edit the rollback follows: %v", err)
		}
		version, err := service.SnapshotVersion(joined, artifactID, readPointGuardAgent)
		if err != nil {
			t.Fatalf("the version the rollback follows: %v", err)
		}
		read := errors.New("the row's read of the version the write phase wrote fails")
		err = ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var rows int
			if err := tx.QueryRow(ctx, `
				select count(*) from artifact_versions where artifact_id = $1 and number = $2
			`, artifactID, version.Version.Number).Scan(&rows); err != nil {
				return err
			}
			if rows != 1 {
				t.Errorf("the write phase wrote %d rows of version %d, want one", rows, version.Version.Number)
			}
			return read
		})
		if !errors.Is(err, read) {
			t.Fatalf("the commit answered %v, want the row's failed read", err)
		}
		before.requireUnchanged(t, "the rollback after the write phase", rollbackCapture(t, service, artifactID))
	})
}
