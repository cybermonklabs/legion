package docs

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type roomStateWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func writeRoomStateRowTx(ctx context.Context, q roomStateWriter, artifactID string, generation, head int64) error {
	if _, err := q.Exec(ctx, `
		insert into doc_room_state (artifact_id, generation, head, removed, removed_at)
		values ($1, $2, $3, false, null)
		on conflict (artifact_id) do update
		set generation = excluded.generation, head = excluded.head, removed = false, removed_at = null
	`, artifactID, generation, head); err != nil {
		return fmt.Errorf("write doc_room_state (%d, %d) of %s: %w", generation, head, artifactID, err)
	}
	return nil
}

func writeRoomStateRow(t *testing.T, q roomStateWriter, artifactID string, generation, head int64) {
	t.Helper()
	if err := writeRoomStateRowTx(testwait.Context(t), q, artifactID, generation, head); err != nil {
		t.Fatalf("%v", err)
	}
}

func replacementRows(t *testing.T, V int64, newMarkdown string, extra ...[]byte) [][]byte {
	t.Helper()
	h := newProofHistory(t, 901)
	rows := make([][]byte, 0, V)
	rows = append(rows, h.write(newMarkdown))
	rows = append(rows, extra...)
	for int64(len(rows)) < V {
		padDoc := crdt.New(crdt.WithClientID(crdt.ClientID(910 + len(rows))))
		padMap := padDoc.GetMap("pad")
		padDoc.Transact(func(txn *crdt.Transaction) {
			padMap.Set(txn, fmt.Sprintf("k%d", len(rows)), true)
		})
		rows = append(rows, crdt.EncodeStateAsUpdateV1(padDoc, nil))
	}
	return rows
}

func writeReplacedHistory(ctx context.Context, database *store.Store, artifactID string, newGen int64, rows [][]byte) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin history replacement tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, stmt := range []string{
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, stmt, artifactID); err != nil {
			return fmt.Errorf("clear stored history (%s): %w", stmt, err)
		}
	}
	for i, u := range rows {
		if _, err := tx.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed)
			values ($1, $2, $3, true)
		`, artifactID, int64(i+1), u); err != nil {
			return fmt.Errorf("insert replacement doc_updates row %d: %w", i+1, err)
		}
	}
	if err := writeRoomStateRowTx(ctx, tx, artifactID, newGen, int64(len(rows))); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit history replacement: %w", err)
	}
	return nil
}

func replaceHistoryAtSameHead(t *testing.T, database *store.Store, artifactID string, newGen, V int64, newMarkdown string, extra ...[]byte) {
	t.Helper()
	rows := replacementRows(t, V, newMarkdown, extra...)
	if err := writeReplacedHistory(testwait.Context(t), database, artifactID, newGen, rows); err != nil {
		t.Fatalf("replace the stored history of %s at generation %d: %v", artifactID, newGen, err)
	}
}

func requireSocketEndedAndReloadsNewHistory(t *testing.T, pair processPair, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	requireSocketEndedAndReloads(t, pair.taskA, pair.serverA.URL, pair.artifactID, alice, what, wantMarkdown, oldMarkdown)
}

func requireSocketEndedAndReloads(t *testing.T, service *Service, serverURL, artifactID string, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	awaitCatchUpLane(t, service)
	requireEnds(t, alice, fmt.Sprintf(
		"%s: alice's browser socket stayed open after its history was replaced (old room still resident)", what))
	reconnected := connectPeer(t, serverURL, artifactID, "alice")
	if err := reconnected.WaitForText(peerMarkdown, wantMarkdown, roomWait(t)); err != nil {
		t.Fatalf("%s: reconnected browser did not load new history %q (got %q): %v",
			what, wantMarkdown, peerMarkdown(reconnected), err)
	}
	if got := peerMarkdown(reconnected); strings.Contains(got, oldMarkdown) {
		t.Fatalf("%s: reconnected browser still holds old branch text %q in %q", what, oldMarkdown, got)
	}
}

type rebuildRaceStore struct {
	VersionedStore
	room    string
	armed   atomic.Bool
	between func()
}

func (s *rebuildRaceStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	if room == s.room && s.armed.CompareAndSwap(true, false) {
		s.between()
		return StoredLoad{}, fmt.Errorf("%w: injected unloadable history for rebuild race test", ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadRoom(ctx, room)
}

func (s *rebuildRaceStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

func (s *rebuildRaceStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	if room == s.room && s.armed.CompareAndSwap(true, false) {
		s.between()
		return LoadedDocument{}, fmt.Errorf("%w: injected unloadable history for rebuild race test", ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadForEdit(ctx, room, client)
}
