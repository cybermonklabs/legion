//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const preloadedText = "Alpha paragraph.\n\nBravo paragraph.\n\nCharlie paragraph.\n"

var preloadedAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

type countedLoads struct {
	VersionedStore
	room     string
	loads    atomic.Int64
	gate     chan struct{}
	entered  chan struct{}
	mu       sync.Mutex
	inFlight int
	most     int
}

func (s *countedLoads) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	s.count(room)
	return s.VersionedStore.Load(ctx, room)
}

func (s *countedLoads) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	s.count(room)
	return s.VersionedStore.LoadDocument(ctx, room)
}

func (s *countedLoads) loadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	s.count(room)
	if room == s.room && s.gate != nil {
		s.mu.Lock()
		s.inFlight++
		s.most = max(s.most, s.inFlight)
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.inFlight--
			s.mu.Unlock()
		}()
		s.entered <- struct{}{}
		<-s.gate
	}
	return s.VersionedStore.(editLoader).loadForEdit(ctx, room, client)
}

func (s *countedLoads) count(room string) {
	if room == s.room {
		s.loads.Add(1)
	}
}

func (s *countedLoads) loading() (now, most int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight, s.most
}

func newPreloadService(t *testing.T, markdown string) (*Service, *store.Store, *countedLoads, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	loads := &countedLoads{VersionedStore: NewPgVersioned(database), room: artifactID}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle, deps.SafeDeleteHooks = loads, time.Hour, &safedeletehooks.Switches{}
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, markdown)
	closeDocumentRoom(t, service, artifactID)
	return service, database, loads, artifactID
}

func applyLoadedEdit(service *Service, loaded context.Context, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, beforeCommit func()) (EditOutcome, *Ledger, error) {
	tx, err := service.store.Pool.Begin(loaded)
	if err != nil {
		return EditOutcome{}, nil, fmt.Errorf("begin the edit's transaction: %w", err)
	}
	defer tx.Rollback(loaded)
	joined, ledger := service.Join(loaded, tx)
	defer ledger.Discard()
	outcome, err := service.ApplyOps(joined, artifactID, ops, preloadedAgent, precondition)
	if err != nil {
		return outcome, ledger, err
	}
	if _, err := service.SnapshotVersion(joined, artifactID, preloadedAgent); err != nil {
		return outcome, ledger, err
	}
	beforeCommit()
	return outcome, ledger, ledger.Commit(loaded)
}

func editUnderTheLock(t *testing.T, service *Service, loads *countedLoads, loaded context.Context, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition) (EditOutcome, int64) {
	t.Helper()
	before := loads.loads.Load()
	var underLock int64
	outcome, _, err := applyLoadedEdit(service, loaded, artifactID, ops, precondition, func() { underLock = loads.loads.Load() - before })
	if err != nil {
		t.Fatalf("the edit after the load before the lock: %v", err)
	}
	return outcome, underLock
}

func loadBeforeTheLock(t *testing.T, service *Service, loads *countedLoads, artifactID string) context.Context {
	t.Helper()
	before := loads.loads.Load()
	loaded, err := service.LoadBeforeLock(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("the load before the lock: %v", err)
	}
	if made := loads.loads.Load() - before; made != 1 {
		t.Fatalf("the load before the lock loaded the stored document %d times, want once", made)
	}
	return loaded
}

func requireEditStored(t *testing.T, database *store.Store, artifactID string, outcome EditOutcome, want string) {
	t.Helper()
	if got := storedMarkdown(t, database, artifactID); got != want {
		t.Fatalf("the store holds %q, want %q", got, want)
	}
	if stored := tokenOfStored(t, database, artifactID); outcome.Token != stored {
		t.Fatalf("the edit answered the token %s, want the stored document's %s: it edited a document the store does not hold", outcome.Token, stored)
	}
}

func historyBounds(t *testing.T, database *store.Store, artifactID string) (low, high int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(min(version), 0), coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&low, &high); err != nil {
		t.Fatalf("read the stored history's bounds: %v", err)
	}
	return low, high
}

func TestAColdEditLoadsItsDocumentOnceAndNotUnderTheLock(t *testing.T) {
	t.Parallel()
	for _, raised := range []bool{false, true} {
		name := "the original generation"
		if raised {
			name = "a raised generation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			if raised {
				head := storedHead(t, database, artifactID)
				if err := service.persistence.PruneAfter(context.Background(), artifactID, persistence.Version(head), nil); err != nil {
					t.Fatalf("raise the history generation before the load: %v", err)
				}
			}
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Bravo", "Baker"), nil)
			if underLock != 0 {
				t.Errorf("the edit loaded the stored document %d times under the lock, want none: it had loaded it before", underLock)
			}
			requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n")
		})
	}
}

