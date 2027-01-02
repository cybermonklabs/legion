//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	folds    atomic.Int64
	fail     atomic.Pointer[error]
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

func (s *countedLoads) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	s.count(room)
	if err := s.fail.Swap(nil); err != nil {
		return LoadedDocument{}, *err
	}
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
		select {
		case s.entered <- struct{}{}:
		case <-ctx.Done():
			return LoadedDocument{}, ctx.Err()
		}
		select {
		case <-s.gate:
		case <-ctx.Done():
			return LoadedDocument{}, ctx.Err()
		}
	}
	return s.VersionedStore.LoadForEdit(ctx, room, client)
}

func (s *countedLoads) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	if room == s.room {
		s.folds.Add(1)
	}
	return s.VersionedStore.LoadRoom(ctx, room)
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
	service := newPreloadServiceOn(t, database, loads, nil)
	seedServiceText(t, service, artifactID, markdown)
	closeDocumentRoom(t, service, artifactID)
	return service, database, loads, artifactID
}

func newPreloadServiceOn(t *testing.T, database *store.Store, versioned VersionedStore, logger *slog.Logger) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle, deps.SafeDeleteHooks = versioned, time.Hour, &safedeletehooks.Switches{}
	if logger != nil {
		deps.Logger = logger
	}
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service
}

func applyLoadedEdit(service *Service, loaded context.Context, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, beforeCommit func()) (outcome EditOutcome, ledger *Ledger, err error) {
	err = joinedWriteContext(loaded, service, func(joined context.Context) error {
		ledger = ledgerFrom(joined)
		var err error
		if outcome, err = service.ApplyOps(joined, artifactID, ops, preloadedAgent, precondition); err != nil {
			return err
		}
		if _, err := service.SnapshotVersion(joined, artifactID, preloadedAgent); err != nil {
			return err
		}
		beforeCommit()
		return nil
	})
	return outcome, ledger, err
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

func editInTurn(ctx context.Context, service *Service, artifactID string, ops []model.EditOp) (outcome EditOutcome, err error) {
	owner := store.ArtifactOwner(artifactID)
	loaded, load := service.LoadBeforeLock(ctx, artifactID, owner)
	tx, err := service.store.Pool.BeginInTurnLoading(loaded, load, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, owner)
	})
	if err != nil {
		return EditOutcome{}, err
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(loaded, tx)
	defer ledger.Discard()
	if outcome, err = service.ApplyOps(joined, artifactID, ops, preloadedAgent, nil); err != nil {
		return EditOutcome{}, err
	}
	if _, err := service.SnapshotVersion(joined, artifactID, preloadedAgent); err != nil {
		return EditOutcome{}, err
	}
	return outcome, ledger.Commit(loaded)
}

func awaitEditInMemory(t *testing.T, service *Service) {
	t.Helper()
	testwait.Eventually(t, "the later edit to wait for its turn", func() bool {
		return service.store.Pool.WritersInMemoryForTest() == 1
	})
}

func loadBeforeTheLock(t *testing.T, service *Service, loads *countedLoads, artifactID string) context.Context {
	t.Helper()
	before := loads.loads.Load()
	loaded, err := loadEdit(context.Background(), service, artifactID)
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
	for _, row := range []struct {
		name        string
		markdown    string
		want        string
		raised      bool
		conditional bool
		ops         func(t *testing.T, database *store.Store, artifactID string) []model.EditOp
	}{
		{name: "the original generation", markdown: preloadedText, want: "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"},
		{name: "a raised generation", markdown: preloadedText, want: "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n", raised: true},
		{
			name: "a conditional table delete", conditional: true,
			markdown: "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\nAlpha paragraph.\n",
			want:     "| Key | Value |\n| --- | --- |\n| retain | row |\n\nAlpha paragraph.\n",
			ops: func(t *testing.T, database *store.Store, artifactID string) []model.EditOp {
				table := persistedProofTree(t, database, artifactID).Children[0]
				return []model.EditOp{{Op: "delete_row", Block: table.ID(), Index: []byte("1")}}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, row.markdown)
			if row.raised {
				head := storedHead(t, database, artifactID)
				if err := service.persistence.PruneAfter(context.Background(), artifactID, persistence.Version(head), nil); err != nil {
					t.Fatalf("raise the history generation before the load: %v", err)
				}
			}
			ops := replaceOp("Bravo", "Baker")
			if row.ops != nil {
				ops = row.ops(t, database, artifactID)
			}
			var precondition *model.EditPrecondition
			if row.conditional {
				precondition = &model.EditPrecondition{Document: tokenOfStored(t, database, artifactID)}
			}
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, ops, precondition)
			if underLock != 0 {
				t.Errorf("the edit loaded the stored document %d times under the lock, want none: its prevalidation and fork share the preload", underLock)
			}
			requireEditStored(t, database, artifactID, outcome, row.want)
		})
	}
}

