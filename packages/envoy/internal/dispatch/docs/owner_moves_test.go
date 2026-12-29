package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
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

func compactAsTheBuildBefore(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	ctx := testwait.Context(t)
	standing, err := roomowner.Read(ctx, database.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the ownership that the build before leaves as it is: %v", err)
	}
	deleted, err := newTakingProcess(database).Compact(ctx, artifactID, 1)
	if err != nil {
		t.Fatalf("compact as the build before: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update doc_room_state set owner = nullif($2::text, '')::uuid, owner_fence = $3 where artifact_id = $1
	`, artifactID, standing.Owner, standing.Fence); err != nil {
		t.Fatalf("leave the ownership as the build before does: %v", err)
	}
	return deleted
}

type ownerBoard struct {
	mu   sync.Mutex
	gone map[string]bool
}

func newOwnerBoard(services ...*Service) *ownerBoard {
	board := &ownerBoard{gone: make(map[string]bool)}
	for _, service := range services {
		owners := roomowner.New(service.processID, board.probe)
		service.roomOwners = owners
		service.persistence.pgVersioned().owners = owners
	}
	return board
}

func (b *ownerBoard) probe(_ context.Context, process string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gone[process] {
		return roombus.ErrOwnerGone
	}
	return nil
}

func (b *ownerBoard) closeSubscription(service *Service) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gone[service.processID] = true
}

type ownerMove struct {
	processPair
	board      *ownerBoard
	alice, bob *docstest.Peer
	parked     chan struct{}
	goOn       func()
	resumed    chan struct{}
	markers    []string
}

func newOwnerMove(t *testing.T) *ownerMove {
	t.Helper()
	pair := newProcessPair(t)
	move := &ownerMove{
		processPair: pair, board: newOwnerBoard(pair.taskA, pair.taskB),
		parked: make(chan struct{}), resumed: make(chan struct{}),
	}
	move.goOn = sync.OnceFunc(func() { close(move.resumed) })
	pair.runRoomSync(t)
	move.alice = pair.openReader(t, pair.serverA, "alice")
	move.bob = pair.openReader(t, pair.serverB, "bob")
	move.append(t, "before")
	testcleanup.Add(t, move.goOn)
	return move
}

func (m *ownerMove) park() {
	close(m.parked)
	<-m.resumed
}

func (m *ownerMove) append(t *testing.T, when string) []string {
	t.Helper()
	var added []string
	for round := range 2 {
		for _, browser := range []struct {
			name string
			peer *docstest.Peer
		}{{"alice", m.alice}, {"bob", m.bob}} {
			marker := fmt.Sprintf("%s-%s-%dx", when, browser.name, round)
			sendTreeEdit(t, browser.peer, appendBlocks(t, marker+"\n"))
			testwait.Until(t, browser.name+"'s edit to be stored", func() (string, bool) {
				stored := storedMarkdown(t, m.database, m.artifactID)
				return stored, strings.Contains(stored, marker)
			})
			added = append(added, marker)
		}
	}
	m.markers = append(m.markers, added...)
	return added
}

func (m *ownerMove) requireOwner(t *testing.T, want string, when string) int64 {
	t.Helper()
	standing, err := roomowner.Read(testwait.Context(t), m.database.Pool, m.artifactID)
	if err != nil || standing.Owner != want {
		t.Fatalf("%s: the document's ownership is (%+v, %v), want owner %s", when, standing, err, want)
	}
	return standing.Fence
}

func (m *ownerMove) moveToC(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	fence := m.requireOwner(t, m.taskA.processID, "A's write is paused")
	if _, err := m.taskB.roomOwners.Judge(ctx, m.database.Pool, m.artifactID); !errors.Is(err, roomowner.ErrOwnedElsewhere) {
		t.Fatalf("C's judgement while A answers = %v, want %v", err, roomowner.ErrOwnedElsewhere)
	}
	m.board.closeSubscription(m.taskA)
	claim, err := m.taskB.roomOwners.Judge(ctx, m.database.Pool, m.artifactID)
	if err != nil {
		t.Fatalf("C judges the document of the closed owner: %v", err)
	}
	if _, err := m.taskB.roomOwners.Take(ctx, m.database.Pool, claim); err != nil {
		t.Fatalf("C takes the document of the closed owner: %v", err)
	}
	if next := m.requireOwner(t, m.taskB.processID, "C took the document"); next <= fence {
		t.Fatalf("C's take left fence %d, want it above A's %d", next, fence)
	}
}

func (m *ownerMove) requireEachEditOnce(t *testing.T) {
	t.Helper()
	stored := storedMarkdown(t, m.database, m.artifactID)
	for _, marker := range m.markers {
		if count := strings.Count(stored, marker); count != 1 {
			t.Errorf("the stored text holds edit %s %d times, want once:\n%s", marker, count, stored)
		}
	}
}

func TestAFormerOwnersPruneIsRefused(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			move := newOwnerMove(t)
			former := move.taskA.persistence.pgVersioned()
			former.beforePruneLock = func(string) { move.park() }
			target := persistence.Version(storedHead(t, move.database, move.artifactID))
			pruned := make(chan error, 1)
			go func() { pruned <- former.PruneAfter(ctx, move.artifactID, target, nil) }()
			testwait.Receive(t, "A's prune to stop before the document's lock", move.parked)
			if moved {
				move.moveToC(t)
			}
			later := move.append(t, "after")
			rows := storedRows(t, move.database, move.artifactID)
			move.goOn()
			err := testwait.Receive(t, "A's prune to end", pruned)
			if !moved {
				if err != nil {
					t.Fatalf("the owner's prune: %v", err)
				}
				stored := storedMarkdown(t, move.database, move.artifactID)
				for _, marker := range later {
					if strings.Contains(stored, marker) {
						t.Errorf("the owner's prune kept edit %s, which is past its target:\n%s", marker, stored)
					}
				}
				return
			}
			if !errors.Is(err, roomowner.ErrFenced) {
				t.Errorf("the former owner's prune = %v, want %v", err, roomowner.ErrFenced)
			}
			move.requireEachEditOnce(t)
			requireRowsAsStored(t, move.database, move.artifactID, rows)
			former.beforePruneLock = nil
			if err := former.PruneAfter(ctx, move.artifactID, target, nil); !errors.Is(err, roomowner.ErrOwnedElsewhere) {
				t.Fatalf("the former owner's next prune = %v while C answers, want %v", err, roomowner.ErrOwnedElsewhere)
			}
			move.requireOwner(t, move.taskB.processID, "A pruned twice")
			move.append(t, "last")
			move.requireEachEditOnce(t)
		})
	}
}

func TestAFormerOwnersCompactionIsRefused(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			move := newOwnerMove(t)
			former := move.taskA.persistence.pgVersioned()
			duringCompactionFold(former, move.artifactID, move.park)
			type ended struct {
				result compactResult
				err    error
			}
			compact := func() ended {
				result, err := former.compactRoom(ctx, move.artifactID, compactRule{keep: 1}, true)
				return ended{result, err}
			}
			compacted := make(chan ended, 1)
			go func() { compacted <- compact() }()
			testwait.Receive(t, "A's compaction to stop after its fold", move.parked)
			if moved {
				move.moveToC(t)
			}
			move.append(t, "after")
			rows := storedRows(t, move.database, move.artifactID)
			move.goOn()
			got := testwait.Receive(t, "A's compaction to end", compacted)
			if !moved {
				if got.err != nil || got.result.outcome != compactCompacted {
					t.Fatalf("the owner's compaction = (%+v, %v), want it compacted", got.result, got.err)
				}
				if after := storedRows(t, move.database, move.artifactID); len(after) != len(rows)-got.result.deleted {
					t.Fatalf("the owner's compaction left %d of %d rows and reported %d deleted", len(after), len(rows), got.result.deleted)
				}
				move.requireEachEditOnce(t)
				return
			}
			if got.err != nil || got.result.outcome != compactDropped {
				t.Errorf("the former owner's compaction = (%+v, %v), want it dropped", got.result, got.err)
			}
			requireRowsAsStored(t, move.database, move.artifactID, rows)
			if again := compact(); again.err != nil || again.result.outcome != compactElsewhere {
				t.Fatalf("the former owner's next compaction = (%+v, %v) while C answers, want it left to C", again.result, again.err)
			}
			requireRowsAsStored(t, move.database, move.artifactID, rows)
			move.requireOwner(t, move.taskB.processID, "A compacted twice")
			move.append(t, "last")
			move.requireEachEditOnce(t)
		})
	}
}
