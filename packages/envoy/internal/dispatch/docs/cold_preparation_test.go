package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// preparedLoadStore counts the loads of room a service makes through it: a room's load or an
// unprepared cold fork's (Load), and a decoded read's (LoadDocument), which a preparation makes.
// A hold armed on it holds the next LoadDocument of room at its start, before it reads anything,
// until the hold is released, telling entered once it is there; verdictHold holds the next Load of
// room the same way, the read a cold write's loss verdict makes after its commit.
type preparedLoadStore struct {
	VersionedStore
	room        string
	loads       atomic.Int32
	documents   atomic.Int32
	hold        atomic.Pointer[loadHold]
	verdictHold atomic.Pointer[loadHold]
	readCounts  sync.Map
	writerRead  atomic.Bool
}

type loadHold struct {
	entered chan struct{}
	release chan struct{}
}

func (s *preparedLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if _, joined := txFromContext(ctx); joined || store.HoldsPooledConnection(ctx) {
		s.writerRead.Store(true)
	}
	if room == s.room || s.room == "" {
		s.loads.Add(1)
		if hold := s.verdictHold.Swap(nil); hold != nil {
			close(hold.entered)
			<-hold.release
		}
	}
	return s.VersionedStore.Load(ctx, room)
}

func (s *preparedLoadStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if _, joined := txFromContext(ctx); joined || store.HoldsPooledConnection(ctx) {
		s.writerRead.Store(true)
	}
	counter, _ := s.readCounts.LoadOrStore(room, new(atomic.Int32))
	counter.(*atomic.Int32).Add(1)
	if room == s.room || s.room == "" {
		s.documents.Add(1)
		if hold := s.hold.Swap(nil); hold != nil {
			close(hold.entered)
			<-hold.release
		}
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

const preparedBase = "Alpha paragraph.\n\nBravo paragraph.\n"

var preparedEdit = []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}

// newPreparedLoadService is a document service on a database of its own, storing through a
// preparedLoadStore, whose document holds markdown and has no room resident. Its settlements run
// past the test (stagedAhead), so none loads a room under it. The store's counts start at zero.
func newPreparedLoadService(t *testing.T, markdown string) (*Service, *preparedLoadStore, *store.Store, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	loads := &preparedLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = loads, stagedAhead
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, markdown)
	closeDocumentRoom(t, service, artifactID)
	loads.loads.Store(0)
	loads.documents.Store(0)
	loads.writerRead.Store(false)
	return service, loads, database, artifactID
}

// preparedWrite is joinedWrite on ctx, the context a preparation gives its transaction
// (WithPrepared, Preparation.Context), so that transaction's reads find what was prepared.
func preparedWrite(ctx context.Context, service *Service, write func(context.Context) error) error {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the write's transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// requireNoPreparationTurn also checks process-wide admission: a fold's completion alone must
// not release retained prepared state, and the request's end must release it.
func requireNoPreparationTurn(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	service.reads.mu.Lock()
	kept := service.reads.preparedBytes
	service.reads.mu.Unlock()
	if kept != 0 {
		t.Errorf("the preparation retained %d admitted bytes after release", kept)
	}
}

// appendAsAnotherProcess stores, through inner, a keystroke that types text into a new first
// paragraph of artifactID's stored document, as another process's room appends one: a row past
// the head, which no room of the service holds.
func appendAsAnotherProcess(t *testing.T, inner VersionedStore, artifactID, text string) {
	t.Helper()
	ctx := context.Background()
	loaded, err := inner.LoadDocument(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document as another process: %v", err)
	}
	doc := loaded.Doc
	before := doc.StateVector()
	doc.Transact(typeParagraph(doc, text))
	if _, err := inner.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, before)); err != nil {
		t.Fatalf("store another process's keystroke: %v", err)
	}
}