func TestAnEditStoresTheReferencesOfItsWholeTextFromTheNamesSearchedBefore(t *testing.T) {
	t.Parallel()
	for _, mode := range forkReadsModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			for number := 2; number <= 6; number++ {
				createIssueDocument(t, database, number, "# Cited")
			}
			service := newPreloadServiceOn(t, database, NewPgVersioned(database), nil)
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "Alpha cites DOC-2.\n\nBravo.\n\nCharlie cites `DOC-3`.\n\nDelta.\n\nFoxtrot cites DOC-7.\n\nEcho cites DOC-4 and [the spec](dispatch://DOC-5/spec).\n")
			mode.prepare(t, service, artifactID)
			load := func() context.Context {
				loaded, err := loadEdit(context.Background(), service, artifactID)
				if err != nil {
					t.Fatalf("the load before the lock: %v", err)
				}
				return loaded
			}
			write := func(loaded context.Context, find, with string) {
				if _, _, err := applyLoadedEdit(service, loaded, artifactID, replaceOp(find, with), nil, func() {}); err != nil {
					t.Fatalf("replace %q by %q: %v", find, with, err)
				}
				var version int
				if err := database.Pool.QueryRow(context.Background(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&version); err != nil {
					t.Fatal(err)
				}
				assertStoredExcerptsEqualCut(t, database, service, artifactID, version, 0)
			}
			write(load(), "Delta.", "Delta cites DOC-3.")

			for _, step := range []struct {
				name, find, with string
				between          func()
				unread           bool
			}{
				{name: "a name that goes", find: "Alpha cites DOC-2.", with: "Alpha."},
				{name: "a name that comes before others", find: "Alpha.", with: "Alpha cites DOC-4 and DOC-6."},
				{name: "a name in code that leaves it", find: "Charlie cites `DOC-3`.", with: "Charlie cites DOC-3."},
				{name: "behind another edit", find: "Bravo.", with: "Bravo cites DOC-2, DOC-3 and DOC-5.", between: func() { write(load(), "Echo cites", "Echo, after DOC-6, cites") }},
				{name: "behind a new issue that an unchanged block names", find: "Bravo cites", with: "Bravo names", between: func() { createIssueDocument(t, database, 7, "# Cited") }},
				{name: "the last block", find: "the spec", with: "what it says"},
				{name: "a stored text that is not known to read back", find: "Delta cites DOC-3.", with: "Delta cites DOC-2.", unread: mode.cold},
			} {
				if step.unread {
					if _, err := database.Pool.Exec(context.Background(), `delete from document_version_totals where artifact_id = $1`, artifactID); err != nil {
						t.Fatal(err)
					}
				}
				loaded := load()
				edit := preloadedEditOf(loaded, artifactID)
				if cold := edit.room == nil; cold != mode.cold {
					t.Fatalf("%s: the load read a closed document: %t, want %t", step.name, cold, mode.cold)
				}
				if unread := edit.names.Body() == ""; unread != step.unread {
					t.Fatalf("%s: the load left the text unsearched: %t, want %t", step.name, unread, step.unread)
				}
				if step.between != nil {
					step.between()
				}
				write(loaded, step.find, step.with)
			}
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
			outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Bravo", "Baker"), nil)
			if underLock != 0 {
				t.Errorf("the edit loaded the stored document %d times under the lock, want none: it can catch up or fork the page's room", underLock)
			}
			requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n\nPage paragraph.\n")
		})
	}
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
		_, err := editInTurn(context.Background(), service, artifactID, replaceOp(find, with))
		edits <- err
	}
	wg.Add(2)
	go edit("Alpha", "Able")
	testwait.Receive(t, "the first edit's load", loads.entered)
	go edit("Bravo", "Baker")
	awaitEditInMemory(t, service)
	if running, _ := loads.loading(); running != 1 {
		t.Fatalf("%d edits load the document at one time, want 1", running)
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
		closed   = "the head is the edit's own append, and a closed room's document is still held"
		late     = "a write lands after the edit's append"
		replaced = "a prune and a write reuse the edit's append's version"
	)
	for _, after := range []string{own, closed, late, replaced} {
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
			var closedRoom *crdt.Doc
			var closedLoad *roomLoad
			switch after {
			case closed:
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("open the document's room: %v", err)
				}
				closedRoom, closedLoad = service.srv.GetDoc(artifactID), service.currentLoad(artifactID)
				if closedRoom == nil || closedLoad == nil {
					t.Fatal("the opened room holds no document or left no load record, so nothing here is tested")
				}
				closeDocumentRoom(t, service, artifactID)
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
			if after == own || after == closed {
				if after == closed {
					if service.roomHeld(artifactID) || service.currentLoad(artifactID) != closedLoad {
						t.Fatal("a room of the document loaded, or the closed room's load record went, before the edit's check, so nothing here is tested")
					}
					runtime.KeepAlive(closedRoom)
				}
				if afterCommit != 0 {
					t.Errorf("the check after the commit loaded the stored document %d times, want none: %s, so the document the edit wrote is the stored one", afterCommit, after)
				}
				if !verdict || len(lost) != 0 {
					t.Fatalf("the edit's lost operations = %v (verdict %t), want none", lost, verdict)
				}
				if got, want := storedMarkdown(t, database, artifactID), "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"; got != want {
					t.Fatalf("the store holds %q, want %q", got, want)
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

func TestALoadBeforeLockFailureKeepsItsRefusalAndEndsTheTurn(t *testing.T) {
	t.Parallel()
	injected := errors.New("injected edit preload failure")
	for _, failure := range []struct {
		name string
		err  error
		want error
	}{
		{"unloadable", ErrDocumentUnloadable, ErrDocumentUnloadable},
		{"unavailable", injected, ErrServiceUnavailable},
		{"cancelled", context.Canceled, context.Canceled},
		{"deadline", context.DeadlineExceeded, context.DeadlineExceeded},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			loads.fail.Store(&failure.err)
			before := loads.loads.Load()
			if _, err := editInTurn(context.Background(), service, artifactID, replaceOp("Bravo", "Baker")); !errors.Is(err, failure.err) || !errors.Is(err, failure.want) {
				t.Fatalf("the edit whose load failed returned %v, want the original %v classified as %v", err, failure.err, failure.want)
			}
			if made := loads.loads.Load() - before; made != 1 {
				t.Fatalf("the edit whose load failed made %d loads, want one without a retry", made)
			}
			outcome, err := editInTurn(testwait.Context(t), service, artifactID, replaceOp("Charlie", "Chandler"))
			if err != nil {
				t.Fatalf("the edit after the failed load: %v", err)
			}
			requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBravo paragraph.\n\nChandler paragraph.\n")
		})
	}
}

type coldLoadFaultStore struct {
	VersionedStore
	room     string
	edit     func(LoadedDocument) (LoadedDocument, error)
	fold     func(StoredLoad) (StoredLoad, error)
	injected atomic.Bool
}

func (s *coldLoadFaultStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	loaded, err := s.VersionedStore.LoadForEdit(ctx, room, client)
	if err != nil || room != s.room || s.edit == nil || !s.injected.Load() {
		return loaded, err
	}
	return s.edit(loaded)
}

func (s *coldLoadFaultStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	loaded, err := s.VersionedStore.LoadRoom(ctx, room)
	if err != nil || room != s.room || s.fold == nil || !s.injected.Load() {
		return loaded, err
	}
	return s.fold(loaded)
}

func TestAFailedColdEditLoadLogsItsCause(t *testing.T) {
	t.Parallel()
	timeout := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}
	unfit := func(loaded LoadedDocument) (LoadedDocument, error) {
		loaded.Doc = nil
		return loaded, nil
	}
	const (
		roomFailed    = "dispatch: a document room failed"
		preloadFailed = "dispatch: the load before a document edit's lock failed"
	)
	for _, row := range []struct {
		name    string
		preload bool
		edit    func(LoadedDocument) (LoadedDocument, error)
		fold    func(StoredLoad) (StoredLoad, error)
		message string
		logged  string
		want    error
	}{
		{name: "the load before the lock", preload: true, message: preloadFailed, logged: "postgres sqlstate=" + pgerrcode.QueryCanceled, want: ErrServiceUnavailable,
			edit: func(LoadedDocument) (LoadedDocument, error) { return LoadedDocument{}, timeout }},
		{name: "the edit's load under the lock", message: roomFailed, logged: "postgres sqlstate=" + pgerrcode.QueryCanceled, want: ErrServiceUnavailable,
			edit: func(LoadedDocument) (LoadedDocument, error) { return LoadedDocument{}, timeout }},
		{name: "the fold under the lock", message: roomFailed, logged: "postgres sqlstate=" + pgerrcode.QueryCanceled, want: ErrServiceUnavailable,
			edit: unfit, fold: func(StoredLoad) (StoredLoad, error) { return StoredLoad{}, timeout }},
		{name: "a fold that does not decode", message: roomFailed, logged: "invalid_update", want: ErrDocumentUnloadable,
			edit: unfit, fold: func(loaded StoredLoad) (StoredLoad, error) { loaded.Update = []byte{0xff}; return loaded, nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			faults := &coldLoadFaultStore{VersionedStore: NewPgVersioned(database), room: artifactID, edit: row.edit, fold: row.fold}
			logs, logger := testLogger(slog.LevelWarn)
			service := newPreloadServiceOn(t, database, faults, logger)
			seedServiceText(t, service, artifactID, preloadedText)
			closeDocumentRoom(t, service, artifactID)
			before := logs.Len()
			faults.injected.Store(true)
			var err error
			if row.preload {
				_, err = loadEdit(context.Background(), service, artifactID)
			} else {
				_, _, err = applyLoadedEdit(service, context.Background(), artifactID, replaceOp("Bravo", "Baker"), nil, func() {})
			}
			faults.injected.Store(false)
			if !errors.Is(err, row.want) {
				t.Fatalf("the edit whose load failed answered %v, want %v", err, row.want)
			}
			awaitRecovered(t, service, artifactID)
			want := fmt.Sprintf("level=WARN msg=%q room=%s error=%s", row.message, artifactID, row.logged)
			if failures := loggedLines(logs.String()[before:], fmt.Sprintf("msg=%q", row.message)); !slices.Equal(failures, []string{want}) {
				t.Fatalf("the failed load logged\n%s\nwant, after its time, the one line\n%s", strings.Join(failures, "\n"), want)
			}
		})
	}
}

type catchUpFaultTx struct {
	pgx.Tx
	fault error
}

func (tx catchUpFaultTx) Unwrapped() pgx.Tx { return tx.Tx }

func (tx catchUpFaultTx) Query(ctx context.Context, statement string, args ...any) (pgx.Rows, error) {
	if statement == catchUpStatement {
		return nil, tx.fault
	}
	return tx.Tx.Query(ctx, statement, args...)
}

func TestAnEditWhoseCatchUpQueryFailsAnswersUnavailable(t *testing.T) {
	t.Parallel()
	timeout := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}
	for _, row := range []struct {
		name        string
		conditional bool
		ops         func(tree *pmdoc.Node) []model.EditOp
	}{
		{name: "a text edit", ops: func(*pmdoc.Node) []model.EditOp { return replaceOp("Alpha", "Able") }},
		{name: "a table row delete with a precondition", conditional: true, ops: func(tree *pmdoc.Node) []model.EditOp {
			return []model.EditOp{{Op: "delete_row", Block: tree.Children[0].ID(), Index: []byte("1")}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			logs, logger := testLogger(slog.LevelWarn)
			service := newPreloadServiceOn(t, database, NewPgVersioned(database), logger)
			seedServiceText(t, service, artifactID, "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\nAlpha paragraph.\n")
			closeDocumentRoom(t, service, artifactID)
			ops := row.ops(persistedProofTree(t, database, artifactID))
			var precondition *model.EditPrecondition
			if row.conditional {
				precondition = &model.EditPrecondition{Document: tokenOfStored(t, database, artifactID)}
			}
			loaded, err := loadEdit(context.Background(), service, artifactID)
			if err != nil {
				t.Fatalf("the load before the lock: %v", err)
			}
			tx, err := database.Pool.Begin(loaded)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			joined, ledger := service.Join(loaded, catchUpFaultTx{Tx: tx, fault: timeout})
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, ops, preloadedAgent, precondition); !errors.Is(err, ErrServiceUnavailable) || !errors.Is(err, timeout) {
				t.Fatalf("the edit whose catch-up query failed answered %v, want ErrServiceUnavailable (503 DOC_SERVICE_UNAVAILABLE) with the query's own error", err)
			}
			if failed := loggedLines(logs.String(), `msg="dispatch: a document room failed"`); len(failed) != 1 {
				t.Fatalf("the failed query failed the room %d times, want once:\n%s", len(failed), strings.Join(failed, "\n"))
			}
		})
	}
}

