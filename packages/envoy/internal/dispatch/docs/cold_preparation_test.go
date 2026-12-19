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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// preparedLoadStore counts the decoded reads of room a service makes through it (LoadDocument),
// which a preparation makes, and marks a read of the store made inside a transaction (writerRead).
// A hold armed on it holds the next LoadDocument of room at its start, before it reads anything,
// until the hold is released, telling entered once it is there; verdictHold holds the next Load of
// room the same way, the read a cold write's loss verdict makes after its commit.
type preparedLoadStore struct {
	VersionedStore
	room        string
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
	if _, joined := txFromContext(ctx); joined || poolguard.HoldsPooledConnection(ctx) {
		s.writerRead.Store(true)
	}
	if room == s.room || s.room == "" {
		if hold := s.verdictHold.Swap(nil); hold != nil {
			close(hold.entered)
			<-hold.release
		}
	}
	return s.VersionedStore.Load(ctx, room)
}

func (s *preparedLoadStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if _, joined := txFromContext(ctx); joined || poolguard.HoldsPooledConnection(ctx) {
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

// requirePreparedAdmissionReleased holds that no preparation still holds any of the process's
// admission of prepared documents once the request has ended: a fold's completion alone does not
// give it back, and the request's end does.
func requirePreparedAdmissionReleased(t *testing.T, service *Service) {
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
	state, _, misread, err := fold(storedUpdates(ctx, tx, artifactID, through, nil), maxUpdateItems)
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
	requirePreparedAdmissionReleased(t, service)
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
	requirePreparedAdmissionReleased(t, service)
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
			requirePreparedAdmissionReleased(t, service)
		})
	}
}

// A stored read the transaction does not take up is let go of: a room that loaded between the
// preparation and the transaction serves the fork warm, and the prepared document goes as the
// fork is read, not beside the fork for the rest of the transaction; the preparation's admission
// goes with its release.
func TestAPreparedReadARoomServesInsteadIsReleased(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	ctx := context.Background()
	prepared, err := service.prepare(ctx, []string{artifactID})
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
	requirePreparedAdmissionReleased(t, service)
	if got := loads.documents.Load(); got != 1 {
		t.Errorf("the write read the stored document %d times, want its one preparation", got)
	}
	closeDocumentRoom(t, service, artifactID)
	if got, want := storedMarkdown(t, database, artifactID), "Alpha paragraph.\n\nCharlie paragraph.\n"; got != want {
		t.Fatalf("the stored document = %q, want %q", got, want)
	}
}