// compactAtHead folds artifactID's stored rows into its head row, as a compaction whose fold point
// is the head does: the state stays what it was, and the head row is rewritten, so the stamp a read
// of it took (its xmin) no longer names it.
func compactAtHead(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the compaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the document: %v", err)
	}
	head, err := currentUpdateCursor(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}
	through := persistence.Version(head)
	state, _, misread, err := fold(storedUpdates(ctx, tx, artifactID, through), maxUpdateItems)
	if err != nil || misread != nil {
		t.Fatalf("fold the stored rows: %v %v", err, misread)
	}
	if _, err := tx.Exec(ctx, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, artifactID, head, state); err != nil {
		t.Fatalf("rewrite the head row: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version < $2`, artifactID, head); err != nil {
		t.Fatalf("delete the folded rows: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the compaction: %v", err)
	}
}

// A write whose route prepared its document (WithPrepared) reads and decodes the stored document
// before its transaction begins: while that read is held, no transaction of the write is open, and
// neither the document owner's lock nor the document's own is held, so another writer of the owner
// waits for nothing. Released, the write forks cold from what was prepared, loads nothing inside
// its transaction, and loads no room.
func TestAPreparedColdWriteHoldsNoTransactionOrLockWhileItReadsTheStore(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	hold := &loadHold{entered: make(chan struct{}), release: make(chan struct{})}
	loads.hold.Store(hold)

	var began atomic.Bool
	var cold atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
			began.Store(true)
			return preparedWrite(ctx, service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
					return err
				}
				if write := joinedLiveWrite(ctx, artifactID); write != nil && write.cold {
					cold.Store(true)
				}
				return nil
			})
		})
	}()
	testwait.Receive(t, "the preparation's read of the stored document", hold.entered)

	if began.Load() {
		t.Error("the write's transaction began before its document's preparation ended")
	}
	ctx := context.Background()
	taken, err := store.TryLockOwners(ctx, database.Pool, store.IssueOwner("DOC-1"))
	if err != nil {
		t.Fatalf("probe the document owner's lock: %v", err)
	}
	if len(taken) != 1 {
		t.Error("the document owner's lock is held while the write reads the store")
	}
	probe, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document lock's probe: %v", err)
	}
	var free bool
	if err := probe.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext($1))`, artifactID).Scan(&free); err != nil {
		t.Fatalf("probe the document's lock: %v", err)
	}
	if err := probe.Rollback(ctx); err != nil {
		t.Fatalf("end the document lock's probe: %v", err)
	}
	if !free {
		t.Error("the document's lock is held while the write reads the store")
	}

	close(hold.release)
	if err := testwait.Receive(t, "the prepared write", done); err != nil {
		t.Fatalf("apply the prepared edit: %v", err)
	}
	if !cold.Load() {
		t.Error("the prepared write did not fork the stored document it prepared")
	}
	// The cold publish's loss verdict still reads the store after the commit (lostAtStoredHead).
	// What matters is that no transaction or pooled connection was held for any store read.
	if loads.writerRead.Load() {
		t.Error("the prepared write read the stored document while it held a transaction")
	}
	if got := loads.documents.Load(); got != 1 {
		t.Errorf("the prepared write read the stored document %d times, want its preparation's one", got)
	}
	if service.roomHeld(artifactID) {
		t.Error("the prepared cold write loaded a room of the document")
	}
	if got, want := storedMarkdown(t, database, artifactID), "Alpha paragraph.\n\nCharlie paragraph.\n"; got != want {
		t.Fatalf("the stored document = %q, want %q", got, want)
	}
	requireNoPreparationTurn(t, service, artifactID)
}

// An append that lands between a write's preparation and its transaction - another process's
// keystroke - is taken up under the document's lock: the transaction applies the rows past the
// stamp its preparation read (a room batch's worth at most) to the prepared document, and the
// write lands on both, in one attempt, with no load of the store inside the transaction.
func TestAPreparedColdWriteTakesUpAnAppendThatLandedBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	attempts := 0
	err := service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
		attempts++
		if attempts == 1 {
			appendAsAnotherProcess(t, loads.VersionedStore, artifactID, "Other paragraph.")
		}
		return preparedWrite(ctx, service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	})
	if err != nil {
		t.Fatalf("apply the prepared edit: %v", err)
	}
	if attempts != 1 {
		t.Errorf("the write ran %d attempts, want one: an append past the prepared stamp is caught up inside the transaction", attempts)
	}
	if loads.writerRead.Load() {
		t.Error("the write read the stored document while it held a transaction")
	}
	if got := loads.documents.Load(); got != 1 {
		t.Errorf("the write read the stored document %d times, want its one preparation", got)
	}
	stored := storedMarkdown(t, database, artifactID)
	for _, want := range []string{"Other paragraph.", "Alpha paragraph.", "Charlie paragraph."} {
		if !strings.Contains(stored, want) {
			t.Errorf("the stored document %q does not hold %q", stored, want)
		}
	}
	if strings.Contains(stored, "Bravo") {
		t.Errorf("the stored document %q still holds the text the edit replaced", stored)
	}
	requireNoPreparationTurn(t, service, artifactID)
}

// A change that replaces the stored history between a write's preparation and its transaction -
// a compaction that rewrote the head row the preparation read, a prune below it, a rebuild - leaves
// nothing the transaction may take up: it reports the preparation stale, rolls back, and the write
// is prepared again, outside any transaction, and lands on the history as it stands then. No load of
// the store runs inside either transaction, and nothing the history no longer holds comes back.
func TestAPreparedColdWritePreparesAgainWhereItsStoredHistoryWasReplaced(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		// setup runs once the document holds preparedBase, before the write is prepared.
		setup func(t *testing.T, loads *preparedLoadStore, database *store.Store, artifactID string) func(t *testing.T)
		holds []string
		lacks []string
	}{
		{
			name: "a compaction that rewrote the head row",
			setup: func(t *testing.T, _ *preparedLoadStore, database *store.Store, artifactID string) func(t *testing.T) {
				return func(t *testing.T) { compactAtHead(t, database, artifactID) }
			},
			holds: []string{"Alpha paragraph.", "Charlie paragraph."},
			lacks: []string{"Bravo"},
		},
		{
			name: "a prune below the prepared head",
			setup: func(t *testing.T, loads *preparedLoadStore, database *store.Store, artifactID string) func(t *testing.T) {
				target := storedHead(t, database, artifactID)
				appendAsAnotherProcess(t, loads.VersionedStore, artifactID, "Pruned paragraph.")
				return func(t *testing.T) {
					if err := loads.VersionedStore.PruneAfter(context.Background(), artifactID, persistence.Version(target), nil); err != nil {
						t.Fatalf("prune the document: %v", err)
					}
				}
			},
			holds: []string{"Alpha paragraph.", "Charlie paragraph."},
			lacks: []string{"Bravo", "Pruned paragraph."},
		},
		{
			name: "a rebuild",
			setup: func(t *testing.T, _ *preparedLoadStore, database *store.Store, artifactID string) func(t *testing.T) {
				return func(t *testing.T) {
					replaceStoredHistory(t, database, artifactID, "Rebuilt paragraph.\n\nBravo paragraph.\n")
				}
			},
			holds: []string{"Rebuilt paragraph.", "Charlie paragraph."},
			lacks: []string{"Alpha", "Bravo"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
			replace := test.setup(t, loads, database, artifactID)
			loads.documents.Store(0)
			attempts := 0
			err := service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
				attempts++
				if attempts == 1 {
					replace(t)
				}
				return preparedWrite(ctx, service, func(ctx context.Context) error {
					_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
					return err
				})
			})
			if err != nil {
				t.Fatalf("apply the prepared edit: %v", err)
			}
			if attempts != 2 {
				t.Errorf("the write ran %d attempts, want two: the first meets the replaced history stale, the second lands on it", attempts)
			}
			if loads.writerRead.Load() {
				t.Error("a write read the stored document while it held a transaction: each read inside one must be a preparation's take-up")
			}
			if got := loads.documents.Load(); got != 2 {
				t.Errorf("the write read the stored document %d times, want one preparation for each attempt", got)
			}
			stored := storedMarkdown(t, database, artifactID)
			for _, want := range test.holds {
				if !strings.Contains(stored, want) {
					t.Errorf("the stored document %q does not hold %q", stored, want)
				}
			}
			for _, gone := range test.lacks {
				if strings.Contains(stored, gone) {
					t.Errorf("the stored document %q holds %q, which the history no longer held or the edit replaced", stored, gone)
				}
			}
			requireNoPreparationTurn(t, service, artifactID)
		})
	}
}

// A stored read the transaction does not take up is let go of: a room that loaded between the
// preparation and the transaction serves the fork warm, and the prepared document goes as the
// fork is read, not beside the fork for the rest of the transaction; the preparation's turn of the
// document goes with its release.
func TestAPreparedReadARoomServesInsteadIsReleased(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	ctx := context.Background()
	prepared, err := service.Prepare(ctx, []string{artifactID})
	if err != nil {
		t.Fatalf("prepare the write: %v", err)
	}
	read := prepared.documents[artifactID]
	if !read.stored || read.doc == nil || read.err != nil || prepared.admitted == 0 {
		t.Fatalf("the preparation of a document no room holds read %+v, want its admitted stored document", read)
	}
	// A browser opens the document before the transaction begins.
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("open the document's room: %v", err)
	}
	err = preparedWrite(prepared.Context(ctx), service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			return err
		}
		if write := joinedLiveWrite(ctx, artifactID); write == nil || write.cold {
			t.Error("the write forked the prepared stored document beside the resident room")
		}
		if read.stored || read.doc != nil {
			t.Error("the prepared stored document is still held beside the warm fork")
		}
		return nil
	})
	prepared.Release()
	if err != nil {
		t.Fatalf("apply the edit: %v", err)
	}
	if prepared.documents != nil {
		t.Error("the released preparation still serves its documents")
	}
	requireNoPreparationTurn(t, service, artifactID)
	if got := loads.documents.Load(); got != 1 {
		t.Errorf("the write read the stored document %d times, want its one preparation", got)
	}
	closeDocumentRoom(t, service, artifactID)
	if got, want := storedMarkdown(t, database, artifactID), "Alpha paragraph.\n\nCharlie paragraph.\n"; got != want {
		t.Fatalf("the stored document = %q, want %q", got, want)
	}
}

// A prepared writer can retain the whole read budget while waiting for an owner. The owner
// holder must still be able to perform an unprepared cold write: it may never wait on that
// admission, since releasing the owner's lock is precisely what the admitted writer needs.
func TestPreparedAdmissionCannotBlockAnOwnerHolder(t *testing.T) {
	t.Parallel()
	service, _, database, artifactID := newPreparedLoadService(t, preparedBase)
	service.reads = newDocumentReads(1)
	ctx := store.WithTransactionTracking(context.Background())
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("DOC-1")); err != nil {
		t.Fatal(err)
	}
	ownerCtx, ownerLedger := service.Join(ctx, holder)
	defer ownerLedger.Discard()
	started := make(chan struct{})
	notifyStarted := sync.OnceFunc(func() { close(started) })
	done := make(chan error, 1)
	go func() {
		done <- service.WithPrepared(store.WithTransactionTracking(context.Background()), []string{artifactID}, func(ctx context.Context) error {
			notifyStarted()
			return preparedWrite(ctx, service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
				return err
			})
		})
	}()
	testwait.Receive(t, "the admitted writer's transaction", started)
	storetest.WaitForLockWaiters(t, holder, 1)
	service.reads.mu.Lock()
	held := service.reads.preparedBytes
	service.reads.mu.Unlock()
	if held != service.reads.budget {
		t.Fatalf("admission held %d, want the full budget %d", held, service.reads.budget)
	}
	nested, err := service.Prepare(ownerCtx, []string{artifactID})
	if err != nil {
		t.Fatal(err)
	}
	defer nested.Release()
	if nested.active || nested.admitted != 0 {
		t.Fatal("a transaction holder attempted preparation admission")
	}
	if err := nested.Again(ownerCtx); !errors.Is(err, store.ErrNestedAcquire) {
		t.Fatalf("reprepare inside a transaction = %v, want ErrNestedAcquire without waiting", err)
	}
	// This goes through coldFork and the fold slots, not preparation admission. The waiter has
	// not taken the writer slot yet: the owner's lock still precedes that slot.
	if _, err := service.ApplyOps(ownerCtx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Delta"}}, model.Actor{Kind: "user", ID: "bob"}, nil); err != nil {
		t.Fatalf("the owner holder's cold write: %v", err)
	}
	if err := ownerLedger.Commit(ownerCtx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the admitted writer after the owner commits", done); err != nil {
		t.Fatal(err)
	}
	if got := storedMarkdown(t, database, artifactID); !strings.Contains(got, "Delta paragraph.") || !strings.Contains(got, "Charlie paragraph.") {
		t.Fatalf("the two writes left %q", got)
	}
	requireNoPreparationTurn(t, service, artifactID)
}

func TestPreparationAdmissionCoversDifferentDocumentsAndCancellation(t *testing.T) {
	t.Parallel()
	reads := newDocumentReads(1024)
	service := &Service{reads: reads}
	first := service.newPreparation([]string{"first"})
	if err := first.reserve(context.Background(), reads.budget); err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	first.documents["first"].doc = crdt.New()
	if reads.prepared.TryAcquire(1) {
		reads.prepared.Release(1)
		t.Fatal("a different document can exceed the retained preparation budget")
	}
	second := service.newPreparation([]string{"second"})
	defer second.Release()
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(entered)
		done <- second.reserve(ctx, 1)
	}()
	testwait.Receive(t, "the different document's admission", entered)
	cancel()
	if err := testwait.Receive(t, "cancelled preparation admission", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("admit a cancelled waiter = %v, want context.Canceled", err)
	}
	if second.admitted != 0 || second.documents["second"].doc != nil {
		t.Fatal("the cancelled waiter retained prepared state")
	}
	first.Release()
	if first.documents != nil || first.active {
		t.Fatal("release retained the unadopted document")
	}
	if !reads.prepared.TryAcquire(reads.budget) {
		t.Fatal("the released preparation retained its process-wide admission")
	}
	reads.prepared.Release(reads.budget)
}

// A larger retry gives its previous grant and documents back before waiting for the larger one.
// Holding the remaining admission here makes cancellation a deterministic probe of that rule.
func TestAReweighedPreparationDropsItsOldGrantBeforeWaiting(t *testing.T) {
	t.Parallel()
	reads := newDocumentReads(10)
	service := &Service{reads: reads}
	prepared := service.newPreparation([]string{"document"})
	defer prepared.Release()
	if err := prepared.reserve(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	prepared.documents["document"].doc = crdt.New()
	if err := reads.admitPrepared(context.Background(), 6); err != nil {
		t.Fatal(err)
	}
	defer reads.releasePrepared(6)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := prepared.reserve(ctx, 8); !errors.Is(err, context.Canceled) {
		t.Fatalf("larger admission = %v, want context.Canceled", err)
	}
	if prepared.admitted != 0 || prepared.documents["document"].doc != nil {
		t.Fatal("the retry kept its smaller grant or old document while asking for more")
	}
	reads.mu.Lock()
	held := reads.preparedBytes
	reads.mu.Unlock()
	if held != 6 {
		t.Fatalf("retained admission = %d, want only the other holder's 6", held)
	}
}

func TestAPreparedPrewriteReadIsCheckedAgainAtAdoption(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	attempts := 0
	err := service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
		attempts++
		return preparedWrite(ctx, service, func(ctx context.Context) error {
			if _, err := service.Text(ctx, artifactID); err != nil {
				return err
			}
			// A browser/compaction does not take the owner's lock. A pre-write read must not
			// keep a new document lock ahead of the later writer slot, either.
			if attempts == 1 {
				compactAtHead(t, database, artifactID)
			}
			_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || loads.documents.Load() != 2 || loads.writerRead.Load() {
		t.Fatalf("pre-read/adoption ran %d attempts and %d prepared loads; read inside a transaction = %t", attempts, loads.documents.Load(), loads.writerRead.Load())
	}
	if got := storedMarkdown(t, database, artifactID); !strings.Contains(got, "Charlie paragraph.") || strings.Contains(got, "Bravo") {
		t.Fatalf("the retried write left %q", got)
	}
	requireNoPreparationTurn(t, service, artifactID)
}

func TestAPreparedWriterWaitsForALargeFollowerOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	ctx := context.Background()
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatal(err)
	}
	live := service.srv.GetDoc(artifactID)
	prepared, err := service.Prepare(ctx, []string{artifactID})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Release()
	// Preparation saw a current room. A remote history larger than one room batch then lands -
	// a paragraph of more than roomAppendBatchBytes, and its deletion, so the document's markdown
	// stays within the 1 MiB a document holds - and its follower starts after that observation,
	// so the transaction must find the room behind instead of waiting on catchUp.
	large := strings.Repeat("x", roomAppendBatchBytes+1)
	appendAsAnotherProcess(t, loads.VersionedStore, artifactID, large)
	deleteFirstBlockAsAnotherProcess(t, loads.VersionedStore, artifactID)
	entered := make(chan struct{})
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var held atomic.Bool
	service.catchUps.afterRead = func(room string) {
		if room == artifactID && held.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
	}
	followed := make(chan error, 1)
	go func() {
		_, err := service.catchUpRoom(ctx, database.Pool, artifactID, live)
		followed <- err
	}()
	testwait.Receive(t, "the large follower's apply while it owns catchUp", entered)
	type attemptResult struct {
		err     error
		elapsed time.Duration
	}
	write := func() attemptResult {
		start := time.Now()
		err := preparedWrite(prepared.Context(ctx), service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
		return attemptResult{err, time.Since(start)}
	}
	first := make(chan attemptResult, 1)
	go func() { first <- write() }()
	refused := testwait.Receive(t, "the short transaction to roll back instead of waiting for the follower", first)
	if !errors.Is(refused.err, ErrPreparationStale) {
		t.Fatalf("first attempt = %v, want preparation-stale", refused.err)
	}
	if refused.elapsed >= 4*time.Second {
		t.Fatalf("the stale attempt held its transaction for %s, want less than four seconds", refused.elapsed)
	}
	again := make(chan error, 1)
	go func() { again <- prepared.Again(ctx) }()
	// Even while the follower is still held and re-preparation is pending, both database locks
	// are free. The request's first transaction ended; no new one waits on the shared mutex.
	owners, err := store.TryLockOwners(ctx, database.Pool, store.IssueOwner("DOC-1"))
	if err != nil || len(owners) != 1 {
		t.Fatalf("owner lock during follower wait = %v, %v", owners, err)
	}
	probe, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := probe.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext($1))`, artifactID).Scan(&free); err != nil {
		_ = probe.Rollback(ctx)
		t.Fatal(err)
	}
	_ = probe.Rollback(ctx)
	if !free {
		t.Fatal("the request kept its document lock while waiting for the follower")
	}
	release()
	if err := testwait.Receive(t, "the large follower's completion", followed); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "preparation after the follower", again); err != nil {
		t.Fatal(err)
	}
	// A small delta after the retry's preparation still succeeds in that attempt. It is applied
	// to the private prepared document, not through the room's shared catch-up mutex.
	appendAsAnotherProcess(t, loads.VersionedStore, artifactID, "small remote tail")
	second := write()
	if second.err != nil {
		t.Fatalf("the small write after the large follower = %v", second.err)
	}
	if second.elapsed >= 4*time.Second {
		t.Fatalf("the successful attempt held its transaction for %s, want less than four seconds", second.elapsed)
	}
	prepared.Release()
	got := storedMarkdown(t, database, artifactID)
	if !strings.Contains(got, "small remote tail") || !strings.Contains(got, "Charlie paragraph.") || strings.Contains(got, large) {
		t.Fatalf("the successful write lost the large follower's history, the small delta or its own edit: %q", got)
	}
	requireNoPreparationTurn(t, service, artifactID)
}