func TestALoadBeforeLockPanicKeepsThePanicAndEndsTheTurn(t *testing.T) {
	t.Parallel()
	_, database, _, artifactID := newPreloadService(t, preloadedText)
	service := newPreloadServiceOn(t, database, &panickingRoomLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}, nil)
	panicked := func() (recovered any) {
		defer func() { recovered = recover() }()
		_, err := editInTurn(context.Background(), service, artifactID, replaceOp("Alpha", "Able"))
		t.Errorf("the edit over a panicking store returned %v, want the store's panic", err)
		return nil
	}()
	if want := "the store's read of this room's history panicked"; panicked != want {
		t.Fatalf("the edit panicked with %v, want the store's own panic %q", panicked, want)
	}
	outcome, err := editInTurn(testwait.Context(t), service, artifactID, replaceOp("Bravo", "Baker"))
	if err != nil {
		t.Fatalf("the edit after the panic: %v", err)
	}
	requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n")
}

func TestAnEditWhoseCallerLeavesBehindALoadLoadsNothing(t *testing.T) {
	t.Parallel()
	service, database, loads, artifactID := newPreloadService(t, preloadedText)
	loads.gate, loads.entered = make(chan struct{}), make(chan struct{}, 2)
	open := sync.OnceFunc(func() { close(loads.gate) })
	testcleanup.Add(t, open)
	edit := func(ctx context.Context, find, with string) <-chan error {
		answered := make(chan error, 1)
		go func() {
			_, err := editInTurn(ctx, service, artifactID, replaceOp(find, with))
			answered <- err
		}()
		return answered
	}
	first := edit(testwait.Context(t), "Bravo", "Baker")
	testwait.Receive(t, "the first edit to load", loads.entered)
	waiting, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	before := loads.loads.Load()
	second := edit(waiting, "Alpha", "Able")
	awaitEditInMemory(t, service)
	leave()
	if err := testwait.Receive(t, "the edit whose caller left to end", second); !errors.Is(err, context.Canceled) {
		t.Fatalf("the edit whose caller left answered %v, want context.Canceled", err)
	}
	if made := loads.loads.Load() - before; made != 0 {
		t.Fatalf("the edit that waited loaded the document %d times, want none before its turn", made)
	}
	open()
	if err := testwait.Receive(t, "the first edit to finish", first); err != nil {
		t.Fatalf("the edit that loaded while the other one left: %v", err)
	}
	if got, want := storedMarkdown(t, database, artifactID), "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"; got != want {
		t.Fatalf("the store holds %q, want %q", got, want)
	}
}

func TestACatchUpPastTheEditItemLimitUsesTheColdFallback(t *testing.T) {
	t.Parallel()
	service, database, loads, artifactID := newPreloadService(t, preloadedText)
	persist := loads.VersionedStore.(*PgVersioned)
	base, err := persist.LoadForEdit(context.Background(), artifactID, crdt.NewClientID())
	if err != nil || base.Doc == nil {
		t.Fatalf("load the cap fixture: %v", err)
	}
	limit := base.Doc.StructCount()
	persist.maxPendingItems, service.maxPendingItems = limit, limit
	loaded := loadBeforeTheLock(t, service, loads, artifactID)
	writer := crdt.New()
	array := writer.GetArray("item-limit")
	writer.Transact(func(txn *crdt.Transaction) { array.Insert(txn, 0, []any{1}) })
	appendUpdates(t, persist, artifactID, crdt.EncodeStateAsUpdateV1(writer, nil))
	history := historyCountOf(t, service, artifactID)
	before, folded := loads.loads.Load(), loads.folds.Load()
	_, _, err = applyLoadedEdit(service, loaded, artifactID, replaceOp("Bravo", "Baker"), nil, func() {})
	if err != nil {
		t.Fatalf("the edit after the catch-up passed its %d-item limit returned %v, want the normal folded-history fallback to keep the edit", limit, err)
	}
	if tried, made := loads.loads.Load()-before, loads.folds.Load()-folded; tried != 0 || made != 1 {
		t.Fatalf("after the ineligible catch-up the edit tried its own load %d times and folded the history %d times, want none and once", tried, made)
	}
	if now := historyCountOf(t, service, artifactID); now.rows != history.rows+1 || now.head != history.head+1 {
		t.Fatalf("the fallback edit left the stored history %+v, want one append after %+v", now, history)
	}
	if got, want := storedMarkdown(t, database, artifactID), "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"; got != want {
		t.Fatalf("the fallback edit stored %q, want %q", got, want)
	}
}

func appendKeystrokes(t *testing.T, persist *PgVersioned, artifactID string, strokes int) {
	t.Helper()
	typist := crdt.New()
	run := typist.GetText("keystrokes")
	for range strokes {
		before := typist.StateVector()
		typist.Transact(func(txn *crdt.Transaction) { run.Insert(txn, run.Len(), "x", nil) })
		appendUpdates(t, persist, artifactID, crdt.EncodeStateAsUpdateV1(typist, before))
	}
}

func TestACopyJoinsDeletedTextOnlyWhereItStillHoldsTooManyItems(t *testing.T) {
	t.Parallel()
	const strokes = 32
	typed := crdt.New()
	text := typed.GetText("keystrokes")
	types := func() {
		for range strokes {
			typed.Transact(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "x", nil) })
		}
	}
	types()
	typed.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 0, strokes) })
	types()
	cloned, merged := typed.Clone(), typed.Clone()
	crdt.RunGC(merged)
	if all, apart, joined := typed.StructCount(), cloned.StructCount(), merged.StructCount(); all <= apart || apart <= joined {
		t.Fatalf("the document holds %d items, its clone %d and the merged clone %d, want fewer each time", all, apart, joined)
	}
	for _, row := range []struct {
		name        string
		limit, want int
	}{
		{"its clone fits", cloned.StructCount(), cloned.StructCount()},
		{"its clone holds one item too many", cloned.StructCount() - 1, merged.StructCount()},
	} {
		joined := joinedCopy(typed, func(copied *crdt.Doc) bool { return copied.StructCount() > row.limit })
		if got := joined.StructCount(); got != row.want {
			t.Errorf("where %s, the copy holds %d items, want %d", row.name, got, row.want)
		}
		if got, want := joined.GetText("keystrokes").ToString(), text.ToString(); got != want {
			t.Errorf("where %s, the copy reads %q, want %q", row.name, got, want)
		}
	}
}

func TestAnEditLoadsOnceWhereItsStoredLettersJoinWithinTheItemLimit(t *testing.T) {
	t.Parallel()
	const strokes = 32
	for _, row := range []struct {
		name         string
		lettersFirst bool
	}{
		{name: "the history holds the letters before the edit's load", lettersFirst: true},
		{name: "the history that replaces it brings them"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			persist := loads.VersionedStore.(*PgVersioned)
			base, err := persist.LoadForEdit(context.Background(), artifactID, crdt.NewClientID())
			if err != nil || base.Doc == nil {
				t.Fatalf("load the limit fixture: %v", err)
			}
			limit := base.Doc.StructCount() + strokes/2
			persist.maxPendingItems, service.maxPendingItems = limit, limit
			if row.lettersFirst {
				appendKeystrokes(t, persist, artifactID, strokes)
			}
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			if !row.lettersFirst {
				appendKeystrokes(t, persist, artifactID, strokes)
			}
			if _, err := database.Pool.Exec(context.Background(), `update doc_room_state set generation = generation + 1 where artifact_id = $1`, artifactID); err != nil {
				t.Fatalf("replace the history after the load: %v", err)
			}
			if folded := loads.folds.Load(); folded != 0 {
				t.Errorf("the step before the lock folded the history %d times after its load, want none: the letters join within the limit of %d items", folded, limit)
			}
			folded := loads.folds.Load()
			outcome, tried := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Bravo", "Baker"), nil)
			if again := loads.folds.Load() - folded; tried != 1 || again != 0 {
				t.Errorf("under the lock the edit loaded the replaced history %d times and then folded it %d times, want once and none", tried, again)
			}
			requireEditStored(t, database, artifactID, outcome, strings.Replace(preloadedText, "Bravo", "Baker", 1))
			if got, want := openByRead(t, service, artifactID).GetText("keystrokes").ToString(), strings.Repeat("x", strokes); got != want {
				t.Errorf("the document holds the typed letters %q after the edit, want %q", got, want)
			}
		})
	}
}

