package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	shortReadBound = 2 * time.Second
	bigReadBound   = 10 * time.Second

	documentChecksName        = "document-checks"
	documentChecksConnections = 3
)

type rowFetchGate struct {
	mu      sync.Mutex
	release chan struct{}
}

func (g *rowFetchGate) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.release = make(chan struct{})
}

func (g *rowFetchGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.release != nil {
		close(g.release)
		g.release = nil
	}
}

func (g *rowFetchGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) < 2 || !strings.Contains(conn.Config().RuntimeParams["application_name"], documentChecksName) {
		return ctx
	}
	g.mu.Lock()
	release := g.release
	g.mu.Unlock()
	if release != nil {
		<-release
	}
	return ctx
}

func (g *rowFetchGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type shortRead struct {
	what, artifactID, want string
}

type shortReadFixture struct {
	reader *Service
	writer *PgVersioned
	rooms  *pgxpool.Pool
	gate   *rowFetchGate
	reads  []shortRead
	big    []shortRead
	held   chan error
	letGo  func()
}

type acquireCounts struct{ acquired, empty, canceled int64 }

func acquireCountsOf(pool *pgxpool.Pool) acquireCounts {
	stat := pool.Stat()
	return acquireCounts{acquired: stat.AcquireCount(), empty: stat.EmptyAcquireCount(), canceled: stat.CanceledAcquireCount()}
}

func newShortReadFixture(t *testing.T, bigRooms int) *shortReadFixture {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	gate := &rowFetchGate{}
	second := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "0"
	})
	f := &shortReadFixture{
		reader: newReadCacheService(t, second, NewPgVersioned(second)),
		writer: NewPgVersioned(database),
		gate:   gate,
		held:   make(chan error, store.RoomsPoolSize),
	}
	holdRoomsResident(t, f.reader)
	testcleanup.Add(t, gate.open)

	cached, current, behind := createDocument(t, database, "cached"), createDocument(t, database, "current"), createDocument(t, database, "behind")
	appendUpdates(t, f.writer, cached, newProofHistory(t, 101).write("A cached document.\n"))
	appendUpdates(t, f.writer, current, newProofHistory(t, 102).write("A room at the head.\n"))
	history := newProofHistory(t, 103)
	appendUpdates(t, f.writer, behind, history.write("An older text.\n"))
	if text, _, err := f.reader.TextWithBlocks(ctx, cached); err != nil || !strings.Contains(text, "A cached document.") {
		t.Fatalf("the read that caches the document = %q, %v", text, err)
	}
	for _, room := range []string{current, behind} {
		f.openRoom(t, room)
	}
	appendUpdates(t, f.writer, behind, history.write("A newer text.\n"))
	f.reads = []shortRead{
		{what: "the cached document", artifactID: cached, want: "A cached document."},
		{what: "the room at the head", artifactID: current, want: "A room at the head."},
		{what: "the room behind the head", artifactID: behind, want: "A newer text."},
	}
	for index := range bigRooms {
		f.addBigRoom(t, database, index)
	}
	if roomBehind(t, f.reader, current) || !roomBehind(t, f.reader, behind) {
		t.Fatal("the fixture's rooms do not stand at the head and behind it, so nothing here is tested")
	}
	if f.reader.srv.GetDoc(cached) != nil {
		t.Fatal("the cached document has an open room, so no read of it is cold")
	}
	f.holdLoads(t, database, second)
	return f
}

func (f *shortReadFixture) openRoom(t *testing.T, artifactID string) {
	t.Helper()
	if err := f.reader.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the reader's room: %v", err)
	}
}

func (f *shortReadFixture) addBigRoom(t *testing.T, database *store.Store, index int) {
	t.Helper()
	const paragraphs, paragraphBytes = 4, 256 << 10
	artifactID := createDocument(t, database, fmt.Sprintf("big %d", index))
	history := newProofHistory(t, crdt.ClientID(200+index))
	appendUpdates(t, f.writer, artifactID, history.write("A small text.\n"))
	f.openRoom(t, artifactID)
	last := fmt.Sprintf("The end of big document %d.", index)
	paragraph := strings.Repeat("words ", paragraphBytes/len("words ")) + last + "\n\n"
	appendUpdates(t, f.writer, artifactID, history.write(strings.Repeat(paragraph, paragraphs)))
	if !roomBehind(t, f.reader, artifactID) {
		t.Fatal("a big room stands at the head, so nothing here is tested")
	}
	f.big = append(f.big, shortRead{what: fmt.Sprintf("big room %d", index), artifactID: artifactID, want: last})
}

