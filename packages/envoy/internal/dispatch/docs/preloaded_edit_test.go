//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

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

func loadBeforeTheLock(t *testing.T, service *Service, loads *countedLoads, artifactID string) context.Context {
	t.Helper()
	before := loads.loads.Load()
	loaded, release, err := service.LoadBeforeLock(context.Background(), artifactID, false)
	if err != nil {
		t.Fatalf("the load before the lock: %v", err)
	}
	testcleanup.Add(t, release)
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
			before := loads.loads.Load()
			loaded, release, err := service.LoadBeforeLock(context.Background(), artifactID, row.conditional)
			if err != nil {
				t.Fatalf("the load before the lock: %v", err)
			}
			defer release()
			if made := loads.loads.Load() - before; made != 1 {
				t.Fatalf("the load before the lock loaded the stored document %d times, want once", made)
			}
			outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, ops, precondition)
			if underLock != 0 {
				t.Errorf("the edit loaded the stored document %d times under the lock, want none: its prevalidation and fork share the preload", underLock)
			}
			requireEditStored(t, database, artifactID, outcome, row.want)
		})
	}
}

// sentStatements holds each statement that asks which issues exist or that writes references, with its targets.
type sentStatements struct {
	mu             sync.Mutex
	asked, written [][]string
}

func (s *sentStatements) sent(statement string, args []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.Contains(statement, "from issues where key = any($1)") {
		s.asked = append(s.asked, args[0].([]string))
	}
	if strings.Contains(statement, "insert into refs (from_kind") {
		if targets, several := args[3].([]string); several {
			s.written = append(s.written, targets)
		}
	}
}

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.sent(data.SQL, data.Args)
	return ctx
}

func (*sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		s.sent(queued.SQL, queued.Arguments)
	}
	return ctx
}