func TestAHistoryNoEditCanOwnIsFoldedBeforeTheLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		unfit func(t *testing.T, service *Service, persist *PgVersioned, artifactID string)
	}{
		{name: "a parked item", unfit: func(t *testing.T, _ *Service, persist *PgVersioned, artifactID string) {
			peer := crdt.New()
			array := peer.GetArray("gap")
			peer.Transact(func(txn *crdt.Transaction) { array.Insert(txn, 0, []any{1}) })
			missing := peer.StateVector()
			peer.Transact(func(txn *crdt.Transaction) { array.Insert(txn, 1, []any{2}) })
			appendUpdates(t, persist, artifactID, crdt.EncodeStateAsUpdateV1(peer, missing))
		}},
		{name: "past the item limit", unfit: func(t *testing.T, service *Service, persist *PgVersioned, artifactID string) {
			base, err := persist.LoadForEdit(context.Background(), artifactID, crdt.NewClientID())
			if err != nil || base.Doc == nil {
				t.Fatalf("load the limit fixture: %v", err)
			}
			limit := base.Doc.StructCount() - 1
			persist.maxPendingItems, service.maxPendingItems = limit, limit
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			persist := loads.VersionedStore.(*PgVersioned)
			row.unfit(t, service, persist, artifactID)
			if unfit, err := persist.LoadForEdit(context.Background(), artifactID, crdt.NewClientID()); err != nil || unfit.Doc != nil {
				t.Fatalf("the fixture's history loads as a document an edit can own (%v), so nothing here is tested", err)
			}
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			if folded := loads.folds.Load(); folded != 1 {
				t.Errorf("the step before the lock folded the history %d times, want once: its own load found no document an edit can own", folded)
			}
			if _, err := joinedApplyOps(service, artifactID, replaceOp("Alpha", "Able"), preloadedAgent, nil); err != nil {
				t.Fatalf("another edit after the fold: %v", err)
			}
			folded := loads.folds.Load()
			outcome, tried := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Bravo", "Baker"), nil)
			if again := loads.folds.Load() - folded; tried != 0 || again != 0 {
				t.Errorf("under the lock the edit tried its own load %d times and folded the history %d times, want neither: it has the document folded before the lock", tried, again)
			}
			requireEditStored(t, database, artifactID, outcome, "Able paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n")
		})
	}
}

func TestARefusedPageFlushCannotChangeAColdEditsPublishedLossVerdict(t *testing.T) {
	t.Parallel()
	for _, invalidated := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalidated-shadow=%t", invalidated), func(t *testing.T) {
			t.Parallel()
			refusedPageFlushLossVerdict(t, invalidated)
		})
	}
}

func refusedPageFlushLossVerdict(t *testing.T, invalidated bool) {
	service, database, loads, artifactID := newPreloadService(t, preloadedText)
	ctx, err := loadEdit(testwait.Context(t), service, artifactID)
	if err != nil {
		t.Fatalf("preload the cold edit: %v", err)
	}
	if invalidated {
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("open the page before storage advances: %v", err)
		}
		if service.srv.GetDoc(artifactID).StateVector().Clock(2) != 0 {
			t.Fatal("the fixture's GC client already has a clock in the page")
		}
		if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, []byte{1, 1, 2, 0, 0, 1, 0}); err != nil {
			t.Fatalf("store the GC prefix without applying it to the page: %v", err)
		}
		if !roomBehind(t, service, artifactID) {
			t.Fatal("the page is not behind the stored GC prefix")
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, replaceOp("Bravo", "Baker"), preloadedAgent, nil); err != nil {
		t.Fatalf("apply the cold edit: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, preloadedAgent); err != nil {
		t.Fatalf("snapshot the cold edit: %v", err)
	}
	write := joinedLiveWrite(joined, artifactID)
	if write == nil || !write.cold {
		t.Fatal("the fixture did not take the cold edit path")
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the page before the cold edit commits: %v", err)
	}
	live := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(live)
	if instance == nil {
		t.Fatal("the page opened no resident instance")
	}
	if write.generation != instance.cursor.historyGeneration() {
		t.Fatal("the cold edit and stale page hold different history generations")
	}
	if err := ledger.writes.Commit(ctx); err != nil {
		t.Fatalf("commit before pausing publication: %v", err)
	}
	shadow := write.shadow
	if shadow == nil || shadow.doc != write.fork {
		t.Fatal("the committed cold fork was not installed as the page's shadow")
	}
	written := write.fork
	var publication sync.WaitGroup
	resume, reached := make(chan struct{}), make(chan struct{})
	letPublish := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, func() {
		letPublish()
		publication.Wait()
	})
	service.beforePublish = func(*liveWrite) {
		close(reached)
		<-resume
	}
	publication.Add(1)
	go func() {
		defer publication.Done()
		ledger.publish()
	}()
	testwait.Receive(t, "the committed edit to pause before publication", reached)
	page := newDocumentCopy()
	defer page.Destroy()
	if err := decodeStoredState(page, crdt.EncodeStateAsUpdateV1(live, nil)); err != nil {
		t.Fatalf("copy the page's view: %v", err)
	}
	before := page.StateVector()
	page.Transact(func(txn *crdt.Transaction) { txn.GetXmlFragment(fragmentName).Delete(txn, 1, 1) })
	update := crdt.EncodeStateAsUpdateV1(page, before)
	var continuation []byte
	if invalidated {
		writer := crdt.New(crdt.WithClientID(2))
		defer writer.Destroy()
		writer.Transact(func(txn *crdt.Transaction) { txn.GetText("shadow-only").Insert(txn, 0, "ab", nil) })
		continuation = crdt.EncodeStateAsUpdateV1(writer, nil)
		if err := crdt.ApplyUpdateV1(page, continuation, nil); err != nil {
			t.Fatalf("the stale page refused the text continuation: %v", err)
		}
		probe := written.Clone(documentCopyOptions(maxUpdateItems)...)
		defer probe.Destroy()
		if err := crdt.ApplyUpdateV1(probe, continuation, nil); !errors.Is(err, crdt.ErrInvalidUpdate) || !strings.Contains(err.Error(), "item continues its client's GC struct") {
			t.Fatalf("the stored GC prefix refused the continuation with %v, want the pinned decoder's GC-continuation refusal", err)
		}
	}
	history := historyCountOf(t, service, artifactID)
	stored, deletes, err := currentHistoryHead(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	admission := &schemaAdmission{canWrite: func(context.Context, store.Queryer, string) (bool, error) { return false, nil }}
	class := service.queueUpdateClass(artifactID, update, documentUpdateClass{
		seq: 1, durable: true, contentChanged: true,
		cursor: &instance.cursor, instance: instance, admission: admission,
		observed: time.Now().Add(-roomAppendLinger),
	}, false)
	instance.listUnstored(class)
	var invalidClass *queuedClass
	if invalidated {
		invalidClass = service.queueUpdateClass(artifactID, continuation, documentUpdateClass{
			seq: 2, durable: true, contentChanged: true,
			cursor: &instance.cursor, instance: instance, admission: admission,
			observed: time.Now().Add(-roomAppendLinger),
		}, false)
		instance.listUnstored(invalidClass)
	}
	adapter := &servicePersistenceAdapter{service: service, store: service.persistence}
	if stored, err := adapter.StoreUpdateStored(testwait.Context(t), artifactID, update); stored || err != nil {
		t.Fatalf("the page's refused flush returned stored=%t, err=%v, want unstored with the refusal handled by closing its room", stored, err)
	}
	waitForNoLiveDocument(t, service, artifactID)
	if reason := instance.refusedAppendClose.Load(); reason != appendCloseAccess {
		t.Fatalf("the refused flush closed its room for %d, want project access refusal %d", reason, appendCloseAccess)
	}
	if !class.shadowed {
		t.Fatal("the refused flush did not measure its deletion on the cold edit's shadow")
	}
	if invalidated {
		if !invalidClass.shadowed {
			t.Fatal("the refused flush did not apply the continuation after measuring its deletion")
		}
		if stored, err := adapter.StoreUpdateStored(testwait.Context(t), artifactID, continuation); stored || err != nil {
			t.Fatalf("the refused batch's remaining update returned stored=%t, err=%v, want unstored with the refusal handled by closing its room", stored, err)
		}
	}
	shadow.mu.Lock()
	doc, released := shadow.doc, shadow.released
	removed, lossErr := write.loss.lost(written)
	shadow.mu.Unlock()
	if invalidated {
		if doc != nil || released {
			t.Fatal("the continuation did not invalidate the still-owned shadow")
		}
	} else if doc != written {
		t.Fatal("the refused deletion no longer shares the cold edit's fork")
	}
	if lossErr != nil || !slices.Equal(removed, []int{0}) {
		t.Fatalf("the refused flush left the shadow's lost operations %v (%v), want [0] so trusting it would report a false loss", removed, lossErr)
	}
	if now := historyCountOf(t, service, artifactID); now != history {
		t.Fatalf("the refused flush changed the history from %+v to %+v", history, now)
	}
	if now, nowDeletes, err := currentHistoryHead(context.Background(), database.Pool, artifactID); err != nil || now != stored || nowDeletes != deletes {
		t.Fatalf("the refused flush changed the stored head/generation/deletes from %+v/%d to %+v/%d (%v)", stored, deletes, now, nowDeletes, err)
	}
	loadedAt := loads.loads.Load()
	letPublish()
	testwait.Returns(t, "publication to finish after the refused flush", publication.Wait)
	if lost, known := ledger.LostOps(artifactID); !known || len(lost) != 0 {
		t.Fatalf("the cold edit published lost operations %v (known=%t), want none: the refused page deletion was never stored", lost, known)
	}
	if made := loads.loads.Load() - loadedAt; made != 1 {
		t.Fatalf("the shared-fork loss check loaded the store %d times, want once instead of trusting the shadow", made)
	}
	if now := historyCountOf(t, service, artifactID); now != history {
		t.Fatalf("publication changed the history from %+v to %+v after the page's refusal", history, now)
	}
	if text := storedMarkdown(t, database, artifactID); text != "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n" {
		t.Fatalf("the stored document after the refused flush is %q, want the cold edit intact", text)
	}
}

