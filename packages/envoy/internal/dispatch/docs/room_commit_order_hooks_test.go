//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/safedeletehooks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const queuedMark = "bobs-mark"

func typeMarkedParagraph(t *testing.T, service *Service, artifactID string, blockID pmdoc.Attr[string]) {
	t.Helper()
	bob := model.Actor{Kind: "user", ID: "bob"}
	typed, err := pmdoc.Parse("Bob's paragraph.\n")
	if err != nil {
		t.Fatalf("parse the browser's paragraph: %v", err)
	}
	paragraph := typed.Children[0]
	paragraph.Attrs.BlockID = blockID
	paragraph.Children[0].Marks = []pmdoc.Mark{MarkSpec{Kind: MarkComment, ID: queuedMark, By: bob}.pmMark()}
	typeInRoom(t, service, artifactID, 1, bob, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, paragraph)
		return tree
	})
}

func storedProofTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	tree, err := readPersistedProofTree(t, context.Background(), service.store, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	return tree
}

func beginRefusedStamp(t *testing.T, service *Service, artifactID string) (commit func() error) {
	t.Helper()
	typeMarkedParagraph(t, service, artifactID, pmdoc.Attr[string]{})
	waitForLandedAppends(t, service, artifactID)
	if pmdoc.BlockIDRepairCount(storedProofTree(t, service, artifactID)) == 0 {
		t.Fatal("the browser's paragraph has a block id, so the settlement gives none and nothing here is tested")
	}
	var atCommit <-chan struct{}
	var release func()
	service.beforeSettleCommit, atCommit, release = holdFirst(t, artifactID)
	refuse := func(context.Context, pgx.Tx) error { return errors.New("a step refused the transaction") }
	state := service.lockState(artifactID)
	generation := state.roomGeneration
	service.unlockState(artifactID, state)
	settled := make(chan error, 1)
	go func() {
		settled <- service.settleRoomWithin(store.WithFenceStep(context.Background(), refuse), artifactID, generation, false).err
	}()
	testwait.Receive(t, "the settlement to reach its commit", atCommit)
	return func() error {
		release()
		return <-settled
	}
}