func (*sentStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sentStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAnEditAsksAndWritesUnderTheLockOnlyWhatItsDocumentDidNotCite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	for number := 2; number <= 4; number++ {
		createIssueDocument(t, database, number, "# Cited")
	}
	statements := &sentStatements{}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements })
	service := newPreloadServiceOn(t, traced, NewPgVersioned(traced), nil)
	seedServiceText(t, service, artifactID, "Alpha cites DOC-2, DOC-3 and dispatch://DOC-9.\n\nBravo paragraph.\n")
	cites := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(context.Background(), `
			select to_id from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' order by to_id
		`, artifactID)
		if err != nil {
			t.Fatalf("read the issues that the document cites: %v", err)
		}
		cited, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the issues that the document cites: %v", err)
		}
		return cited
	}
	edit := func(find, with string) {
		t.Helper()
		loaded, release, err := service.LoadBeforeLock(context.Background(), artifactID, false)
		if err != nil {
			t.Fatalf("the load before the lock: %v", err)
		}
		defer release()
		statements.mu.Lock()
		statements.asked, statements.written = nil, nil
		statements.mu.Unlock()
		if _, _, err := applyLoadedEdit(service, loaded, artifactID, replaceOp(find, with), nil, func() {}); err != nil {
			t.Fatalf("edit the document: %v", err)
		}
	}
	edit("Alpha cites", "Alpha still cites")
	if before := cites(); !slices.Equal(before, []string{"DOC-2", "DOC-3", "DOC-9"}) {
		t.Fatalf("the document cites %q, want DOC-2, DOC-3 and DOC-9, which does not exist", before)
	}

	edit("Bravo paragraph", "Bravo cites DOC-4 and DOC-8")

	if after := cites(); !slices.Equal(after, []string{"DOC-2", "DOC-3", "DOC-4", "DOC-9"}) {
		t.Fatalf("after the edit the document cites %q, want DOC-4 added and not DOC-8, which does not exist", after)
	}
	statements.mu.Lock()
	defer statements.mu.Unlock()
	asked := slices.Concat(statements.asked...)
	if !slices.Contains(asked, "DOC-4") || !slices.Contains(asked, "DOC-8") || slices.Contains(asked, "DOC-2") || slices.Contains(asked, "DOC-3") {
		t.Errorf("under the lock the edit asked whether %q exist, want DOC-4 and DOC-8 and none that the document cited", asked)
	}
	if written := slices.Concat(statements.written...); !slices.Equal(written, []string{"DOC-4"}) {
		t.Errorf("the edit wrote references to %q, want DOC-4 alone", written)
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

//nolint:paralleltest // it forces collections of the whole process (runtime.GC) and holds the edit's document to going in them.
func TestARefusedEditLetsGoOfTheDocumentItLoaded(t *testing.T) {
	for _, refused := range []struct {
		name string
		ops  []model.EditOp
	}{
		{name: "before it takes the lock"},
		{name: "under the lock", ops: replaceOp("Absent", "Baker")},
	} {
		t.Run(refused.name, func(t *testing.T) {
			service, _, _, artifactID := newPreloadService(t, preloadedText)
			loaded, release, err := service.LoadBeforeLock(testwait.Context(t), artifactID, false)
			if err != nil {
				t.Fatalf("the load before the lock: %v", err)
			}
			defer release()
			document := weak.Make(loaded.Value(preloadedEditKey{}).(*preloadedEdit).loaded.Doc)
			if document.Value() == nil {
				t.Fatal("the edit loaded no document, so this test guards nothing")
			}
			if refused.ops != nil {
				if _, _, err := applyLoadedEdit(service, loaded, artifactID, refused.ops, nil, func() {}); err == nil {
					t.Fatal("the edit of absent words was not refused")
				}
			}
			release()

			for range 5 {
				runtime.GC()
				if document.Value() == nil {
					break
				}
			}
			if document.Value() != nil {
				t.Error("the loaded document is still reachable once its edit ended, and a database connection keeps the context of its last query")
			}
			runtime.KeepAlive(loaded)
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
		loaded, release, err := service.LoadBeforeLock(context.Background(), artifactID, false)
		if err != nil {
			edits <- err
			return
		}
		defer release()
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

func TestALoadBeforeLockFailureKeepsItsRefusalAndReleasesTheTurn(t *testing.T) {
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
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%t", failure.name, conditional), func(t *testing.T) {
				t.Parallel()
				service, _, loads, artifactID := newPreloadService(t, preloadedText)
				loads.fail.Store(&failure.err)
				before := loads.loads.Load()
				loaded, release, err := service.LoadBeforeLock(context.Background(), artifactID, conditional)
				if !errors.Is(err, failure.err) || !errors.Is(err, failure.want) {
					t.Fatalf("the failed preload returned %v, want the original %v classified as %v", err, failure.err, failure.want)
				}
				if loaded != nil || release != nil {
					t.Fatal("a failed preload returned a context or a held turn")
				}
				if made := loads.loads.Load() - before; made != 1 {
					t.Fatalf("the failed preload made %d loads, want one without a retry", made)
				}
				if _, held := service.editGates.Load(artifactID); held {
					t.Fatal("the failed preload kept the document's edit turn")
				}
				if queued, rows := queuedAcrossProcesses(t, service.store, artifactID); queued != 0 || rows != 0 {
					t.Fatalf("the failed preload left %d conditional edits in %d rows, want none", queued, rows)
				}
				_, release, err = service.LoadBeforeLock(testwait.Context(t), artifactID, conditional)
				if err != nil {
					t.Fatalf("the edit after the failed preload could not take its turn: %v", err)
				}
				release()
			})
		}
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
				_, _, err = service.LoadBeforeLock(context.Background(), artifactID, false)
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
		fails       int
	}{
		{name: "a text edit", fails: 1, ops: func(*pmdoc.Node) []model.EditOp { return replaceOp("Alpha", "Able") }},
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
			loaded, release, err := service.LoadBeforeLock(context.Background(), artifactID, row.conditional)
			if err != nil {
				t.Fatalf("the load before the lock: %v", err)
			}
			defer release()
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
			if failed := loggedLines(logs.String(), `msg="dispatch: a document room failed"`); len(failed) != row.fails {
				t.Fatalf("the failed query failed the room %d times, want %d:\n%s", len(failed), row.fails, strings.Join(failed, "\n"))
			}
		})
	}
}