func TestAGuardedRowEditReadsItsDocumentOnlyBeforeTheLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		open bool
	}{{name: "no page has the document open"}, {name: "a page has the document open", open: true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\nkeep\n")
			if row.open {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("open the document: %v", err)
				}
			}
			ops := []model.EditOp{{Op: "delete_row", Block: persistedProofTree(t, database, artifactID).Children[0].ID(), Index: []byte("1")}}
			precondition := &model.EditPrecondition{Document: tokenOfStored(t, database, artifactID)}
			loaded, err := loadEdit(context.Background(), service, artifactID)
			if err != nil {
				t.Fatalf("prepare the edit before the lock: %v", err)
			}
			copied := loaded.Value(preloadedEditKey{}).(*preloadedEdit).read.tree.Node()
			if copied == nil {
				t.Fatal("the edit read no tree before the lock")
			}
			read, loadedBefore := readForkReads(service), loads.loads.Load()
			var outcome EditOutcome
			if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
				if _, err := service.joinLiveWrite(joined, ledgerFrom(joined), artifactID); err != nil {
					return err
				}
				checked, _, err := service.prevalidationTree(joined, artifactID)
				if err != nil {
					return err
				}
				if checked != copied {
					t.Error("the row is looked up in another tree than that of the copy made before the lock")
				}
				outcome, err = service.ApplyOps(joined, artifactID, ops, preloadedAgent, precondition)
				return err
			}); err != nil {
				t.Fatalf("delete the row: %v", err)
			}
			if got := readForkReads(service).minus(read).read; got != 0 {
				t.Errorf("the edit read a whole document %d times under the lock, want none", got)
			}
			if got := loads.loads.Load() - loadedBefore; got != 0 {
				t.Errorf("the edit loaded the document %d times under the lock, want none", got)
			}
			requireEditStored(t, database, artifactID, outcome, "| Key | Value |\n| --- | --- |\n| retain | row |\n\nkeep\n")
		})
	}
}

func TestAnEditCatchUpStreamsEachRowBeforeItReadsTheNext(t *testing.T) {
	t.Parallel()
	for _, guarded := range []bool{false, true} {
		t.Run(fmt.Sprintf("guarded=%t", guarded), func(t *testing.T) {
			t.Parallel()
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			edit := loaded.Value(preloadedEditKey{}).(*preloadedEdit)
			from := edit.loaded.Stamp.Version
			firstWriter, secondWriter := crdt.New(), crdt.New()
			firstWriter.Transact(func(txn *crdt.Transaction) { txn.GetText("stream-first").Insert(txn, 0, "one", nil) })
			secondWriter.Transact(func(txn *crdt.Transaction) { txn.GetText("stream-second").Insert(txn, 0, "two", nil) })
			appendUpdates(t, loads.VersionedStore.(*PgVersioned), artifactID, crdt.EncodeStateAsUpdateV1(firstWriter, nil), crdt.EncodeStateAsUpdateV1(secondWriter, nil))
			if guarded {
				if _, err := database.Pool.Exec(context.Background(), `insert into doc_guarded_ranges (artifact_id, version, client, clock, length) values ($1, $2, $3, 0, 1)`, artifactID, from+2, int64(secondWriter.ClientID())); err != nil {
					t.Fatalf("mark the second row guarded: %v", err)
				}
			}
			stream := &catchUpStreamQuery{Queryer: database.Pool, applied: func() bool {
				return edit.loaded.Doc.GetText("stream-first").ToString() == "one"
			}}
			stand := roomStand{through: from, generation: edit.loaded.Generation}
			bounds, kept, err := caughtUp(context.Background(), stream, artifactID, stand, edit.loaded.Doc)
			if err != nil {
				t.Fatalf("stream the catch-up: %v", err)
			}
			if !stream.rows.closed {
				t.Fatal("the catch-up left its rows open")
			}
			if !guarded && !stream.rows.checked {
				t.Fatal("the unguarded catch-up did not check row ordering")
			}
			if kept == guarded {
				t.Fatalf("guarded=%t catch-up kept=%t, want only an unguarded suffix retained", guarded, kept)
			}
			if bounds.high != from+2 {
				t.Fatalf("the catch-up read head %d, want %d", bounds.high, from+2)
			}
			if guarded && edit.loaded.Doc.GetText("stream-second").ToString() != "" {
				t.Fatal("the catch-up applied a guarded row before choosing the cold fallback")
			}
		})
	}
}

type catchUpStreamQuery struct {
	store.Queryer
	applied func() bool
	rows    *catchUpStreamRows
}

func (q *catchUpStreamQuery) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := q.Queryer.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	q.rows = &catchUpStreamRows{Rows: rows, applied: q.applied}
	return q.rows, nil
}

type catchUpStreamRows struct {
	pgx.Rows
	applied func() bool
	read    int
	checked bool
	closed  bool
	err     error
}

func (r *catchUpStreamRows) Next() bool {
	if r.read == 1 {
		r.checked = true
		if !r.applied() {
			r.err = errors.New("the catch-up read its second row before applying its first")
			return false
		}
	}
	if !r.Rows.Next() {
		return false
	}
	r.read++
	return true
}

func (r *catchUpStreamRows) Close() {
	r.closed = true
	r.Rows.Close()
}

func (r *catchUpStreamRows) Err() error {
	if r.err != nil {
		return r.err
	}
	return r.Rows.Err()
}

type pageChanges struct {
	rng  *rand.Rand
	peer *roomPeer
	undo *crdt.UndoManager
}

func (c *pageChanges) letters() (*crdt.YXmlText, int) {
	texts := slices.DeleteFunc(c.peer.texts(), func(text *crdt.YXmlText) bool {
		return text.Len() < 6 || strings.HasPrefix(text.ToString(), "Copies ")
	})
	text := texts[c.rng.IntN(len(texts))]
	return text, 1 + c.rng.IntN(text.Len()-4)
}

func (c *pageChanges) types() {
	text, at := c.letters()
	c.undo.StopCapturing()
	c.peer.send(func(txn *crdt.Transaction) { text.Insert(txn, at, "typed"[:1+c.rng.IntN(5)], nil) })
}

func (c *pageChanges) deletes() {
	text, at := c.letters()
	c.undo.StopCapturing()
	c.peer.send(func(txn *crdt.Transaction) { text.Delete(txn, at, 1+c.rng.IntN(3)) })
}

func (c *pageChanges) addsAndRemoves() {
	c.undo.StopCapturing()
	c.peer.send(typeParagraph(c.peer.doc, "passing"))
	c.peer.send(func(txn *crdt.Transaction) { c.peer.fragment.Delete(txn, 0, 1) })
}

func (c *pageChanges) undoes() {
	c.peer.pending = c.peer.doc.StateVector()
	c.undo.Undo()
	c.peer.flush()
}