func TestACompactionBetweenTheLoadAndTheLock(t *testing.T) {
	t.Parallel()
	for _, past := range []bool{false, true} {
		name := "up to the load's head"
		if past {
			name = "past the load's head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			if _, err := joinedApplyOps(service, artifactID, replaceOp("Alpha", "Able"), preloadedAgent, nil); err != nil {
				t.Fatalf("the edit before the load: %v", err)
			}
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			_, head := historyBounds(t, database, artifactID)
			if _, err := joinedApplyOps(service, artifactID, replaceOp("Bravo", "Baker"), preloadedAgent, nil); err != nil {
				t.Fatalf("another edit after the load: %v", err)
			}
			rule, folded := compactRule{keep: 2}, head
			if past {
				rule, folded = compactRule{keep: 1}, head+1
			}
			result, err := NewPgVersioned(database).compactRoom(context.Background(), artifactID, rule, true)
			if err != nil || result.outcome != compactCompacted {
				t.Fatalf("compact the history: %+v, %v", result, err)
			}
			if low, high := historyBounds(t, database, artifactID); low != folded || high != head+1 {
				t.Fatalf("the compaction left the history from %d to %d, want it folded through %d with the head at %d", low, high, folded, head+1)
			}

			outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Charlie", "Chandler"), nil)
			want := int64(0)
			if past {
				want = 1
			}
			if underLock != want {
				t.Errorf("the edit loaded the stored document %d times under the lock, want %d", underLock, want)
			}
			requireEditStored(t, database, artifactID, outcome, "Able paragraph.\n\nBaker paragraph.\n\nChandler paragraph.\n")
		})
	}
}

func TestAHistoryReplacedBetweenTheLoadAndTheLockAtTheLoadsHeadIsLoadedAgain(t *testing.T) {
	t.Parallel()
	for _, replacement := range []struct {
		name    string
		replace func(t *testing.T, service *Service, artifactID string, head int64)
	}{
		{"a prune", func(t *testing.T, service *Service, artifactID string, head int64) {
			if err := service.persistence.PruneAfter(context.Background(), artifactID, persistence.Version(head-1), nil); err != nil {
				t.Fatalf("prune the edit before the load: %v", err)
			}
		}},
		{"a delete", func(t *testing.T, service *Service, artifactID string, _ int64) {
			if err := service.persistence.Delete(context.Background(), artifactID); err != nil {
				t.Fatalf("delete the stored history: %v", err)
			}
			seedServiceText(t, service, artifactID, preloadedText)
		}},
	} {
		t.Run(replacement.name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			if _, err := joinedApplyOps(service, artifactID, replaceOp("Alpha", "Able"), preloadedAgent, nil); err != nil {
				t.Fatalf("the edit before the load: %v", err)
			}
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			generation, head := docRoomStateRow(t, database, artifactID)
			replacement.replace(t, service, artifactID, head)
			if _, err := joinedApplyOps(service, artifactID, replaceOp("Bravo", "Baker"), preloadedAgent, nil); err != nil {
				t.Fatalf("the edit after %s: %v", replacement.name, err)
			}
			if now, at := docRoomStateRow(t, database, artifactID); now <= generation || at != head {
				t.Fatalf("%s and the edit after it left the row (%d, %d), want a generation past %d at the load's head %d: nothing here is tested unless the load's head is reused", replacement.name, now, at, generation, head)
			}

			outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Charlie", "Chandler"), nil)
			if underLock != 1 {
				t.Errorf("the edit loaded the stored document %d times under the lock, want once: %s replaced the history it loaded before the lock", underLock, replacement.name)
			}
			requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBaker paragraph.\n\nChandler paragraph.\n")
		})
	}
}