// A prepared writer can retain all of the admission of prepared documents while waiting for an
// owner. The owner holder must still be able to perform an unprepared cold write: it may never wait
// on that admission, since releasing the owner's lock is precisely what the admitted writer needs.
func TestPreparedAdmissionCannotBlockAnOwnerHolder(t *testing.T) {
	t.Parallel()
	service, _, database, artifactID := newPreparedLoadService(t, preparedBase)
	service.reads = newDocumentReads(1)
	ctx := poolguard.WithTransactionTracking(context.Background())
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
		done <- service.WithPrepared(poolguard.WithTransactionTracking(context.Background()), []string{artifactID}, func(ctx context.Context) error {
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
	if held != service.reads.preparedBudget {
		t.Fatalf("admission held %d, want all of the admission of prepared documents, %d", held, service.reads.preparedBudget)
	}
	nested, err := service.prepare(ownerCtx, []string{artifactID})
	if err != nil {
		t.Fatal(err)
	}
	defer nested.Release()
	if nested.active() || nested.admitted != 0 {
		t.Fatal("a transaction holder attempted preparation admission")
	}
	if err := nested.Again(ownerCtx); !errors.Is(err, poolguard.ErrNestedAcquire) {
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
	requirePreparedAdmissionReleased(t, service)
}

func TestPreparationAdmissionCoversDifferentDocumentsAndCancellation(t *testing.T) {
	t.Parallel()
	reads := newDocumentReads(1024)
	service := &Service{reads: reads}
	first := service.newPreparation([]string{"first"})
	if err := first.reserve(context.Background(), reads.preparedBudget); err != nil {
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
	done := make(chan error, 1)
	go func() {
		done <- second.reserve(ctx, 1)
	}()
	// TryAcquire of nothing fails only while a waiter is queued for the admission.
	testwait.Until(t, "the different document's admission to queue", func() (bool, bool) {
		queued := !reads.prepared.TryAcquire(0)
		return queued, queued
	})
	cancel()
	if err := testwait.Receive(t, "cancelled preparation admission", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("admit a cancelled waiter = %v, want context.Canceled", err)
	}
	if second.admitted != 0 || second.documents["second"].doc != nil {
		t.Fatal("the cancelled waiter retained prepared state")
	}
	first.Release()
	if first.active() {
		t.Fatal("release retained the unadopted document")
	}
	if !reads.prepared.TryAcquire(reads.preparedBudget) {
		t.Fatal("the released preparation retained its process-wide admission")
	}
	reads.prepared.Release(reads.preparedBudget)
}

// A larger retry gives its previous grant and documents back before waiting for the larger one.
// Holding the remaining admission here makes cancellation a deterministic probe of that rule.
func TestAReweighedPreparationDropsItsOldGrantBeforeWaiting(t *testing.T) {
	t.Parallel()
	reads := newDocumentReads(20)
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
	requirePreparedAdmissionReleased(t, service)
}

func TestAPreparedWriterWaitsForALargeFollowerOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	ctx := context.Background()
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatal(err)
	}
	live := service.srv.GetDoc(artifactID)
	prepared, err := service.prepare(ctx, []string{artifactID})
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
	// While the follower is still held, and the re-preparation started beside it has not
	// answered, both database locks are free. The request's first transaction ended; no new one
	// waits on the shared mutex.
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
	select {
	case err := <-again:
		t.Fatalf("the re-preparation answered %v while the follower still held the room's catch-up", err)
	default:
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
	requirePreparedAdmissionReleased(t, service)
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
	loads.writerRead.Store(false)
	attempts := 0
	var marked []BlockRef
	err := service.WithPrepared(poolguard.WithTransactionTracking(context.Background()), nil, func(ctx context.Context) error {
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
	requirePreparedAdmissionReleased(t, service)
}

// A write of an issue's ask states whose route lists the issue's documents on the pool before its
// transaction (IssueDocuments), as api's close sweep and ask repair do, finds every cold target
// prepared in its first attempt: one attempt commits, each document is read once and outside the
// transaction, and none is discovered under the owner's lock to be prepared for a second.
func TestAnAskStateWriteThatListsItsIssuesDocumentsFirstCommitsInOneAttempt(t *testing.T) {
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
	loads.writerRead.Store(false)
	ctx := poolguard.WithTransactionTracking(context.Background())
	listed, err := IssueDocuments(ctx, database.Pool, "DOC-1")
	if err != nil {
		t.Fatalf("list the issue's documents: %v", err)
	}
	if len(listed) != len(documents) {
		t.Fatalf("listed %v, want the issue's %d documents", listed, len(documents))
	}
	attempts := 0
	var marked []BlockRef
	if err := service.WithPrepared(ctx, listed, func(ctx context.Context) error {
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
	}); err != nil {
		t.Fatalf("write the issue's cold documents: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("the write ran %d attempts, want one: every document it writes was prepared before it", attempts)
	}
	if loads.writerRead.Load() {
		t.Fatal("a writer transaction loaded or folded a document")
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
	}
	requirePreparedAdmissionReleased(t, service)
}

// A settlement that discovers a lagging room gives up its transaction before catch-up. Another
// process may settle in that gap; the restart must re-read the latest version, fence and cursor,
// not repeat the work decided by the transaction it rolled back.
func TestASettlementCatchesUpWithoutATransactionAndRechecksAConcurrentSettlement(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	parent := poolguard.WithTransactionTracking(context.Background())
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
		if poolguard.HoldsPooledConnection(parent) {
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

// A cold write's loss verdict reads the stored document after its commit (lostAtStoredHead), and
// the write keeps its writer slot until that read is done (recordPublishedLoss): no later write of
// this process to the document lands between the publish and the read. So while the read is held
// the slot is still the first write's, and a second write that replaces the very text the first
// wrote commits only once the verdict has read the store: the first write's verdict is that
// nothing it wrote was lost, never the second writer's change.
func TestAColdWritesLossVerdictReadsTheStoreUnderItsWriterSlot(t *testing.T) {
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
	if holder == nil {
		t.Error("the first write gave its writer slot back before its loss verdict read the store")
	}
	second := make(chan error, 1)
	go func() {
		second <- service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
			return preparedWrite(ctx, service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Charlie", With: "Delta"}}, model.Actor{Kind: "user", ID: "bob"}, nil)
				return err
			})
		})
	}()
	// The second write prepares, then waits for the writer slot the first write keeps until its
	// verdict has read the store: it has not answered while that read is held.
	testwait.Until(t, "the second write's preparation to read the stored document", func() (int32, bool) {
		read := loads.documents.Load()
		return read, read == 2
	})
	select {
	case err := <-second:
		t.Fatalf("the second write answered %v while the first write's loss verdict held its writer slot", err)
	default:
	}
	release()
	got := testwait.Receive(t, "the first write's answer once its verdict's read is released", first)
	if got.err != nil {
		t.Fatalf("the first write: %v", got.err)
	}
	if !got.known || len(got.lost) != 0 {
		t.Fatalf("the first write's loss verdict = lost %v, known %t; want nothing lost", got.lost, got.known)
	}
	if err := testwait.Receive(t, "the second write once the first has given its slot back", second); err != nil {
		t.Fatalf("the second write: %v", err)
	}
	if loads.writerRead.Load() {
		t.Error("a write read the stored document while it held a transaction")
	}
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "Delta paragraph.") || strings.Contains(stored, "Charlie") {
		t.Fatalf("the stored document = %q, want the second write over the first", stored)
	}
}

// preparedMarkVerdict is what verifyPreparedCommentMark answers: the mark's anchor or the error the
// route met.
type preparedMarkVerdict struct {
	anchored Anchored
	err      error
}

// verifyPreparedCommentMark is what a comment anchored to a browser's mark verifies under its
// route's preparation (api's writeComment, resolveAnchor's mark_id branch): in one joined
// transaction holding the issue's owner lock, under WithCommentMarks, the mark markID.
func verifyPreparedCommentMark(service *Service, artifactID, markID string) preparedMarkVerdict {
	var got preparedMarkVerdict
	got.err = service.WithPrepared(context.Background(), nil, func(ctx context.Context) error {
		return preparedWrite(ctx, service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
				return err
			}
			var err error
			got.anchored, err = service.VerifyMark(WithCommentMarks(ctx), artifactID, MarkComment, markID)
			return err
		})
	})
	return got
}

// heldMarkWaits makes every wait VerifyMark arms for a browser's update (markTimer) the test's to
// fire: each is sent on the channel this returns, and fires once the test sends on it. A wait left
// unfired when the test ends is fired then, so no call is left waiting on it.
func heldMarkWaits(t *testing.T, service *Service) chan chan time.Time {
	arms := make(chan chan time.Time, 4)
	service.markTimer = func(time.Duration) (<-chan time.Time, func() bool) {
		fire := make(chan time.Time, 1)
		arms <- fire
		return fire, func() bool { return true }
	}
	testcleanup.Add(t, func() {
		for {
			select {
			case fire := <-arms:
				fire <- time.Now()
			default:
				return
			}
		}
	})
	return arms
}

// awaitMarkWait is the wait the comment's verification arms (heldMarkWaits), failing the test where
// the verification answers before it waits.
func awaitMarkWait(t *testing.T, arms chan chan time.Time, done chan preparedMarkVerdict) chan time.Time {
	t.Helper()
	select {
	case fire := <-arms:
		return fire
	case got := <-done:
		t.Fatalf("the comment's verification answered %q, %v before it waited for the browser's mark", got.anchored.Quote, got.err)
	case <-time.After(roomWait(t)):
		t.Fatal("the comment's verification never waited for the browser's mark")
	}
	return nil
}

// A comment anchored to a browser's mark on a closed issue reads the mark from the stored document
// (closedIssueCommentAnchor), and the mark's append can still be in flight when the comment reads
// it: the room took it inside closeMargin, so the gate admits it, but the store does not hold it
// yet. The comment's transaction waits for nothing under the owner's lock: its read misses the mark
// and ends the attempt stale, and the route's next preparation waits for the mark outside every
// transaction under the comment's mark (awaitMark): on the stored document, with the room loaded
// owner-verified, as the wait inside the transaction did, not refused for the closed issue. Once
// the append lands and the wait ends, the next attempt anchors the comment.
func TestAClosedIssuesBrowserMarkLandingLateIsWaitedForOutsideTheTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before the close")
	service, held := closedIssueRoomService(t, database, artifactID)
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)
	arms := heldMarkWaits(t, service)
	holdOneRoomUpdate(t, held, browserCommentMark(t, service, artifactID, "b1", "typed"))
	writeIssueClosed(t, database, "DOC-1", true)

	done := make(chan preparedMarkVerdict, 1)
	go func() { done <- verifyPreparedCommentMark(service, artifactID, "b1") }()
	fire := awaitMarkWait(t, arms, done)
	taken, err := store.TryLockOwners(context.Background(), database.Pool, store.IssueOwner("DOC-1"))
	if err != nil {
		t.Fatalf("probe the issue's owner lock: %v", err)
	}
	if len(taken) != 1 {
		t.Error("the comment holds its issue's owner lock while it waits for the browser's mark")
	}
	held.let()
	waitForLandedAppends(t, service, artifactID)
	fire <- time.Now()
	got := testwait.Receive(t, "the comment once its wait for the mark has ended", done)
	if got.err != nil || got.anchored.Quote != "typed" {
		t.Fatalf("the comment's anchor = %q, %v; want the mark the store took while it waited", got.anchored.Quote, got.err)
	}
}