func TestACopyBroughtUpToDateIsTheCopyMadeNow(t *testing.T) {
	t.Parallel()
	for seed := range uint64(8) {
		follows := seed < 4
		t.Run(fmt.Sprintf("seed=%d, the copy follows the document: %t", seed, follows), func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "# Copies 0\n\nalphaalphaalpha\n\nbravobravobravo\n\n- charliecharlie\n- deltadeltadelta\n\nechoechoechoecho\n")
			peer := newRoomPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, nil)
			page := &pageChanges{
				rng: rand.New(rand.NewPCG(seed, 7364)), peer: peer,
				undo: crdt.NewUndoManager(peer.doc, []crdt.SharedType{peer.fragment}),
			}
			defer page.undo.Destroy()
			agents := 0
			agentEdits := func() {
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
					{Op: "replace", Find: fmt.Sprintf("Copies %d", agents), With: fmt.Sprintf("Copies %d", agents+1)},
					{Op: "insert", After: "end", Markdown: "agentagentagent"},
				}, preloadedAgent, nil); err != nil {
					t.Fatalf("seed %d: another agent's edit: %v", seed, err)
				}
				agents++
				peer.sync()
			}
			page.types()
			page.deletes()
			differences := 0
			typesInTheDifference := func() (stop func()) {
				typing := false
				types := func() {
					if !typing {
						typing = true
						page.types()
						typing = false
					}
				}
				before := func(string) { types() }
				after := func(string, int) {
					differences++
					types()
					service.commitHooks.beforeReadPointDrain.Store(nil)
				}
				service.commitHooks.beforeReadPointDrain.Store(&before)
				service.commitHooks.afterDifferenceTaken.Store(&after)
				return func() {
					service.commitHooks.beforeReadPointDrain.Store(nil)
					service.commitHooks.afterDifferenceTaken.Store(nil)
				}
			}
			for round := range 16 {
				at := fmt.Sprintf("seed %d, round %d", seed, round)
				waitForLandedAppends(t, service, artifactID)
				loaded, err := loadEdit(testwait.Context(t), service, artifactID)
				if err != nil {
					t.Fatalf("%s: the copy before the lock: %v", at, err)
				}
				edit := loaded.Value(preloadedEditKey{}).(*preloadedEdit)
				copied := edit.loaded.Doc
				if !follows {
					edit.unfollow()
				}
				switch round {
				case 0:
				case 1:
					page.deletes()
				case 2:
					page.addsAndRemoves()
				default:
					for range 1 + page.rng.IntN(5) {
						[]func(){page.types, page.types, page.deletes, page.undoes, agentEdits}[page.rng.IntN(5)]()
					}
				}
				waitForLandedAppends(t, service, artifactID)
				typed := !follows && round > 2 && round%2 == 0
				if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
					stop := func() {}
					if typed {
						stop = typesInTheDifference()
					}
					op, err := service.openLiveOperation(joined, artifactID)
					stop()
					if err != nil {
						return err
					}
					defer op.abandon()
					if op.fork != copied {
						t.Fatalf("%s: the edit did not take the copy that it made before its lock", at)
					}
					if credited := op.write.state.creditSeq.Load(); !typed && op.write.forkSeq != credited {
						t.Errorf("%s: the edit counts the authors of its text through change %d, want %d", at, op.write.forkSeq, credited)
					}
					fresh, _, _, err := service.forkPoint(artifactID, peer.room(), crdt.NewClientID(), nil)
					if err != nil {
						return err
					}
					if problem := copyDifference(op.fork, fresh); problem != "" {
						t.Errorf("%s: %s", at, problem)
					}
					if want, err := treeOf(fresh); err != nil {
						t.Errorf("%s: read a new copy: %v", at, err)
					} else if kept := op.write.prepared.tree.Node(); !kept.EqualWithBlockIDs(want) {
						t.Errorf("%s: the tree that the edit kept from before its lock differs from that of a new copy", at)
					}
					return nil
				}); err != nil {
					t.Fatalf("%s: take the lock: %v", at, err)
				}
			}
			if agents == 0 || !follows && differences == 0 {
				t.Fatalf("seed %d made %d edits of another agent, and a page typed beside %d differences", seed, agents, differences)
			}
		})
	}
}

func TestAnEditBesideATypingPageKeepsItsCopyAndReadsOnlyTheTypedBlock(t *testing.T) {
	t.Parallel()
	everyLook := func(hooks *commitHooks) *atomic.Pointer[func(string)] { return &hooks.beforeReadPointDrain }
	for _, row := range []struct {
		name                       string
		whileCopying, whileLocking func(*commitHooks) *atomic.Pointer[func(string)]
		between                    func(peer *roomPeer, letter func())
		readsAgain                 []int
	}{
		{name: "a letter that the copy holds and one after it", readsAgain: []int{0}, between: func(_ *roomPeer, letter func()) { letter() },
			whileCopying: func(hooks *commitHooks) *atomic.Pointer[func(string)] { return &hooks.afterOpenCopyFollows }},
		{name: "letters between the copy and the lock", readsAgain: []int{0}, between: func(_ *roomPeer, letter func()) { letter(); letter() }},
		{name: "a letter at each look under the lock", readsAgain: []int{0}, between: func(_ *roomPeer, letter func()) { letter() }, whileLocking: everyLook},
		{name: "more than a copy follows", readsAgain: []int{0, 2}, between: func(peer *roomPeer, letter func()) {
			for range 2 {
				pasted, text := strings.Repeat("pasted ", maxFollowedBytes/10), peer.text("Charlie")
				peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 7, pasted, nil) })
				peer.send(func(txn *crdt.Transaction) { text.Delete(txn, 7, len(pasted)) })
			}
			letter()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newResidentReadService(t, preloadedText)
			peer := newRoomPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, nil)
			letters, typing := 0, false
			letter := func() {
				letters++
				text := peer.text("Alpha")
				peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 5, "!", nil) })
			}
			types := func(at func(*commitHooks) *atomic.Pointer[func(string)]) (stop func()) {
				if at == nil {
					return func() {}
				}
				hook := func(string) {
					if !typing && letters < 6 {
						typing = true
						letter()
						typing = false
					}
				}
				at(&service.commitHooks).Store(&hook)
				return func() { at(&service.commitHooks).Store(nil) }
			}

			stop := types(row.whileCopying)
			loaded, err := loadEdit(testwait.Context(t), service, artifactID)
			stop()
			if err != nil {
				t.Fatalf("copy the document before the lock: %v", err)
			}
			edit := loaded.Value(preloadedEditKey{}).(*preloadedEdit)
			copied, tree := edit.loaded.Doc, edit.read.tree.Node()
			if row.between != nil {
				row.between(peer, letter)
			}
			waitForLandedAppends(t, service, artifactID)
			if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
				stop := types(row.whileLocking)
				op, err := service.openLiveOperation(joined, artifactID)
				stop()
				if err != nil {
					return err
				}
				if op.fork != copied {
					t.Error("the edit did not take the copy that it made before its lock")
				}
				prepared := op.write.prepared.tree.Node()
				if got, err := treeOf(op.fork); err != nil || !prepared.EqualWithBlockIDs(got) {
					t.Errorf("the tree that the edit kept from before its lock is not that of its copy (%v)", err)
				}
				if prepared != nil {
					for index, block := range prepared.Children {
						if again := block != tree.Children[index]; again != slices.Contains(row.readsAgain, index) {
							t.Errorf("block %d of the copy was read again under the lock: %t", index, again)
						}
					}
				}
				before := readForkReads(service)
				if _, err := service.ApplyOps(joined, artifactID, replaceOp("Bravo", "Baker"), preloadedAgent, nil); err != nil {
					return err
				}
				if got := readForkReads(service).minus(before).read; got != 0 {
					t.Errorf("the edit read the whole document %d times under the lock, want none", got)
				}
				return nil
			}); err != nil {
				t.Fatalf("edit the document: %v", err)
			}
			if letters == 0 {
				t.Fatal("the page typed nothing")
			}
			waitForLandedAppends(t, service, artifactID)
			want := "Alpha" + strings.Repeat("!", letters) + " paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"
			stored, err := service.storedTree(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the stored document: %v", err)
			}
			if got, err := documentMarkdown(stored); err != nil || got != want {
				t.Errorf("the store holds %q (%v), want %q", got, err, want)
			}
			if got := followersOf(service, peer.room()); got != 0 {
				t.Errorf("%d copies still follow the document after the edit, want none", got)
			}
		})
	}
}

func TestAGuardedRowEditKeepsItsCopyWhereAPageTypesDuringItsCheck(t *testing.T) {
	t.Parallel()
	service, artifactID := newResidentReadService(t, "Alpha paragraph.\n\n| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n")
	peer := newRoomPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, nil)
	loaded, err := loadEdit(testwait.Context(t), service, artifactID)
	if err != nil {
		t.Fatalf("copy the document before the lock: %v", err)
	}
	table := loaded.Value(preloadedEditKey{}).(*preloadedEdit).read.tree.Node().Children[1]
	token, err := nodeToken(table)
	if err != nil {
		t.Fatal(err)
	}
	guard := &model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: table.ID(), Token: token}}}
	typed, copies := false, 0
	service.afterForkRead = onFirst(artifactID, func() {
		typed = true
		text := peer.text("Alpha")
		peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 5, "!", nil) })
	})
	if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
		service.OnForkPointPositionForTest(func(string) { copies++ })
		defer service.OnForkPointPositionForTest(nil)
		_, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "delete_row", Block: table.ID(), Index: []byte("1")}}, preloadedAgent, guard)
		return err
	}); err != nil {
		t.Fatalf("delete the row: %v", err)
	}
	if !typed || copies != 0 {
		t.Errorf("the page typed during the check: %t; the edit copied the open document %d times under the lock, want none", typed, copies)
	}
	waitForLandedAppends(t, service, artifactID)
	waitForPersistedProofText(t, service.store, artifactID, "Alpha! paragraph.\n\n| Key | Value |\n| --- | --- |\n| retain | row |\n")
}

func followersOf(service *Service, live *crdt.Doc) int {
	rendering := service.renderingOf(live)
	rendering.deliver.Lock()
	defer rendering.deliver.Unlock()
	return len(rendering.followers)
}

func TestACopyStopsFollowingWhenItsRequestEnds(t *testing.T) {
	t.Parallel()
	service, artifactID := newResidentReadService(t, preloadedText)
	peer := newRoomPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, nil)
	request, end := context.WithCancel(testwait.Context(t))
	defer end()
	if _, err := loadEdit(request, service, artifactID); err != nil {
		t.Fatalf("copy the document before the lock: %v", err)
	}
	if got := followersOf(service, peer.room()); got != 1 {
		t.Fatalf("%d copies follow the document, want the one of the edit", got)
	}
	end()
	testwait.Eventually(t, "the copy to stop following the document", func() bool { return followersOf(service, peer.room()) == 0 })
}