func (f *shortReadFixture) holdLoads(t *testing.T, database, readerStore *store.Store) {
	t.Helper()
	rooms, err := readerStore.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the reader's rooms pool: %v", err)
	}
	f.rooms = rooms
	loader := NewPgVersioned(readerStore)
	loader.foldBufferLimit = 1
	released := make(chan struct{})
	f.letGo = sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, f.letGo)
	loader.beforeFold = func(string) { <-released }
	for index := range store.RoomsPoolSize {
		artifactID := createDocument(t, database, fmt.Sprintf("loading %d", index))
		appendUpdates(t, f.writer, artifactID, newProofHistory(t, crdt.ClientID(300+index)).write("A document that loads.\n"))
		go func() {
			_, err := loader.LoadDocument(context.Background(), artifactID)
			f.held <- err
		}()
	}
	testwait.Eventually(t, "loads to hold every connection of the rooms pool", func() bool {
		return rooms.Stat().AcquiredConns() == store.RoomsPoolSize
	})
}

func (f *shortReadFixture) finishLoads(t *testing.T) {
	t.Helper()
	if held := f.rooms.Stat().AcquiredConns(); held != store.RoomsPoolSize {
		t.Errorf("the loads hold %d connections of the rooms pool at the end, want all %d: the reads did not run beside them", held, store.RoomsPoolSize)
	}
	f.letGo()
	for range store.RoomsPoolSize {
		if err := testwait.Receive(t, "a held load to finish", f.held); err != nil {
			t.Errorf("a held load: %v", err)
		}
	}
}

func (f *shortReadFixture) read(read shortRead, bound time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	began := time.Now()
	text, blocks, err := f.reader.TextWithBlocks(ctx, read.artifactID)
	took := time.Since(began)
	switch {
	case err != nil:
		return fmt.Errorf("a read of %s failed after %v: %w", read.what, took, err)
	case took > bound:
		return fmt.Errorf("a read of %s took %v, want at most %v", read.what, took, bound)
	case !strings.Contains(text, read.want) || len(blocks) == 0:
		return fmt.Errorf("a read of %s = %.80q with %d blocks, want %q", read.what, text, len(blocks), read.want)
	}
	return nil
}

func (f *shortReadFixture) requireRoomsUntouched(t *testing.T, before acquireCounts) {
	t.Helper()
	if after := acquireCountsOf(f.rooms); after != before {
		t.Errorf("the rooms pool's counts went from %+v to %+v, want no change: the reads asked it for connections", before, after)
	}
	if t.Failed() {
		for _, pool := range f.reader.store.Pool.Stats() {
			t.Logf("pool %s: %d of %d acquired, %+v", pool.Name, pool.Stat.AcquiredConns(), pool.Stat.MaxConns(),
				acquireCounts{pool.Stat.AcquireCount(), pool.Stat.EmptyAcquireCount(), pool.Stat.CanceledAcquireCount()})
		}
	}
}

func (f *shortReadFixture) documentChecks() (*pgxpool.Stat, bool) {
	for _, pool := range f.reader.store.Pool.Stats() {
		if pool.Name == documentChecksName {
			return pool.Stat, true
		}
	}
	return nil, false
}

//nolint:paralleltest // it holds each short read to two seconds, which the package's parallel tests would spend on its behalf.
func TestShortReadsNeverWaitBehindLoads(t *testing.T) {
	f := newShortReadFixture(t, 0)
	before := acquireCountsOf(f.rooms)
	for _, read := range f.reads {
		if err := f.read(read, shortReadBound); err != nil {
			t.Error(err)
		}
	}
	f.requireRoomsUntouched(t, before)
	f.finishLoads(t)
}