func TestAnEditKeepsAPagesWriteBetweenItsLoadAndItsLock(t *testing.T) {
	t.Parallel()
	for _, between := range []struct {
		name              string
		deleted, checkOff bool
	}{
		{name: "the page closed"},
		{name: "the document deleted and restored", deleted: true},
		{name: "the document deleted and restored with the generation check off", deleted: true, checkOff: true},
	} {
		t.Run(between.name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			service.safeDeleteHooks.Set(safedeletehooks.Settings{GenerationCheckOff: between.checkOff})
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("a page opens the document: %v", err)
			}
			if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Page paragraph.\n"), make(chan struct{})); err != nil {
				t.Fatalf("the page edits the document: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			if between.deleted {
				markDocumentDeleted(t, database, "DOC-1", artifactID)
				if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
					t.Fatal(err)
				}
			} else {
				closeDocumentRoom(t, service, artifactID)
			}

			if between.deleted && !between.checkOff {
				_, _, err := applyLoadedEdit(service, loaded, artifactID, replaceOp("Bravo", "Baker"), nil, func() {})
				if !errors.Is(err, ErrDocumentDeletedSinceRead) {
					t.Fatalf("the edit made before the delete and the restore answered %v, want ErrDocumentDeletedSinceRead", err)
				}
				if got, want := storedMarkdown(t, database, artifactID), preloadedText+"\nPage paragraph.\n"; got != want {
					t.Fatalf("the store holds %q, want %q: the page's write and nothing of the refused edit", got, want)
				}
				return
			}
			outcome, _ := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Bravo", "Baker"), nil)
			requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n\nPage paragraph.\n")
		})
	}
}

func TestAConditionalTableDeleteLoadsItsDocumentOnceAndNotUnderTheLock(t *testing.T) {
	t.Parallel()
	service, database, loads, artifactID := newPreloadService(t, "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\nAlpha paragraph.\n")
	table := persistedProofTree(t, database, artifactID).Children[0]
	precondition := &model.EditPrecondition{Document: tokenOfStored(t, database, artifactID)}
	loaded := loadBeforeTheLock(t, service, loads, artifactID)
	outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, []model.EditOp{{Op: "delete_row", Block: table.ID(), Index: []byte("1")}}, precondition)
	if underLock != 0 {
		t.Errorf("the table delete loaded the stored document %d times under the lock, want none: its check of the table and its fork read the document loaded before", underLock)
	}
	if stored := storedMarkdown(t, database, artifactID); strings.Contains(stored, "| delete | row |") || !strings.Contains(stored, "| retain | row |") {
		t.Fatalf("the store holds %q, want the table without its first row", stored)
	}
	if stored := tokenOfStored(t, database, artifactID); outcome.Token != stored {
		t.Fatalf("the edit answered the token %s, want the stored document's %s", outcome.Token, stored)
	}
}

func TestABurstOfEditsWithoutAPreconditionIsNeverRefusedAsBusy(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := context.Background()
	first, err := service.AcquireEditTurn(ctx, artifactID)
	if err != nil {
		t.Fatalf("take the first turn: %v", err)
	}
	held := sync.OnceFunc(first)
	testcleanup.Add(t, held)
	const burst = maxQueuedConditionalEdits + 8
	answers := make(chan error, burst+1)
	var answered atomic.Int64
	take := func(acquire func(context.Context, string) (func(), error)) {
		release, err := acquire(ctx, artifactID)
		if err == nil {
			release()
		}
		answered.Add(1)
		answers <- err
	}
	for range burst {
		go take(service.AcquireEditTurn)
	}
	waitForEditGateUsers(t, service, artifactID, &answered, burst+1)
	if queued := queuedConditionalEdits(service, artifactID); queued != 0 {
		t.Fatalf("%d edits without a precondition hold %d places in the conditional edit queue, want none", burst+1, queued)
	}
	go take(service.AcquireConditionalEdit)
	waitForEditGateUsers(t, service, artifactID, &answered, burst+2)
	testwait.Until(t, "the conditional edit's place in the queue", func() (int, bool) {
		queued := queuedConditionalEdits(service, artifactID)
		return queued, queued == 1 || answered.Load() > 0
	})
	held()
	for range burst + 1 {
		if err := testwait.Receive(t, "an edit's turn", answers); err != nil {
			t.Fatalf("an edit beside %d edits without a precondition = %v, want its turn: an edit without one holds no place in the conditional edit queue", burst, err)
		}
	}
}

func waitForEditGateUsers(t *testing.T, service *Service, artifactID string, answered *atomic.Int64, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d edits to wait at the document's gate or answer", want), func() (int, bool) {
		users := int(answered.Load())
		if value, ok := service.conditionalGates.Load(artifactID); ok {
			gate := value.(*conditionalEditGate)
			gate.mu.Lock()
			users += gate.users
			gate.mu.Unlock()
		}
		return users, users == want
	})
}