func TestALoadBeforeLockPanicKeepsThePanicAndReleasesTheTurn(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
			t.Parallel()
			_, database, _, artifactID := newPreloadService(t, preloadedText)
			service := newPreloadServiceOn(t, database, &panickingRoomLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}, nil)
			panicked := func() (recovered any) {
				defer func() { recovered = recover() }()
				_, release, err := service.LoadBeforeLock(context.Background(), artifactID, conditional)
				if release != nil {
					release()
				}
				t.Errorf("the preload over a panicking store returned %v, want the store's panic", err)
				return nil
			}()
			if want := "the store's read of this room's history panicked"; panicked != want {
				t.Fatalf("the preload panicked with %v, want the store's own panic %q", panicked, want)
			}
			if _, held := service.editGates.Load(artifactID); held {
				t.Fatal("the panicking preload kept the document's edit turn")
			}
			if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 0 || rows != 0 {
				t.Fatalf("the panicking preload left %d conditional edits in %d rows, want none", queued, rows)
			}

			loaded, release, err := service.LoadBeforeLock(testwait.Context(t), artifactID, conditional)
			if err != nil {
				t.Fatalf("the edit after the panicking preload could not take its turn: %v", err)
			}
			defer release()
			var precondition *model.EditPrecondition
			if conditional {
				precondition = &model.EditPrecondition{Document: tokenOfStored(t, database, artifactID)}
			}
			outcome, _, err := applyLoadedEdit(service, loaded, artifactID, replaceOp("Bravo", "Baker"), precondition, func() {})
			if err != nil {
				t.Fatalf("the edit after the panicking preload: %v", err)
			}
			requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n")
			value, held := service.editGates.Load(artifactID)
			if !held {
				t.Fatal("the edit's turn was released before its caller called release")
			}
			gate := value.(*editGate)
			gate.mu.Lock()
			users, places := gate.users, gate.queued
			gate.mu.Unlock()
			counted := 0
			if conditional {
				counted = 1
			}
			queued, rows := queuedAcrossProcesses(t, database, artifactID)
			if users != 1 || places != counted || queued != counted || rows != counted {
				t.Fatalf("after its commit the edit's gate holds %d users and %d queue places, and the queue %d edits in %d rows, want its own turn and %d of each place", users, places, queued, rows, counted)
			}
			release()
			if _, held := service.editGates.Load(artifactID); held {
				t.Fatal("the caller's release kept the document's edit turn")
			}
			if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 0 || rows != 0 {
				t.Fatalf("the caller's release left %d conditional edits in %d rows, want none", queued, rows)
			}
		})
	}
}

func TestACancelledPreloadWaitLeavesTheHeldTurnForItsOwner(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
			t.Parallel()
			service, _, loads, artifactID := newPreloadService(t, preloadedText)
			_, release, err := service.LoadBeforeLock(testwait.Context(t), artifactID, false)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			waiting, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			answered := make(chan error, 1)
			before := loads.loads.Load()
			go func() {
				_, freed, err := service.LoadBeforeLock(waiting, artifactID, conditional)
				if freed != nil {
					freed()
				}
				answered <- err
			}()
			waitForEditGateUsers(t, service, artifactID, new(atomic.Int64), 2)
			cancel()
			if err := testwait.Receive(t, "the cancelled waiter to leave", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled turn wait answered %v, want context.Canceled", err)
			}
			if made := loads.loads.Load() - before; made != 0 {
				t.Fatalf("the waiting edit loaded the document %d times, want none before its turn", made)
			}
			value, held := service.editGates.Load(artifactID)
			if !held {
				t.Fatal("the cancelled waiter removed its owner's held gate")
			}
			gate := value.(*editGate)
			gate.mu.Lock()
			users, queued := gate.users, gate.queued
			gate.mu.Unlock()
			if users != 1 || queued != 0 {
				t.Fatalf("the cancelled waiter left %d users and %d queue places, want the owner alone and no counted place", users, queued)
			}
			release()
		})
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
	before := loads.loads.Load()
	_, _, err = applyLoadedEdit(service, loaded, artifactID, replaceOp("Bravo", "Baker"), nil, func() {})
	if err != nil {
		t.Fatalf("the edit after the catch-up passed its %d-item limit returned %v, want the normal folded-history fallback to keep the edit", limit, err)
	}
	if made := loads.loads.Load() - before; made != 1 {
		t.Fatalf("the ineligible catch-up made %d locked edit loads, want its fallback once", made)
	}
	if now := historyCountOf(t, service, artifactID); now.rows != history.rows+1 || now.head != history.head+1 {
		t.Fatalf("the fallback edit left the stored history %+v, want one append after %+v", now, history)
	}
	if got, want := storedMarkdown(t, database, artifactID), "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n"; got != want {
		t.Fatalf("the fallback edit stored %q, want %q", got, want)
	}
}

func TestAHistoryNoEditCanOwnIsNotTriedAgainUnderTheLock(t *testing.T) {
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
			outcome, underLock := editUnderTheLock(t, service, loads, loaded, artifactID, replaceOp("Bravo", "Baker"), nil)
			if underLock != 0 {
				t.Errorf("the edit tried its own load %d times under the lock, want none: the load before the lock found no document it can own", underLock)
			}
			requireEditStored(t, database, artifactID, outcome, "Alpha paragraph.\n\nBaker paragraph.\n\nCharlie paragraph.\n")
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
	ctx, release, err := service.LoadBeforeLock(testwait.Context(t), artifactID, false)
	if err != nil {
		t.Fatalf("preload the cold edit: %v", err)
	}
	defer release()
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
			bounds, kept, err := caughtUp(context.Background(), stream, artifactID, stand, edit.loaded.Doc, maxUpdateItems)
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