// deleteFirstBlockAsAnotherProcess stores, through inner, the deletion of artifactID's first
// block, as another process's room appends one: a row past the head, which no room of the
// service holds.
func deleteFirstBlockAsAnotherProcess(t *testing.T, inner VersionedStore, artifactID string) {
	t.Helper()
	ctx := context.Background()
	loaded, err := inner.LoadDocument(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document as another process: %v", err)
	}
	doc := loaded.Doc
	before := doc.StateVector()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) { fragment.Delete(txn, 0, 1) })
	if _, err := inner.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, before)); err != nil {
		t.Fatalf("store another process's deletion: %v", err)
	}
}

func TestAMultiDocumentAskStateWritePreparesEachColdTargetOnce(t *testing.T) {
	t.Parallel()
	service, loads, database, first := newPreparedLoadService(t, "Context\n\n"+freshBlock)
	serveTwoBuilds(t, database)
	documents := []string{first}
	for range 2 {
		document := createIssueDocument(t, database, 1, "Context\n\n"+freshBlock)
		seedServiceText(t, service, document, "Context\n\n"+freshBlock)
		closeDocumentRoom(t, service, document)
		documents = append(documents, document)
	}
	loads.room = "" // Count every target, not merely the first.
	loads.readCounts.Clear()
	loads.documents.Store(0)
	loads.loads.Store(0)
	loads.writerRead.Store(false)
	attempts := 0
	var marked []BlockRef
	err := service.WithPrepared(store.WithTransactionTracking(context.Background()), nil, func(ctx context.Context) error {
		attempts++
		return preparedWrite(ctx, service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
				return err
			}
			var err error
			marked, err = service.WriteIssueAskStates(ctx, "DOC-1", nil, model.Actor{Kind: "user", ID: "carol"}, true)
			return err
		})
	})
	if err != nil {
		t.Fatalf("write several cold documents atomically: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("multi-document write ran %d attempts, want discovery then one prepared commit", attempts)
	}
	if loads.writerRead.Load() {
		t.Fatal("a writer transaction loaded or folded a document")
	}
	if got := loads.documents.Load(); got != int32(len(documents)) {
		t.Fatalf("prepared %d documents, want each of %d targets once", got, len(documents))
	}
	if len(marked) != len(documents) {
		t.Fatalf("wrote %d unindexed ask blocks, want %d", len(marked), len(documents))
	}
	for _, document := range documents {
		count, ok := loads.readCounts.Load(document)
		if !ok || count.(*atomic.Int32).Load() != 1 {
			t.Errorf("document %s was not prepared exactly once", document)
		}
		if got := storedMarkdown(t, database, document); !strings.Contains(got, `state="resolved"`) {
			t.Errorf("document %s did not commit its ask state: %q", document, got)
		}
		if service.roomHeld(document) {
			t.Errorf("cold status write loaded document %s's room", document)
		}
	}
	requireNoPreparationTurn(t, service, first)
}