func copyDifference(kept, fresh *crdt.Doc) string {
	if got, want := kept.StateVector(), fresh.StateVector(); !maps.Equal(got, want) {
		return fmt.Sprintf("the copy brought up to date stands at %v, a new copy at %v", got, want)
	}
	if got, want := crdt.DeleteSetFromDoc(kept), crdt.DeleteSetFromDoc(fresh); !sameDeletes(want, got) {
		return "the copy brought up to date holds other deletions than a new copy: " + deleteDifference(got, want)
	}
	if got, want := kept.PendingStats(), fresh.PendingStats(); got.Items != want.Items || got.DeleteRanges != want.DeleteRanges {
		return fmt.Sprintf("the copy brought up to date parks %+v, a new copy %+v", got, want)
	}
	got, err := treeOf(kept)
	if err != nil {
		return fmt.Sprintf("read the copy brought up to date: %v", err)
	}
	want, err := treeOf(fresh)
	if err != nil {
		return fmt.Sprintf("read a new copy: %v", err)
	}
	if !got.EqualWithBlockIDs(want) {
		return "the copy brought up to date reads as another tree than a new copy"
	}
	if got, want := allTextRuns(kept), allTextRuns(fresh); !slices.Equal(got, want) {
		return fmt.Sprintf("the copy brought up to date holds the text %q, a new copy %q", got, want)
	}
	return ""
}

type timedRoomLoad struct {
	VersionedStore
	loading func()
}

func (s timedRoomLoad) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	s.loading()
	return s.VersionedStore.LoadRoom(ctx, room)
}

type finishedCopyClock struct {
	clock.Clock
	write *liveWrite
}

func (c finishedCopyClock) Now() time.Time {
	if c.write.fork == nil {
		return c.Clock.Now()
	}
	return c.Clock.Now().Add(30 * time.Millisecond)
}

func writeThatStoredTyping(artifactID string) *liveWrite {
	typed := crdt.New()
	text := typed.GetText("typed")
	typed.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "by a page", nil) })
	flushed := &RoomFlush{classes: []*queuedClass{{documentUpdateClass: documentUpdateClass{update: crdt.EncodeStateAsUpdateV1(typed, nil)}}}}
	return &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID(), cold: true, flushed: flushed}
}

func TestAnEditWhoseDocumentClosedLoadsItWithThePagesTextThatItStored(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, preloadedText)
	service := newPreloadServiceOn(t, database, NewPgVersioned(database), nil)
	seedServiceText(t, service, artifactID, preloadedText)
	edit, err := service.coldDocument(t.Context(), writeThatStoredTyping(artifactID), nil)
	if err != nil {
		t.Fatalf("load the closed document: %v", err)
	}
	if text := edit.loaded.Doc.GetText("typed").ToString(); text != "by a page" {
		t.Errorf("the loaded document holds %q of the page's text that the edit's transaction stored, want all of it", text)
	}
}

func TestAnEditsRequestLineCountsTheLoadOfACopyItMakesAgain(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	artifactID := createDocument(t, database, preloadedText)
	service := newPreloadServiceOn(t, database, timedRoomLoad{
		VersionedStore: NewPgVersioned(database), loading: func() { fake.Advance(200 * time.Millisecond) },
	}, nil)
	seedServiceText(t, service, artifactID, preloadedText)
	for _, again := range []struct {
		name string
		fork func(context.Context, *liveWrite) (*crdt.Doc, error)
	}{
		{"after the edit gave its copy up", func(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
			return service.rebuildFork(ctx, write)
		}},
		{"after the document closed", service.forkFromTransaction},
	} {
		t.Run(again.name, func(t *testing.T) {
			write := writeThatStoredTyping(artifactID)
			line := editRequestLine(t, finishedCopyClock{Clock: fake, write: write}, func(ctx context.Context) error {
				fork, err := again.fork(ctx, write)
				if err == nil && fork.GetText("typed").ToString() != "by a page" {
					t.Error("the copy made again lacks the page's text that the edit's transaction stored")
				}
				return err
			})
			if !slices.Contains(strings.Fields(line), "edit_load_ms=230") {
				t.Errorf("the request line of an edit whose second copy took 200 ms to load and 30 ms to complete has no edit_load_ms=230:\n%s", line)
			}
		})
	}
}

type crashingLoads struct {
	VersionedStore
	crash func()
}

func (s crashingLoads) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	s.crash()
	return s.VersionedStore.LoadForEdit(ctx, room, client)
}

func (s crashingLoads) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	s.crash()
	return s.VersionedStore.LoadDocument(ctx, room)
}

type catchUpTx struct {
	pgx.Tx
	beforeRead func()
}

func (tx *catchUpTx) Unwrapped() pgx.Tx { return tx.Tx }

func (tx *catchUpTx) Query(ctx context.Context, statement string, args ...any) (pgx.Rows, error) {
	if statement == catchUpStatement {
		tx.beforeRead()
	}
	return tx.Tx.Query(ctx, statement, args...)
}

func TestAnEditKeepsItsCopyWhereTheOpenDocumentCatchesUpUnderTheLock(t *testing.T) {
	t.Parallel()
	service, database, loads, artifactID := newPreloadService(t, preloadedText)
	elsewhere := newPreloadServiceOn(t, database, NewPgVersioned(database), nil)
	line := editRequestLine(t, clocktest.New(time.Now()), func(ctx context.Context) error {
		loaded := loadBeforeLock(ctx, t, service, artifactID)
		openWithNoPage(t, service, artifactID)
		if _, err := joinedApplyOps(elsewhere, artifactID, replaceOp("Bravo", "Baker"), preloadedAgent, nil); err != nil {
			return err
		}
		before := loads.loads.Load()
		tx, err := database.Pool.Begin(loaded)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		joined, ledger := service.Join(loaded, &catchUpTx{Tx: tx, beforeRead: func() {
			if !roomBehind(t, service, artifactID) {
				t.Error("the open document holds the other server's write before the edit reads it, so nothing here is tested")
			}
			service.catchUps.catchUp(context.Background(), artifactID)
			if roomBehind(t, service, artifactID) {
				t.Error("the open document lacks the other server's write after its catch-up, so nothing here is tested")
			}
		}})
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, artifactID, replaceOp("Alpha", "Able"), preloadedAgent, nil); err != nil {
			return err
		}
		if underLock := loads.loads.Load() - before; underLock != 0 {
			t.Errorf("the edit loaded its document %d times under the lock, want none", underLock)
		}
		return ledger.Commit(loaded)
	})
	if strings.Contains(line, "edit_again_under_lock=") {
		t.Errorf("the edit made its copy again under the lock, want its own copy used:\n%s", line)
	}
	const want = "Able paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"
	if stored := storedMarkdown(t, database, artifactID); stored != want {
		t.Errorf("the store holds %q, want %q", stored, want)
	}
	testwait.Until(t, "the open document to hold both writes", func() (string, bool) {
		open := liveMarkdownOf(t, service, artifactID)
		return open, open == want
	})
}

func TestAnEditsRequestLineCountsALoadThatPanics(t *testing.T) {
	t.Parallel()
	const crashed = "the load of the document panicked"
	fake := clocktest.New(time.Now())
	crash := func() {
		fake.Advance(200 * time.Millisecond)
		panic(crashed)
	}
	service, database, _, artifactID := newPreloadService(t, preloadedText)
	crashing := newPreloadServiceOn(t, database, crashingLoads{VersionedStore: NewPgVersioned(database), crash: crash}, nil)
	for _, row := range []struct {
		name string
		load func(context.Context) error
	}{
		{"before the lock", func(ctx context.Context) error {
			_, load := crashing.LoadBeforeLock(ctx, artifactID, store.ArtifactOwner(artifactID))
			return load.Load(ctx)
		}},
		{"of the updates stored since that load", func(ctx context.Context) error {
			loaded, load := service.LoadBeforeLock(ctx, artifactID, store.ArtifactOwner(artifactID))
			if err := load.Load(ctx); err != nil {
				return err
			}
			tx, err := database.Pool.Begin(loaded)
			if err != nil {
				return err
			}
			defer tx.Rollback(context.Background())
			joined, ledger := service.Join(loaded, &catchUpTx{Tx: tx, beforeRead: crash})
			defer ledger.Discard()
			if _, err := service.joinLiveWrite(joined, ledger, artifactID); err != nil {
				return err
			}
			_, _, err = service.prevalidationTree(joined, artifactID)
			return err
		}},
		{"of the stored document", func(ctx context.Context) error {
			_, err := crashing.storedTree(ctx, artifactID)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			line := editRequestLine(t, fake, func(ctx context.Context) (err error) {
				defer func() {
					if recovered := recover(); recovered != crashed {
						t.Errorf("the load ended with the error %v and the panic %v, want the panic %q", err, recovered, crashed)
					}
				}()
				return row.load(ctx)
			})
			if !slices.Contains(strings.Fields(line), "edit_load_ms=200") {
				t.Errorf("the request line of an edit whose load panicked after 200 ms has no edit_load_ms=200:\n%s", line)
			}
		})
	}
}