func holdBrowserParagraph(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.HoldRoomPersistence(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releasePersistenceHold(artifactID) })
	typeMarkedParagraph(t, service, artifactID, pmdoc.Some("bobs-paragraph"))
	testwait.Eventually(t, "the browser's edit to be handed to the room's persistence and held there", func() bool {
		return !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
}

func beginFailingFlush(t *testing.T, service *Service, artifactID string, write func(ctx context.Context) error) (commit func() error) {
	t.Helper()
	holdBrowserParagraph(t, service, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	joined, ledger := service.Join(ctx, refusedCommitTx{Tx: tx})
	testcleanup.Add(t, func() {
		ledger.Discard()
		_ = tx.Rollback(context.Background())
	})
	if err := write(joined); err != nil {
		t.Fatalf("make the write: %v", err)
	}
	if flush := ledger.flushFor(artifactID); flush == nil || len(flush.versions) == 0 {
		t.Fatal("the write stored no edit of the room with its own, so nothing here is tested")
	}
	return func() error { return ledger.Commit(ctx) }
}

func requireStoredAnchor(t *testing.T, service *Service, artifactID string, anchored Anchored) {
	t.Helper()
	stored := anchored.BlockID == ""
	pmdoc.Walk(storedProofTree(t, service, artifactID), func(node *pmdoc.Node) bool {
		stored = stored || node.ID() == anchored.BlockID
		return !stored
	})
	if !stored {
		t.Errorf("the request anchored to block %q, which the store does not hold", anchored.BlockID)
	}
}

// Postgres lets go of a document's lock as a transaction rolls back, before its commit has answered,
// so a request that waits for the lock goes on while the failed commit is still being handled. The
// room can hold what the commit did not store: the block ids a settlement gave, and the browser's
// edits that a version or an edit stored with its own. The commit fails the room before it lets go
// of the room's state, so the request is refused, and no comment, ask or version keeps a block id
// that the store does not hold. Each case holds the failed commit right after it let go
// (afterCommitFailed) until the request answered or waits for the versions the commit had in flight,
// and the failed room before its eviction (holdFailedEviction). Behind an edit a request waits for
// the edit to end (awaitLiveWriter), so there it goes on only once that hold ends.
func TestARequestQueuedBehindAFailedCommitFindsItsRoomFailed(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	for _, place := range []struct {
		name  string
		edits bool
		begin func(t *testing.T, service *Service, artifactID string) (commit func() error)
	}{
		{name: "a settlement that gave a block id", begin: beginRefusedStamp},
		{name: "a version that stored a browser's edit", begin: func(t *testing.T, service *Service, artifactID string) func() error {
			return beginFailingFlush(t, service, artifactID, func(ctx context.Context) error {
				_, err := service.NamedVersion(ctx, artifactID, "the failing version", agent)
				return err
			})
		}},
		{name: "an edit", edits: true, begin: func(t *testing.T, service *Service, artifactID string) func() error {
			return beginFailingFlush(t, service, artifactID, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
					{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
				}, agent, nil)
				return err
			})
		}},
	} {
		for _, request := range []struct {
			name string
			make func(ctx context.Context, service *Service, artifactID string) (anchored Anchored, err error)
		}{
			{name: "a named version", make: func(ctx context.Context, service *Service, artifactID string) (Anchored, error) {
				_, err := service.NamedVersion(ctx, artifactID, "behind the failed commit", agent)
				return Anchored{}, err
			}},
			{name: "an anchor to a mark the document holds", make: func(ctx context.Context, service *Service, artifactID string) (Anchored, error) {
				verified, err := service.VerifyMark(ctx, artifactID, MarkComment, queuedMark)
				if err != nil {
					return Anchored{}, err
				}
				anchored, err := service.JoinMark(ctx, artifactID, MarkComment, queuedMark, verified)
				if err != nil {
					return Anchored{}, err
				}
				_, err = service.SnapshotVersion(ctx, artifactID, agent)
				return anchored, err
			}},
		} {
			t.Run(place.name+"/"+request.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				service.hooks = newTestHooks()
				seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
				if err := service.warmLiveDocument(ctx, artifactID); err != nil {
					t.Fatalf("load the room: %v", err)
				}
				waitForLandedAppends(t, service, artifactID)
				commit := place.begin(t, service, artifactID)
				cursor := residentCursor(t, service, artifactID)
				saved, head := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID)
				_, reload := holdFailedEviction(t, service, artifactID)
				var letGo <-chan struct{}
				var goOn func()
				service.afterCommitFailed, letGo, goOn = holdFirst(t, artifactID)

				var anchored Anchored
				answered := make(chan error, 1)
				go func() {
					answered <- joinedWrite(service, func(ctx context.Context) (err error) {
						anchored, err = request.make(ctx, service, artifactID)
						return err
					})
				}()
				waitForLockWait(t, ctx, service.store, "%owner_lock%", answered)
				ended := make(chan error, 1)
				go func() { ended <- commit() }()
				testwait.Receive(t, "the failed commit to let go of the room's state", letGo)
				if service.roomFailure(artifactID) == nil {
					t.Error("the room is not failed once its failed commit let go of its state")
				}
				if !place.edits {
					testwait.Eventually(t, "the queued request to answer or to wait for the failed commit's versions", func() bool {
						return len(answered) > 0 || cursor.resolutionWaiters() > 0
					})
				}
				goOn()

				err := testwait.Receive(t, "the queued request to answer", answered)
				if !errors.Is(err, ErrServiceUnavailable) {
					t.Errorf("the queued request answered %v, want the failed room's refusal", err)
				}
				if err == nil {
					requireStoredAnchor(t, service, artifactID, anchored)
				}
				if err := testwait.Receive(t, "the failed commit to answer", ended); err == nil {
					t.Error("the commit answered no error, so nothing here is tested")
				}
				if number, stored := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID); number != saved || stored != head {
					t.Errorf("the document is at version %d and update %d, want %d and %d as before the failed commit", number, stored, saved, head)
				}
				reload()
			})
		}
	}
}

// The browser's own append takes only the document's lock, so it can fail the room while a request
// that holds the owner's lock is between its read of the document and its flush. The failed append
// leaves the queue with its edit unstored, so the flush finds nothing to store and only the room's
// failure tells the request that it read an edit the store does not hold.
func TestARequestThatReadItsRoomBeforeTheRoomFailedIsRefused(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	for _, request := range []struct {
		name string
		make func(ctx context.Context, service *Service, artifactID string, lastRead func()) (Anchored, error)
	}{
		{name: "a named version", make: func(ctx context.Context, service *Service, artifactID string, lastRead func()) (Anchored, error) {
			lastRead()
			_, err := service.NamedVersion(ctx, artifactID, "read before the failure", agent)
			return Anchored{}, err
		}},
		{name: "an anchor to a mark the document holds", make: func(ctx context.Context, service *Service, artifactID string, lastRead func()) (Anchored, error) {
			verified, err := service.VerifyMark(ctx, artifactID, MarkComment, queuedMark)
			if err != nil {
				return Anchored{}, err
			}
			lastRead()
			anchored, err := service.JoinMark(ctx, artifactID, MarkComment, queuedMark, verified)
			if err != nil {
				return Anchored{}, err
			}
			_, err = service.SnapshotVersion(ctx, artifactID, agent)
			return anchored, err
		}},
	} {
		t.Run(request.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			service.hooks = newTestHooks()
			service.safeDeleteHooks = &safedeletehooks.Switches{}
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			holdBrowserParagraph(t, service, artifactID)
			saved, head := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID)
			_, reload := holdFailedEviction(t, service, artifactID)
			hook, read, goOn := holdFirst(t, artifactID)

			var anchored Anchored
			answered := make(chan error, 1)
			go func() {
				answered <- joinedWrite(service, func(ctx context.Context) (err error) {
					anchored, err = request.make(ctx, service, artifactID, func() { service.commitHooks.beforeReadPointDrain.Store(&hook) })
					return err
				})
			}()
			testwait.Receive(t, "the request to read the document", read)
			service.safeDeleteHooks.Set(safedeletehooks.Settings{FailNextAppend: artifactID})
			service.hooks.releasePersistenceHold(artifactID)
			testwait.Eventually(t, "the browser's append to fail and leave the queue", func() bool { return !service.hasDurableAppend(artifactID) })
			if service.roomFailure(artifactID) == nil {
				t.Fatal("the failed append left the room open, so nothing here is tested")
			}
			goOn()

			err := testwait.Receive(t, "the request to answer", answered)
			if !errors.Is(err, ErrServiceUnavailable) {
				t.Errorf("the request answered %v, want the failed room's refusal", err)
			}
			if err == nil {
				requireStoredAnchor(t, service, artifactID, anchored)
			}
			if number, stored := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID); number != saved || stored != head {
				t.Errorf("the document is at version %d and update %d, want %d and %d as before the failed append", number, stored, saved, head)
			}
			reload()
		})
	}
}