// A settlement that discovers a lagging room gives up its transaction before catch-up. Another
// process may settle in that gap; the restart must re-read the latest version, fence and cursor,
// not repeat the work decided by the transaction it rolled back.
func TestASettlementCatchesUpWithoutATransactionAndRechecksAConcurrentSettlement(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	parent := store.WithTransactionTracking(context.Background())
	if err := service.warmLiveDocument(parent, artifactID); err != nil {
		t.Fatal(err)
	}
	before := latestVersionNumber(t, service, artifactID)
	appendAsAnotherProcess(t, loads.VersionedStore, artifactID, "remote words")
	entered := make(chan struct{})
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var held, inTransaction atomic.Bool
	var locked, ended, reads atomic.Int32
	service.afterSettleLock = func(room string) {
		if room == artifactID {
			locked.Add(1)
		}
	}
	service.afterSettleTransaction = func(room string) {
		if room == artifactID {
			ended.Add(1)
		}
	}
	service.catchUps.afterRead = func(room string) {
		if room != artifactID {
			return
		}
		reads.Add(1)
		if store.HoldsPooledConnection(parent) {
			inTransaction.Store(true)
		}
		if held.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	done := make(chan settleOutcome, 1)
	go func() { done <- service.settleRoomWithin(parent, artifactID, generation, true) }()
	testwait.Receive(t, "settlement's transaction-free catch-up", entered)
	if inTransaction.Load() || ended.Load() != 1 {
		t.Fatalf("catch-up began with a transaction held=%t and %d completed transactions, want false and one", inTransaction.Load(), ended.Load())
	}
	taken, err := store.TryLockOwners(context.Background(), database.Pool, store.IssueOwner("DOC-1"))
	if err != nil || len(taken) != 1 {
		t.Fatalf("owner held during settlement catch-up: %v, %v", taken, err)
	}
	deps := testServiceDeps(database)
	deps.Settle = stagedAhead
	other := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), other); err != nil {
			t.Errorf("shutdown concurrent settlement service: %v", err)
		}
	})
	if err := other.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatal(err)
	}
	// This commit must succeed before the first catch-up is released. It would wait on the
	// first settlement's owner/document locks if the catch-up still held that transaction.
	settleCurrentGeneration(t, other, artifactID)
	concurrent := latestVersionNumber(t, other, artifactID)
	if concurrent <= before {
		t.Fatalf("the concurrent settlement wrote no new version: before=%d after=%d", before, concurrent)
	}
	release()
	outcome := testwait.Receive(t, "the first settlement's fresh attempt", done)
	if outcome.err != nil {
		t.Fatalf("the restarted settlement = %#v", outcome)
	}
	// The concurrent settlement can store rows of its own (a block-id stamp of the remote
	// paragraph), which leave the caught-up room behind again: each such attempt rolls back and
	// catches up outside its transaction again. Every attempt ended before the next one locked.
	if attempts := locked.Load(); attempts < 2 || ended.Load() != attempts || reads.Load() != attempts-1 {
		t.Fatalf("the settlement took %d cursor locks, ended %d transactions and made %d catch-ups, want each lagging attempt ended before its catch-up and a fresh attempt after it", attempts, ended.Load(), reads.Load())
	}
	if inTransaction.Load() {
		t.Fatal("a settlement catch-up ran while the settlement held a transaction")
	}
	if got := latestVersionNumber(t, service, artifactID); got != concurrent {
		t.Fatalf("the restart duplicated a settled version: got %d, want %d", got, concurrent)
	}
	if got := storedMarkdown(t, database, artifactID); !strings.Contains(got, "remote words") {
		t.Fatalf("the settlement lost remote words: %q", got)
	}
}

