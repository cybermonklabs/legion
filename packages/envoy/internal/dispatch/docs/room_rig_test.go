package docs

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func judged(t *testing.T, versioned *PgVersioned, q store.Queryer, artifactID string) roomowner.Claim {
	t.Helper()
	claim, err := versioned.owners.Judge(testwait.Context(t), q, artifactID)
	if err != nil {
		t.Fatalf("judge the document's owner: %v", err)
	}
	return claim
}

func takeFromAnyOwner(versioned *PgVersioned) *PgVersioned {
	versioned.owners = roomowner.New(uuid.NewString(), func(context.Context, string) error { return roombus.ErrOwnerGone })
	return versioned
}

func newTakingProcess(database *store.Store) *PgVersioned {
	return takeFromAnyOwner(storeOfAnotherProcess(database))
}

func inFlightVersions(cursor *roomCursor) []int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return slices.Clone(cursor.inFlight)
}

func residentCursor(t *testing.T, service *Service, room string) *roomCursor {
	t.Helper()
	live := service.srv.GetDoc(room)
	if live == nil {
		t.Fatal("no room is resident")
	}
	cursor := service.cursorOf(live)
	if cursor == nil {
		t.Fatal("the resident room lists no cursor")
	}
	return cursor
}

func holdFirst(t *testing.T, room string) (hook func(name string), entered <-chan struct{}, release func()) {
	t.Helper()
	held, at := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	release = func() { closed.Do(func() { close(held) }) }
	testcleanup.Add(t, release)
	hook = func(name string) {
		first := false
		if name == room {
			once.Do(func() { first = true })
		}
		if !first {
			return
		}
		close(at)
		<-held
	}
	return hook, at, release
}

func docRoomStateRow(t *testing.T, database *store.Store, artifactID string) (generation, head int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select generation, head from doc_room_state where artifact_id = $1
	`, artifactID).Scan(&generation, &head); err != nil {
		t.Fatalf("read the document's room state row: %v", err)
	}
	return generation, head
}

func storedUpdatesInOrder(t *testing.T, database *store.Store, artifactID string) [][]byte {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select update from doc_updates where artifact_id = $1 order by version
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document's stored updates: %v", err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("collect the document's stored updates: %v", err)
	}
	return updates
}

func documentOfStoredRows(t *testing.T, database *store.Store, artifactID string) *crdt.Doc {
	t.Helper()
	document := newDocumentCopy()
	for _, update := range storedUpdatesInOrder(t, database, artifactID) {
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("read the stored document: %v", err)
		}
	}
	return document
}

func pruneAsTheBuildBefore(t *testing.T, database *store.Store, artifactID string, target int64) {
	t.Helper()
	ctx := testwait.Context(t)
	checkpoint := []struct {
		what      string
		statement string
		args      []any
	}{{
		what: "checkpoint the build before's prune",
		statement: `
			insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, null)
			on conflict (artifact_id) do update set ceiling = excluded.ceiling, state = excluded.state`,
		args: []any{artifactID, target},
	}}
	finish := []struct {
		what      string
		statement string
		args      []any
	}{{
		what:      "delete the updates the build before's prune takes out",
		statement: `delete from doc_updates where artifact_id = $1 and version > $2`,
		args:      []any{artifactID, target},
	}, {
		what:      "clear the build before's prune checkpoint",
		statement: `delete from doc_checkpoints where artifact_id = $1`,
		args:      []any{artifactID},
	}}
	for _, steps := range [][]struct {
		what      string
		statement string
		args      []any
	}{checkpoint, finish} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the build before's prune: %v", err)
		}
		if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("lock the document for the build before's prune: %v", err)
		}
		for _, step := range steps {
			if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("%s: %v", step.what, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the build before's prune: %v", err)
		}
	}
}

func renderDocument(doc *crdt.Doc) (string, error) {
	tree, err := treeOf(doc)
	if err != nil {
		return "", err
	}
	return documentMarkdown(tree)
}

func (c *roomCatchUps) catchUp(ctx context.Context, room string) {
	c.catchUpFor(ctx, room, catchUpAsked)
}

func (s *Service) waitForPendingUpdates(ctx context.Context, room string) error {
	return s.waitForRoomIdle(ctx, room, (*roomState).pendingLocked)
}

func closeDocumentRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if service.srv.GetDoc(artifactID) == nil {
		return
	}
	if err := closeRoomJoined(t, service, artifactID, true); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	waitForNoLiveDocument(t, service, artifactID)
}

type forkReadsMode struct {
	name string
	cold bool
}

func (m forkReadsMode) prepare(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if !m.cold {
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		return
	}
	closeDocumentRoom(t, service, artifactID)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("a room still holds the document")
	}
}

func (m forkReadsMode) requireForkedAs(t *testing.T, ctx context.Context, artifactID string) *liveWrite {
	t.Helper()
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write")
	}
	if write.cold != m.cold && write.fork != nil {
		t.Fatalf("the write forked cold = %t, want %t", write.cold, m.cold)
	}
	return write
}

func armSettlement(service *Service, artifactID string) {
	if service.stopping.Load() || service.shuttingDown(artifactID) {
		return
	}
	state := service.lockState(artifactID)
	defer service.unlockState(artifactID, state)
	service.scheduleSettleAfterLocked(artifactID, state, 0)
}

func storedLogOf(t *testing.T, service *Service, id string) storedLog {
	t.Helper()
	stored, err := readStoredLog(context.Background(), service.store.Pool, id)
	if err != nil {
		t.Fatalf("read the stored rows of %s: %v", id, err)
	}
	return stored
}

func storedBytes(t *testing.T, service *Service, id string) int64 {
	t.Helper()
	return storedLogOf(t, service, id).bytes
}