func TestAnEditAsksTheOpenDocumentWhetherItsTextStands(t *testing.T) {
	t.Parallel()
	const document = "Alpha paragraph.\n\nBravo paragraph.\n\n> Echo paragraph.\n>\n> Foxtrot paragraph.\n\n| Left | Right |\n| --- | --- |\n| Charlie | Delta |\n"
	replace := func(text string) model.EditOp {
		return model.EditOp{Op: "replace", Find: text, With: text + " edited"}
	}
	types := func(text string) func(*pmdoc.Node) {
		return func(tree *pmdoc.Node) {
			path := pathToText(tree, text)
			block := path[len(path)-1]
			block.Children = []*pmdoc.Node{{Type: "text", Text: text + "!"}}
		}
	}
	deletes := func(text string, above int) func(*pmdoc.Node) {
		return func(tree *pmdoc.Node) {
			path := pathToText(tree, text)
			at := len(path) - 1 - above
			parent, gone := path[at-1], path[at]
			parent.Children = slices.DeleteFunc(slices.Clone(parent.Children), func(child *pmdoc.Node) bool { return child == gone })
		}
	}
	for _, row := range []struct {
		name      string
		op        model.EditOp
		page      func(*pmdoc.Node)
		renames   string
		readWhole int
		lost      bool
	}{
		{name: "the page types in another paragraph", op: replace("Alpha paragraph"), page: types("Bravo paragraph.")},
		{name: "the page types in the edited paragraph", op: replace("Alpha paragraph"), page: types("Alpha paragraph.")},
		{name: "the page types in another cell", op: replace("Charlie"), page: types("Delta")},
		{name: "the page deletes another paragraph", op: replace("Alpha paragraph"), page: deletes("Bravo paragraph.", 0)},
		{name: "the page renames another paragraph", op: replace("Bravo paragraph"), renames: "Alpha paragraph."},
		{name: "the page types beside a new paragraph", op: model.EditOp{Op: "insert", After: "start", Markdown: "New paragraph."}, page: types("Alpha paragraph.")},
		{name: "the page deletes the edited paragraph", op: replace("Alpha paragraph"), page: deletes("Alpha paragraph.", 0), readWhole: 1, lost: true},
		{name: "the page deletes the edited paragraph in a quote", op: replace("Echo paragraph"), page: deletes("Echo paragraph.", 0), readWhole: 1, lost: true},
		{name: "the page deletes the quote around the edited paragraph", op: replace("Echo paragraph"), page: deletes("Echo paragraph.", 1), readWhole: 1, lost: true},
		{name: "the page renames the edited paragraph", op: replace("Alpha paragraph"), renames: "Alpha paragraph.", readWhole: 1, lost: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := lostEditServiceWith(t, document)
			edit := startEditInFlight(t, service, artifactID, row.op)
			before := service.srv.GetDoc(artifactID).StateVector()
			if row.page != nil {
				edit.browserWrites(t, func(tree *pmdoc.Node) *pmdoc.Node {
					after := tree.Clone()
					row.page(after)
					return after
				})
			}
			if row.renames != "" {
				live := service.srv.GetDoc(artifactID)
				fragment := live.GetXmlFragment(fragmentName)
				live.Transact(func(txn *crdt.Transaction) {
					tree, err := pmdoc.ReadInTransaction(txn, fragment)
					if err != nil {
						t.Errorf("read the page's document: %v", err)
						return
					}
					index := slices.Index(tree.Children, pathToText(tree, row.renames)[1])
					fragment.Children()[index].(*crdt.YXmlElement).SetAttribute(txn, pmdoc.BlockIDAttr, "renamed")
				})
			}

			write := joinedLiveWrite(edit.ctx, artifactID)
			written := crdt.EncodeStateAsUpdateV1(write.fork, nil)
			neverAsked := write.fork.Clone(forkOptions(write.fork.ClientID())...)
			update := crdt.EncodeStateAsUpdateV1(service.srv.GetDoc(artifactID), before)
			for _, look := range []struct {
				what    string
				updates [][]byte
				stands  bool
			}{
				{"the same change by another process's page", [][]byte{update}, row.readWhole == 0},
				{"that change and one that does not decode", [][]byte{update, {0xff}}, false},
			} {
				if stands := write.loss.standsAfter(look.updates, write.fork); stands != look.stands {
					t.Errorf("the edit's text stands after %s: %t, want %t", look.what, stands, look.stands)
				}
				if !bytes.Equal(crdt.EncodeStateAsUpdateV1(write.fork, nil), written) || parks(write.fork) {
					t.Errorf("the look at %s changed the edit's copy", look.what)
				}
			}
			asked := write.fork.Clone(forkOptions(write.fork.ClientID())...)
			for _, doc := range []*crdt.Doc{asked, neverAsked} {
				if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
					t.Fatalf("bring the page's change into a copy: %v", err)
				}
			}
			if problem := copyDifference(asked, neverAsked); problem != "" {
				t.Errorf("the page's change in a copy that was asked about it before and in one that was not: %s", problem)
			}

			reads := 0
			hook := func(string) { reads++ }
			service.commitHooks.beforeReadPointDrain.Store(&hook)
			_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
			service.commitHooks.beforeReadPointDrain.Store(nil)

			var lost *ErrEditLost
			if errors.As(err, &lost) != row.lost || err != nil && !row.lost {
				t.Errorf("the version after the page's change answers %v, want the edit lost: %t", err, row.lost)
			}
			if reads != row.readWhole {
				t.Errorf("the lost-write check read the whole open document %d times, want %d", reads, row.readWhole)
			}
		})
	}
}

func pathToText(tree *pmdoc.Node, text string) []*pmdoc.Node {
	if blockOwnText(tree) == text {
		return []*pmdoc.Node{tree}
	}
	for _, child := range tree.Children {
		if path := pathToText(child, text); path != nil {
			return append([]*pmdoc.Node{tree}, path...)
		}
	}
	return nil
}

func TestTextDoesNotStandBesideAWaitingChange(t *testing.T) {
	t.Parallel()
	changed := func(doc *crdt.Doc, change func(txn *crdt.Transaction, fragment *crdt.YXmlFragment)) []byte {
		before := doc.StateVector()
		fragment := doc.GetXmlFragment(fragmentName)
		doc.Transact(func(txn *crdt.Transaction) { change(txn, fragment) })
		return crdt.EncodeStateAsUpdateV1(doc, before)
	}
	tree, err := pmdoc.Parse("Alpha paragraph.\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	tree.Children[0].SetID("alpha")
	state, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the document: %v", err)
	}
	stored := copyOf(t, state)
	more := tree.Clone()
	more.Children = append(more.Children, tree.Children[0].Clone())
	more.Children[1].SetID("bravo")
	changed(stored, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
		if err := pmdoc.Update(txn, fragment, more); err != nil {
			t.Errorf("store a second paragraph: %v", err)
		}
	})

	fork := stored.Clone(forkOptions(crdt.NewClientID())...)
	changed(fork, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
		fragment.Children()[1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText).Insert(txn, 5, " edited", nil)
	})
	inserted, err := pmdoc.AuthoredTextRuns(fork.GetXmlFragment(fragmentName), fork.ClientID(), 0, nil)
	if err != nil {
		t.Fatalf("read the written text: %v", err)
	}
	check := newLossCheck(fork.ClientID(), 0, []map[string]struct{}{{"bravo": {}}}, inserted)

	page := stored.Clone(forkOptions(crdt.NewClientID())...)
	types := func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
		text := fragment.Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
		text.Insert(txn, text.Len(), "!", nil)
	}
	first, second := changed(page, types), changed(page, types)
	if !check.standsAfter([][]byte{first, second}, fork) {
		t.Error("the text of a paragraph does not stand after another process's letters in another paragraph")
	}
	if check.standsAfter([][]byte{second}, fork) {
		t.Error("the text stands although a letter of another process waits for the letter before it")
	}
	if parks(fork) {
		t.Error("the letter of another process still waits in the edit's copy after the look")
	}
	deletion := changed(page, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) { fragment.Delete(txn, 1, 1) })
	behind := copyOf(t, state)
	if !check.standsIn(behind, behind.GetXmlFragment(fragmentName), fork) {
		t.Error("the text of a paragraph that the open document has not seen does not stand")
	}
	if err := crdt.ApplyUpdateV1(behind, deletion, nil); err != nil {
		t.Fatalf("apply the page's deletion: %v", err)
	}
	if check.standsIn(behind, behind.GetXmlFragment(fragmentName), fork) {
		t.Error("the text stands although the deletion of its paragraph waits in the open document")
	}
}