// A cold write's loss verdict reads the stored document after its commit (lostAtStoredHead). The
// write gives its writer slot back before that read, so while the read is held another writer of
// the document opens its transaction, takes the slot and commits at once, rather than waiting for
// the slot inside its transaction. Released, the first write still answers its verdict: nothing of
// the text it wrote was lost.
func TestAColdWritesLossVerdictReadsTheStoreAfterGivingItsSlotBack(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	hold := &loadHold{entered: make(chan struct{}), release: make(chan struct{})}
	loads.verdictHold.Store(hold)
	release := sync.OnceFunc(func() { close(hold.release) })
	defer release()
	type verdict struct {
		lost  []int
		known bool
		err   error
	}
	first := make(chan verdict, 1)
	go func() {
		var got verdict
		got.err = service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				return err
			}
			if err := ledger.Commit(ctx); err != nil {
				return err
			}
			got.lost, got.known = ledger.LostOps(artifactID)
			return nil
		})
		first <- got
	}()
	testwait.Receive(t, "the first write's loss verdict reading the store", hold.entered)
	state := service.room(artifactID)
	state.mu.Lock()
	holder := state.liveWriter
	state.mu.Unlock()
	if holder != nil {
		t.Error("the first write still holds the writer slot while its loss verdict reads the store")
	}
	second := make(chan error, 1)
	go func() {
		second <- service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
			return preparedWrite(ctx, service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Delta"}}, model.Actor{Kind: "user", ID: "bob"}, nil)
				return err
			})
		})
	}()
	if err := testwait.Receive(t, "the second writer to commit while the first verdict's read is held", second); err != nil {
		t.Fatalf("the second write: %v", err)
	}
	release()
	got := testwait.Receive(t, "the first write's answer once its verdict's read is released", first)
	if got.err != nil {
		t.Fatalf("the first write: %v", got.err)
	}
	if !got.known || len(got.lost) != 0 {
		t.Fatalf("the first write's loss verdict = lost %v, known %t; want nothing lost", got.lost, got.known)
	}
	if loads.writerRead.Load() {
		t.Error("a write read the stored document while it held a transaction")
	}
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "Delta paragraph.") || !strings.Contains(stored, "Charlie paragraph.") {
		t.Fatalf("the stored document = %q, want both writes", stored)
	}
}