// The same comment, whose browser's mark the store never takes: the wait outside the transaction
// ends with its time, and the next attempt, reading the stored document under the owner's lock,
// answers ErrAnchorMissing, which the browser's margin recovers from, as the wait inside the
// transaction answered - not ErrIssueClosed, which a wait outside the comment's mark meets on a
// closed issue.
func TestAClosedIssuesBrowserMarkTheStoreNeverTakesIsMissingOnceTheWaitEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before the close")
	service, _ := closedIssueRoomService(t, database, artifactID)
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	arms := heldMarkWaits(t, service)
	writeIssueClosed(t, database, "DOC-1", true)

	done := make(chan preparedMarkVerdict, 1)
	go func() { done <- verifyPreparedCommentMark(service, artifactID, "never") }()
	fire := awaitMarkWait(t, arms, done)
	fire <- time.Now()
	got := testwait.Receive(t, "the comment once its wait for the mark has ended", done)
	if !errors.Is(got.err, ErrAnchorMissing) || errors.Is(got.err, ErrIssueClosed) {
		t.Fatalf("the comment's anchor = %v, want ErrAnchorMissing", got.err)
	}
}

// A prune whose process died between its two transactions leaves its checkpoint standing with the
// rows above its ceiling still stored (strandPruneCheckpoint). A room loads at that ceiling, which
// a catch-up counts as the head too (headVersion), while a settlement compares the room's cursor
// with the newest row: the room stands behind, and no catch-up brings it further. The settlement
// catches up once, outside its transaction, finds the room where it was, and stops short with
// ErrRoomBehindHead - a retry a settle delay on - rather than taking its locks and catching up
// again at once for as long as the checkpoint stands.
func TestASettlementOverAStrandedPruneStopsShortAfterOneCatchUp(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	ceiling := storedHead(t, database, artifactID)
	appendAsAnotherProcess(t, loads.VersionedStore, artifactID, "Above the ceiling.")
	strandPruneCheckpoint(t, database, artifactID, ceiling)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	if through := service.cursorOf(service.srv.GetDoc(artifactID)).heldThrough(); through != ceiling {
		t.Fatalf("the room loaded through update %d, want the checkpoint's ceiling %d", through, ceiling)
	}
	// Stops a settlement that loops at its fourth lock, so the row fails rather than spins.
	parent, stop := context.WithCancel(context.Background())
	defer stop()
	var locked, reads atomic.Int32
	service.afterSettleLock = func(room string) {
		if room == artifactID && locked.Add(1) > 3 {
			stop()
		}
	}
	service.catchUps.afterRead = func(room string) {
		if room == artifactID {
			reads.Add(1)
		}
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	outcome := service.settleRoomWithin(parent, artifactID, generation, true)
	if outcome.next != settleRetry || !errors.Is(outcome.err, ErrRoomBehindHead) {
		t.Fatalf("the settlement over the stranded prune = %#v, want a retry on ErrRoomBehindHead", outcome)
	}
	if locked.Load() != 1 || reads.Load() != 1 {
		t.Fatalf("the settlement took %d cursor locks and made %d catch-ups, want one of each", locked.Load(), reads.Load())
	}
	closeDocumentRoom(t, service, artifactID)
}

// coldIssueDocument is a document of issue DOC-<issue> holding markdown, with no room resident.
func coldIssueDocument(t *testing.T, service *Service, issue int, markdown string) string {
	t.Helper()
	document := createIssueDocument(t, service.store, issue, "# Document")
	seedServiceText(t, service, document, markdown)
	closeDocumentRoom(t, service, document)
	return document
}

// preparedEditOf is a prepared write of preparedEdit to artifactID (WithPrepared), as an edit's
// route makes it.
func preparedEditOf(ctx context.Context, service *Service, artifactID string) error {
	return service.WithPrepared(ctx, []string{artifactID}, func(ctx context.Context) error {
		return preparedWrite(ctx, service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	})
}

// Each prepared document is admitted with its stored history's bytes, at least
// preparedDocumentFloor (Preparation.admit), not with a share of the fold slots. So cold writes of
// one issue queued on its owner lock, five of them - more than the four fold slots - hold a floor
// each, and a cold write of an unrelated issue is prepared and committed beside them at once.
func TestQueuedPreparedWritesOfOneOwnerLetAnUnrelatedColdWriteThrough(t *testing.T) {
	t.Parallel()
	service, _, database, first := newPreparedLoadService(t, preparedBase)
	service.reads = newDocumentReads(64 << 20)
	documents := []string{first}
	for range 4 {
		documents = append(documents, coldIssueDocument(t, service, 1, preparedBase))
	}
	unrelated := coldIssueDocument(t, service, 2, preparedBase)
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner's holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("DOC-1")); err != nil {
		t.Fatalf("hold the owner's lock: %v", err)
	}
	queued := make(chan error, len(documents))
	for _, document := range documents {
		go func() { queued <- preparedEditOf(ctx, service, document) }()
	}
	storetest.WaitForLockWaiters(t, holder, len(documents))
	service.reads.mu.Lock()
	held := service.reads.preparedBytes
	service.reads.mu.Unlock()
	if want := int64(len(documents)) * preparedDocumentFloor; held != want {
		t.Errorf("the queued writes hold %d of the admission, want a floor each, %d", held, want)
	}
	unrelatedDone := make(chan error, 1)
	go func() { unrelatedDone <- preparedEditOf(ctx, service, unrelated) }()
	if err := testwait.Receive(t, "the unrelated issue's cold write beside the queued writes", unrelatedDone); err != nil {
		t.Fatalf("the unrelated issue's cold write: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner's lock: %v", err)
	}
	for range documents {
		if err := testwait.Receive(t, "a queued write once the owner's lock is free", queued); err != nil {
			t.Fatalf("a queued write: %v", err)
		}
	}
	for _, document := range append(documents, unrelated) {
		if got := storedMarkdown(t, database, document); !strings.Contains(got, "Charlie paragraph.") {
			t.Errorf("document %s = %q, want its edit", document, got)
		}
	}
	requirePreparedAdmissionReleased(t, service)
}

// A preparation of several small documents holds a floor of the admission for each, so a cold
// write of another document is prepared and committed beside it, and the read cache keeps its
// renderings. Even a preparation holding all of the admission leaves the read cache its half of
// the budget (documentReads.preparedBudget).
func TestAPreparationOfSmallDocumentsLeavesRoomForOtherWritesAndTheReadCache(t *testing.T) {
	t.Parallel()
	service, _, _, first := newPreparedLoadService(t, preparedBase)
	service.reads = newDocumentReads(64 << 20)
	documents := []string{first}
	for range 3 {
		documents = append(documents, coldIssueDocument(t, service, 1, preparedBase))
	}
	cached := coldIssueDocument(t, service, 2, preparedBase)
	other := coldIssueDocument(t, service, 3, preparedBase)
	ctx := context.Background()
	if _, err := service.Text(ctx, cached); err != nil {
		t.Fatalf("read the cached document cold: %v", err)
	}
	if !cacheHas(service, cached) {
		t.Fatal("the cold read cached no rendering")
	}
	prepared, err := service.prepare(ctx, documents)
	if err != nil {
		t.Fatalf("prepare the documents: %v", err)
	}
	defer prepared.Release()
	if want := int64(len(documents)) * preparedDocumentFloor; prepared.admitted != want {
		t.Fatalf("the preparation of %d small documents holds %d of the admission, want a floor each, %d", len(documents), prepared.admitted, want)
	}
	if err := preparedEditOf(ctx, service, other); err != nil {
		t.Fatalf("a cold write beside the preparation: %v", err)
	}
	if !cacheHas(service, cached) {
		t.Error("the preparations dropped the read cache's rendering")
	}
	prepared.Release()
	whole := service.newPreparation(nil)
	defer whole.Release()
	if err := whole.reserve(ctx, service.reads.budget); err != nil {
		t.Fatalf("reserve all of the admission: %v", err)
	}
	if whole.admitted != service.reads.preparedBudget {
		t.Fatalf("a preparation asking for the whole budget holds %d, want all of the admission, %d", whole.admitted, service.reads.preparedBudget)
	}
	if !cacheHas(service, cached) {
		t.Error("a preparation holding all of the admission dropped the read cache's rendering")
	}
}

// A prepared write gives back what its preparation read, and the admission it held, once its
// transaction ends (Ledger.endPreparation), not once its route returns: what a route does after its
// commit - its response, a suggestion's lookups, a mention's delivery - holds none of it. A
// document the route prepared and its transaction never wrote goes then too.
func TestAPreparedWriteGivesItsAdmissionBackAsItsTransactionCommits(t *testing.T) {
	t.Parallel()
	service, _, _, artifactID := newPreparedLoadService(t, preparedBase)
	unwritten := coldIssueDocument(t, service, 1, preparedBase)
	var during, after int64
	var kept []string
	err := service.WithPrepared(context.Background(), []string{artifactID, unwritten}, func(ctx context.Context) error {
		prepared, _ := ctx.Value(preparationContextKey{}).(*Preparation)
		during = prepared.admitted
		if err := preparedWrite(ctx, service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		}); err != nil {
			return err
		}
		service.reads.mu.Lock()
		after = service.reads.preparedBytes
		service.reads.mu.Unlock()
		for document, read := range prepared.documents {
			if read.stored || read.doc != nil {
				kept = append(kept, document)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("the prepared write: %v", err)
	}
	if during == 0 {
		t.Fatal("the preparation held none of the admission")
	}
	if after != 0 || len(kept) != 0 {
		t.Fatalf("once its transaction committed the route still held %d of the admission and the reads of %v", after, kept)
	}
}

// A write waiting for the admission of prepared documents waits holding nothing - no read, no
// transaction, no admission of its own - and its request's end ends the wait: the write answers
// the context's error, runs no attempt and leaves the admission as it found it.
func TestAPreparedWriteCancelledWhileItWaitsForAdmissionHoldsNothing(t *testing.T) {
	t.Parallel()
	service, loads, _, artifactID := newPreparedLoadService(t, preparedBase)
	service.reads = newDocumentReads(64 << 20)
	whole := service.newPreparation(nil)
	if err := whole.reserve(context.Background(), service.reads.preparedBudget); err != nil {
		t.Fatalf("reserve all of the admission: %v", err)
	}
	defer whole.Release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var attempted atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- service.WithPrepared(ctx, []string{artifactID}, func(context.Context) error {
			attempted.Store(true)
			return nil
		})
	}()
	// TryAcquire of nothing fails only while a waiter is queued for the admission.
	testwait.Until(t, "the write to queue for the admission", func() (bool, bool) {
		queued := !service.reads.prepared.TryAcquire(0)
		return queued, queued
	})
	cancel()
	if err := testwait.Receive(t, "the cancelled write", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("the write cancelled while it waited = %v, want context.Canceled", err)
	}
	if attempted.Load() {
		t.Error("the cancelled write ran an attempt")
	}
	if got := loads.documents.Load(); got != 0 {
		t.Errorf("the cancelled write read the stored document %d times", got)
	}
	service.reads.mu.Lock()
	held := service.reads.preparedBytes
	service.reads.mu.Unlock()
	if held != service.reads.preparedBudget {
		t.Errorf("the admission holds %d, want only the other preparation's %d", held, service.reads.preparedBudget)
	}
	whole.Release()
	if err := preparedEditOf(context.Background(), service, artifactID); err != nil {
		t.Fatalf("a write once the admission is free: %v", err)
	}
	requirePreparedAdmissionReleased(t, service)
}

// storeHistoryRow stores update as the next row of artifactID's history, straight into the table,
// as another process's append leaves it, with no check of what it holds.
func storeHistoryRow(t *testing.T, database *store.Store, artifactID string, update []byte) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $1, coalesce(max(version), 0) + 1, $2, true from doc_updates where artifact_id = $1
	`, artifactID, update); err != nil {
		t.Fatalf("store a row of the document's history: %v", err)
	}
}

// A stored history can already park an item: a row whose update waits for one no row holds. A
// prepared read of it parks that item as a load does, and the transaction still takes up an append
// that landed after the preparation (currentPrepared): the append parks nothing more than the read
// did, so the write lands in one attempt, from its one preparation.
func TestAPreparedReadOfAHistoryThatParksStillTakesUpAnAppend(t *testing.T) {
	t.Parallel()
	service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
	ctx := context.Background()
	other, err := loads.VersionedStore.LoadDocument(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document as another process: %v", err)
	}
	before := other.Doc.StateVector()
	other.Doc.Transact(typeParagraph(other.Doc, "Other paragraph."))
	keystroke := crdt.EncodeStateAsUpdateV1(other.Doc, before)
	writer := crdt.New(crdt.WithClientID(7))
	text := writer.GetText("pending")
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
	written := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 4, " later", nil) })
	storeHistoryRow(t, database, artifactID, crdt.EncodeStateAsUpdateV1(writer, written))
	if parked, err := loads.VersionedStore.LoadDocument(ctx, artifactID); err != nil || parked.Doc.PendingStats().Items == 0 {
		t.Fatalf("the stored history parks nothing (%v): the fixture is wrong", err)
	}
	attempts := 0
	err = service.WithPrepared(ctx, []string{artifactID}, func(ctx context.Context) error {
		attempts++
		if attempts == 1 {
			storeHistoryRow(t, database, artifactID, keystroke)
		}
		return preparedWrite(ctx, service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, preparedEdit, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	})
	if err != nil {
		t.Fatalf("apply the prepared edit: %v", err)
	}
	if attempts != 1 || loads.documents.Load() != 1 {
		t.Errorf("the write ran %d attempts from %d preparations, want one of each: the append parks nothing the read did not", attempts, loads.documents.Load())
	}
	if loads.writerRead.Load() {
		t.Error("the write read the stored document while it held a transaction")
	}
	stored := storedMarkdown(t, database, artifactID)
	for _, want := range []string{"Other paragraph.", "Alpha paragraph.", "Charlie paragraph."} {
		if !strings.Contains(stored, want) {
			t.Errorf("the stored document %q does not hold %q", stored, want)
		}
	}
	requirePreparedAdmissionReleased(t, service)
}

var errAbandonedOperation = errors.New("the test fails the operation after it changed the fork")

// An operation that changes a prepared cold fork and then fails is abandoned
// (liveOperation.abandon): the fork goes, and the transaction's next operation needs it again. It
// is built again from the prepared read, never from a load of the store inside the transaction
// (rebuildFork), with what the transaction's earlier operations recorded applied to it. The first
// attempt took the read up as its fork and has no base to build from, so it ends stale once; its
// next preparation keeps the read as a base (keepBase), and the attempt after it builds the fork
// again from a copy of that base, keeping every operation that succeeded and nothing of the one
// that failed.
func TestAnAbandonedOperationOnAPreparedColdForkIsBuiltAgainFromItsPreparedRead(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	abandon := func(ctx context.Context, service *Service, artifactID string) error {
		err := service.applyLive(ctx, artifactID, alice, func(doc *crdt.Doc, _ pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
			transact(typeParagraph(doc, "Abandoned paragraph."))
			return errAbandonedOperation
		})
		switch {
		case errors.Is(err, errAbandonedOperation):
			return nil
		case err == nil:
			return errors.New("the operation that failed after it changed the fork was recorded")
		}
		return err
	}
	edit := func(find, with string) func(context.Context, *Service, string) error {
		return func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, alice, nil)
			return err
		}
	}
	for _, test := range []struct {
		name       string
		operations []func(context.Context, *Service, string) error
		want       string
	}{
		{
			name:       "an abandoned operation between two that succeed",
			operations: []func(context.Context, *Service, string) error{edit("Bravo", "Charlie"), abandon, edit("Alpha", "Delta")},
			want:       "Delta paragraph.\n\nCharlie paragraph.\n",
		},
		{
			name:       "an abandoned first operation",
			operations: []func(context.Context, *Service, string) error{abandon, edit("Bravo", "Charlie")},
			want:       "Alpha paragraph.\n\nCharlie paragraph.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, loads, database, artifactID := newPreparedLoadService(t, preparedBase)
			attempts := 0
			err := service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
				attempts++
				if attempts > 3 {
					return fmt.Errorf("the write went stale %d times", attempts-1)
				}
				return preparedWrite(ctx, service, func(ctx context.Context) error {
					for _, operation := range test.operations {
						if err := operation(ctx, service, artifactID); err != nil {
							return err
						}
					}
					return nil
				})
			})
			if err != nil {
				t.Fatalf("the transaction's operations: %v", err)
			}
			if attempts != 2 {
				t.Errorf("the write ran %d attempts, want two: one that needs the base, one that has it", attempts)
			}
			if loads.writerRead.Load() {
				t.Error("the write read the stored document while it held a transaction")
			}
			if got := loads.documents.Load(); got != 2 {
				t.Errorf("the write read the stored document %d times, want one preparation for each attempt", got)
			}
			if got := storedMarkdown(t, database, artifactID); got != test.want {
				t.Fatalf("the stored document = %q, want %q", got, test.want)
			}
			requirePreparedAdmissionReleased(t, service)
		})
	}
}

// A multi-document ask-state write registers for its preparation only the documents it writes
// (WriteIssueAskStates), in the list's order: a retired document takes no write, so it is neither
// read nor decoded outside the transaction.
func TestAMultiDocumentAskStateWritePreparesNoRetiredDocument(t *testing.T) {
	t.Parallel()
	service, loads, database, first := newPreparedLoadService(t, "Context\n\n"+freshBlock)
	serveTwoBuilds(t, database)
	second := coldIssueDocument(t, service, 1, "Context\n\n"+freshBlock)
	retired := coldIssueDocument(t, service, 1, "Context\n\n"+freshBlock)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, retired, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	loads.room = ""
	loads.readCounts.Clear()
	loads.documents.Store(0)
	loads.writerRead.Store(false)
	attempts := 0
	var marked []BlockRef
	err = service.WithPrepared(poolguard.WithTransactionTracking(ctx), nil, func(ctx context.Context) error {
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
		t.Fatalf("write the issue's documents: %v", err)
	}
	if attempts != 2 || loads.writerRead.Load() {
		t.Fatalf("the write ran %d attempts, read inside a transaction %t; want discovery then one prepared commit", attempts, loads.writerRead.Load())
	}
	if _, read := loads.readCounts.Load(retired); read {
		t.Error("the write prepared the retired document it never writes")
	}
	for _, document := range []string{first, second} {
		count, read := loads.readCounts.Load(document)
		if !read || count.(*atomic.Int32).Load() != 1 {
			t.Errorf("document %s was not prepared exactly once", document)
		}
	}
	if len(marked) != 2 {
		t.Fatalf("wrote %d unindexed ask blocks, want the two documents' that are not retired", len(marked))
	}
}