func queuedConditionalEdits(service *Service, artifactID string) int {
	value, ok := service.conditionalGates.Load(artifactID)
	if !ok {
		return 0
	}
	gate := value.(*conditionalEditGate)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	return gate.queued
}

func TestEditsWithoutAPreconditionLoadOneAtATime(t *testing.T) {
	t.Parallel()
	service, database, loads, artifactID := newPreloadService(t, preloadedText)
	loads.gate, loads.entered = make(chan struct{}), make(chan struct{}, 8)
	open := sync.OnceFunc(func() { close(loads.gate) })
	var wg sync.WaitGroup
	testcleanup.Add(t, func() {
		open()
		wg.Wait()
	})
	edits := make(chan error, 2)
	edit := func(find, with string) {
		defer wg.Done()
		release, err := service.AcquireEditTurn(context.Background(), artifactID)
		if err != nil {
			edits <- err
			return
		}
		defer release()
		loaded, err := service.LoadBeforeLock(context.Background(), artifactID)
		if err != nil {
			edits <- err
			return
		}
		_, _, err = applyLoadedEdit(service, loaded, artifactID, replaceOp(find, with), nil, func() {})
		edits <- err
	}
	wg.Add(2)
	go edit("Alpha", "Able")
	testwait.Receive(t, "the first edit's load", loads.entered)
	go edit("Bravo", "Baker")
	waitForEditGateUsers(t, service, artifactID, new(atomic.Int64), 2)
	if running, _ := loads.loading(); running != 1 {
		t.Fatalf("%d edits load the document while the first holds its turn, want 1", running)
	}
	open()
	for range 2 {
		if err := testwait.Receive(t, "an edit to finish", edits); err != nil {
			t.Fatalf("an edit: %v", err)
		}
	}
	wg.Wait()
	if _, most := loads.loading(); most != 1 {
		t.Errorf("%d edits without a precondition loaded the document at once, want one at a time", most)
	}
	if got, want := storedMarkdown(t, database, artifactID), "Able paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"; got != want {
		t.Fatalf("the store holds %q, want %q", got, want)
	}
}

func TestAColdEditJudgesItsTextAfterItsCommit(t *testing.T) {
	t.Parallel()
	const (
		own      = "the head is the edit's own append"
		late     = "a write lands after the edit's append"
		replaced = "a prune and a write reuse the edit's append's version"
	)
	for _, after := range []string{own, late, replaced} {
		t.Run(after, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			removeBaker := func() {
				if err := AppendStoredChangeForTest(context.Background(), database, artifactID, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					fragment.Delete(txn, 1, 1)
					return nil
				}); err != nil {
					t.Errorf("the write after the edit's append: %v", err)
				}
			}
			switch after {
			case late:
				service.beforePublish = func(*liveWrite) { removeBaker() }
			case replaced:
				service.beforePublish = func(write *liveWrite) {
					appended := int64(write.versions[len(write.versions)-1])
					if err := service.persistence.PruneAfter(context.Background(), artifactID, persistence.Version(appended-1), nil); err != nil {
						t.Errorf("prune the edit's append: %v", err)
					}
					removeBaker()
					if generation, head := docRoomStateRow(t, database, artifactID); generation <= write.generation || head != appended {
						t.Errorf("the prune and the write left the row (%d, %d), want a generation past the edit's %d at its append's version %d: nothing here is tested unless the version is reused", generation, head, write.generation, appended)
					}
				}
			}
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			var committed int64
			_, ledger, err := applyLoadedEdit(service, loaded, artifactID, replaceOp("Bravo", "Baker"), nil, func() { committed = loads.loads.Load() })
			if err != nil {
				t.Fatalf("the edit: %v", err)
			}
			afterCommit := loads.loads.Load() - committed
			lost, verdict := ledger.LostOps(artifactID)
			if after == own {
				if afterCommit != 0 {
					t.Errorf("the check after the commit loaded the stored document %d times, want none: the stored head is the edit's own append, so the document the edit wrote is the stored one", afterCommit)
				}
				if !verdict || len(lost) != 0 {
					t.Fatalf("the edit's lost operations = %v (verdict %t), want none", lost, verdict)
				}
				return
			}
			if afterCommit != 1 {
				t.Errorf("the check after the commit loaded the stored document %d times, want once: %s", afterCommit, after)
			}
			if !verdict || !slices.Equal(lost, []int{0}) {
				t.Fatalf("the edit's lost operations = %v (verdict %t), want [0]: the write after its append removed its text", lost, verdict)
			}
		})
	}
}