//nolint:paralleltest // it holds each short read to two seconds, which the package's parallel tests would spend on its behalf.
func TestShortReadsAnswerBesideReadsOfRoomsBehind(t *testing.T) {
	f := newShortReadFixture(t, documentChecksConnections)
	before := acquireCountsOf(f.rooms)

	readBig := func() chan error {
		answers := make(chan error, len(f.big))
		for _, big := range f.big {
			go func() { answers <- f.read(big, bigReadBound) }()
		}
		return answers
	}
	first := readBig()
	for range f.big {
		if err := testwait.Receive(t, "a first read of a big room", first); err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		f.requireRoomsUntouched(t, before)
		f.finishLoads(t)
		return
	}

	f.gate.hold()
	beside := readBig()
	testwait.Eventually(t, "reads of the big rooms to hold every document-checks connection", func() bool {
		stat, open := f.documentChecks()
		return open && stat.AcquiredConns() == documentChecksConnections
	})
	full, _ := f.documentChecks()
	type started struct {
		read shortRead
		id   uint64
	}
	type answered struct {
		read shortRead
		at   time.Time
		err  error
	}
	starts, answers := make(chan started, len(f.reads)), make(chan answered, len(f.reads))
	for _, read := range f.reads {
		go func() {
			starts <- started{read, goroutinetest.ID()}
			err := f.read(read, bigReadBound)
			answers <- answered{read, time.Now(), err}
		}()
	}
	for range f.reads {
		start := testwait.Receive(t, "a short read to start", starts)
		testwait.Eventually(t, "the read of "+start.read.what+" to find every document-checks connection busy", func() bool {
			trace, live := goroutinetest.Trace(start.id)
			return !live || strings.Contains(trace, "pgxpool.(*Pool).Acquire")
		})
	}
	opened := time.Now()
	f.gate.open()
	for range f.reads {
		answer := testwait.Receive(t, "a short read beside the reads of the big rooms", answers)
		if answer.err != nil {
			t.Error(answer.err)
		} else if took := answer.at.Sub(opened); took > shortReadBound {
			t.Errorf("a read of %s took %v from the moment a connection could come free, want at most %v", answer.read.what, took, shortReadBound)
		}
	}
	for range f.big {
		if err := testwait.Receive(t, "a read of a big room beside the short reads", beside); err != nil {
			t.Error(err)
		}
	}
	if after, _ := f.documentChecks(); after.EmptyAcquireCount() == full.EmptyAcquireCount() {
		t.Error("no read waited for a document-checks connection: the pool was never full, so this test shows nothing")
	}
	f.requireRoomsUntouched(t, before)
	f.finishLoads(t)
}

func TestAResidentReadSeesAnotherProcessesCommitBeforeItsSignal(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	const written = "Second, written on the other process."
	pair.leaveReaderBehind(t, "the writer's edit", func() {
		if _, err := joinedApplyOps(pair.writer, pair.artifactID, []model.EditOp{
			{Op: "replace", Find: "Second.", With: written},
		}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			t.Fatalf("edit through the writer: %v", err)
		}
	})
	if text := readText(t, pair.reader, pair.artifactID); !strings.Contains(text, written) {
		t.Fatalf("a read before the signal is taken in = %q, want the other process's commit", text)
	}
	if text := liveMarkdownOf(t, pair.reader, pair.artifactID); strings.Contains(text, written) {
		t.Fatalf("the room = %q before its catch-up, so the read showed nothing about the store", text)
	}
	pair.gate.open()
	testwait.Eventually(t, "the room itself to hold the other process's commit", func() bool {
		return strings.Contains(liveMarkdownOf(t, pair.reader, pair.artifactID), written)
	})
}

func TestAResidentReadAfterARebuildReadsTheNewHistory(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	room := pair.reader.srv.GetDoc(pair.artifactID)
	pair.leaveReaderBehind(t, "the rebuild", func() {
		replaceStoredHistory(t, pair.database, pair.artifactID, "The rebuilt text.\n")
	})
	text := readText(t, pair.reader, pair.artifactID)
	if !strings.Contains(text, "The rebuilt text.") || strings.Contains(text, "brown fox") {
		t.Fatalf("a read of the open room after the rebuild = %q, want only the new text", text)
	}
	if pair.reader.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("the room of the replaced history closed before the read, so nothing here is tested")
	}
}

func TestAJoinedReadNeverShowsARowThatRolledBack(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	stored, err := NewPgVersioned(pair.database).Load(context.Background(), pair.artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	const rolledBack = "A row that rolls back."
	update := newProofHistory(t, 401, stored.Update).write("The quick brown fox.\n\nSecond.\n\n" + rolledBack + "\n")
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := pair.reader.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := pair.reader.persistence.AppendUpdateTx(ctx, tx, pair.artifactID, update, true); err != nil {
		t.Fatalf("append in the transaction: %v", err)
	}
	joined, ledger := pair.reader.Join(ctx, tx)
	defer ledger.Discard()
	seen, _, err := currentHistoryHead(ctx, tx, pair.artifactID)
	if err != nil {
		t.Fatalf("read the head in the transaction: %v", err)
	}
	if committed := storedHead(t, pair.database, pair.artifactID); seen.head <= committed {
		t.Fatalf("the transaction sees head %d and the committed head is %d, so the transaction leaves no room behind", seen.head, committed)
	}
	text, _, err := pair.reader.TextWithBlocks(joined, pair.artifactID)
	if err != nil || strings.Contains(text, rolledBack) || !strings.Contains(text, "brown fox") {
		t.Fatalf("the joined read = %q, %v; want the committed text alone", text, err)
	}
	ledger.Discard()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the transaction back: %v", err)
	}
	if text := readText(t, pair.reader, pair.artifactID); strings.Contains(text, rolledBack) || !strings.Contains(text, "brown fox") {
		t.Fatalf("a read after the rollback = %q, want the committed text alone", text)
	}
}

func readText(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	text, _, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	return text
}