// A close copies each document of its issue under that document's lock before it flushes the first
// one, so it can hold its copy of one document while it waits for the lock of the next. A browser's
// save that waits for the first document's lock can fail in that time. Its edit is then in the
// close's copy, in no stored history and in no queue.
func TestACloseThatCopiedADocumentBeforeItsSaveFailedStoresNoLostText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.hooks = newTestHooks()
	documents := []string{artifactID, createIssueDocument(t, service.store, 1, "# Second")}
	slices.Sort(documents)
	copied, awaited := documents[0], documents[1]
	for _, document := range documents {
		seedServiceText(t, service, document, "First.\n\nSecond.\n")
		if err := service.warmLiveDocument(ctx, document); err != nil {
			t.Fatalf("load the room of document %s: %v", document, err)
		}
		waitForLandedAppends(t, service, document)
	}
	saved := savedVersion(t, service.store, copied)
	editAsBrowserPeer(t, service, copied, 1, model.Actor{Kind: "user", ID: "alice"}, replaceRun("First.", "First, stored in no version."))
	waitForLandedAppends(t, service, copied)
	if repairs := pmdoc.BlockIDRepairCount(storedProofTree(t, service, copied)); repairs != 0 {
		t.Fatalf("%d blocks of the document have no id, so the close changes the document and nothing here is tested", repairs)
	}
	if err := service.HoldRoomPersistence(copied, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releasePersistenceHold(copied) })
	const lost = "Second, lost with its save."
	typeInRoom(t, service, copied, 1, model.Actor{Kind: "user", ID: "bob"}, replaceRun("Second.", lost))
	testwait.Eventually(t, "the browser's edit to be handed to the room's persistence and held there", func() bool {
		return !service.hasPendingUpdates(copied) && service.hasDurableAppend(copied)
	})
	head := storedHead(t, service.store, copied)
	_, reload := holdFailedEviction(t, service, copied)
	defer reload()

	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the next document's lock: %v", err)
	}
	free := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	testcleanup.Add(t, free)
	if err := lockDocumentRoom(ctx, holder, awaited); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		closed <- joinedWrite(service, func(ctx context.Context) error { return service.PrepareIssueClose(ctx, "DOC-1", nil) })
	}()
	waitForLockWait(t, ctx, service.store, "%pg_advisory_xact_lock(hashtext%", closed)

	service.hooks.releasePersistenceHold(copied)
	testwait.Until(t, "the save to wait for the document's lock and lose its connection there", func() (int, bool) {
		var ended int
		if err := service.store.Pool.QueryRow(ctx, `
			select count(*) filter (where pg_terminate_backend(pid)) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 1
				and database = (select oid from pg_database where datname = current_database())
				and objid = (hashtext($1)::bigint & 4294967295)::oid
		`, copied).Scan(&ended); err != nil {
			t.Fatalf("end the save's connection: %v", err)
		}
		return ended, ended == 1
	})
	testwait.Eventually(t, "the save to fail its room and its edit to leave the queue", func() bool {
		return service.roomFailure(copied) != nil && !service.hasDurableAppend(copied)
	})
	free()

	if err := testwait.Receive(t, "the close to answer", closed); !errors.Is(err, ErrServiceUnavailable) {
		t.Errorf("the close answered %v, want the failed room's refusal", err)
	}
	for number, markdown := range savedVersionsOf(t, service, copied) {
		if strings.Contains(markdown, lost) {
			t.Errorf("version %d holds %q, which no stored history of the document holds", number, lost)
		}
	}
	if number, stored := savedVersion(t, service.store, copied), storedHead(t, service.store, copied); number != saved || stored != head {
		t.Errorf("the document is at version %d and update %d, want %d and %d as before the close", number, stored, saved, head)
	}
}
