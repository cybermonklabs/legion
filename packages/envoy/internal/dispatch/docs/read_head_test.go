package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type catchUpGate struct {
	room    string
	entered chan struct{}

	mu      sync.Mutex
	release chan struct{}
}

func holdCatchUps(service *Service, room string) *catchUpGate {
	gate := &catchUpGate{room: room, entered: make(chan struct{}, 16)}
	service.catchUps.afterRead = gate.wait
	return gate
}

func (g *catchUpGate) wait(room string) {
	if room != g.room {
		return
	}
	g.mu.Lock()
	release := g.release
	g.mu.Unlock()
	if release == nil {
		return
	}
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-release
}

func (g *catchUpGate) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.release == nil {
		g.release = make(chan struct{})
	}
}

func (g *catchUpGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.release != nil {
		close(g.release)
		g.release = nil
	}
}

func (g *catchUpGate) awaitHeld(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, "a catch-up of the reader's room to read the store after "+what, g.entered)
}

type readPair struct {
	database   *store.Store
	artifactID string
	writer     *Service
	reader     *Service
	loads      *loadCountingStore
	gate       *catchUpGate
}

func newReadPair(t *testing.T) readPair {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	writer, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, writer)
	second := storetest.SecondProcess(t, database)
	loads := &loadCountingStore{VersionedStore: NewPgVersioned(second)}
	reader := newReadCacheService(t, second, loads)
	holdRoomsResident(t, reader)
	seedServiceText(t, writer, artifactID, "The quick brown fox.\n\nSecond.\n")
	settleCurrentGeneration(t, writer, artifactID)

	gate := holdCatchUps(reader, artifactID)
	if err := reader.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the reader's room: %v", err)
	}
	runRoomSync(t, newRoomSync(reader))
	testcleanup.Add(t, gate.open)
	waitFor(t, roomWait(t), "the reader's room to stand at the head", func() bool {
		return !roomBehind(t, reader, artifactID)
	})
	return readPair{database: database, artifactID: artifactID, writer: writer, reader: reader, loads: loads, gate: gate}
}

func (pair readPair) leaveReaderBehind(t *testing.T, what string, write func()) {
	t.Helper()
	pair.gate.hold()
	write()
	pair.gate.awaitHeld(t, what)
	if !roomBehind(t, pair.reader, pair.artifactID) {
		t.Fatalf("the reader's room stands at the head after %s, so nothing here is tested", what)
	}
}

func (pair readPair) joinedRead(t *testing.T, read func(ctx context.Context) error) error {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := pair.reader.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := pair.reader.Join(ctx, tx)
	defer ledger.Discard()
	return read(joined)
}

func (pair readPair) typeIntoTheRoomBehindTheHead(t *testing.T, text string) (land func()) {
	t.Helper()
	ctx := context.Background()
	locked, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the document's lock: %v", err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = locked.Rollback(ctx) }) }
	testcleanup.Add(t, release)
	if err := lockDocumentRoom(ctx, locked, pair.artifactID); err != nil {
		t.Fatalf("hold the document's lock: %v", err)
	}
	if err := browserStyleWrite(pair.reader, pair.artifactID, appendBlocks(t, text+"\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's edit in the room behind the head: %v", err)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, text) {
		t.Fatalf("the stored document = %q, want it without the keystroke whose append is held", stored)
	}
	return func() {
		t.Helper()
		release()
		waitForLandedAppends(t, pair.reader, pair.artifactID)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReadOfARoomBehindTheStoredHeadReadsTheStoreAndOfACurrentOneReadsTheRoom(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	ctx := context.Background()
	room := pair.reader.srv.GetDoc(pair.artifactID)
	const written = "Second, written on the other process."

	pair.leaveReaderBehind(t, "the writer's edit", func() {
		if _, err := joinedApplyOps(pair.writer, pair.artifactID, []model.EditOp{
			{Op: "replace", Find: "Second.", With: written},
		}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			t.Fatalf("edit through the writer: %v", err)
		}
	})

	before := pair.loads.loads.Load()
	text, token, err := pair.reader.TextWithToken(ctx, pair.artifactID)
	if err != nil || !strings.Contains(text, written) {
		t.Fatalf("the reader's read right after the writer's edit = %q, %v; want the edit, which the store holds", text, err)
	}
	if storedText, storedToken := storedMarkdown(t, pair.database, pair.artifactID), tokenOfStored(t, pair.database, pair.artifactID); text != storedText || token != storedToken {
		t.Fatalf("the reader's read = %q (token %s), want the stored document %q (token %s)", text, token, storedText, storedToken)
	}
	if _, err := pair.reader.BlockForQuote(ctx, pair.artifactID, written); err != nil {
		t.Fatalf("docTree on the reader right after the writer's edit: %v; want the block holding the edit", err)
	}
	if err := pair.joinedRead(t, func(ctx context.Context) error {
		joinedText, err := pair.reader.Text(ctx, pair.artifactID)
		if err == nil && !strings.Contains(joinedText, written) {
			t.Errorf("the reader's joined read right after the writer's edit = %q; want the edit", joinedText)
		}
		if err != nil {
			return err
		}
		_, err = pair.reader.BlockForQuote(ctx, pair.artifactID, written)
		return err
	}); err != nil {
		t.Fatalf("the reader's joined reads right after the writer's edit: %v", err)
	}
	if decoded := pair.loads.loads.Load() - before; decoded != 4 {
		t.Fatalf("the four reads of a room behind the head decoded the stored document %d times, want 4: each reads the store", decoded)
	}
	if !roomBehind(t, pair.reader, pair.artifactID) {
		t.Fatal("the reader's room stands at the head while its catch-up is held: a read forced it")
	}
	if pair.reader.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("a read replaced the reader's room behind the head")
	}
	if err := pair.reader.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("a read failed the reader's room behind the head: %v", err)
	}

	pair.gate.open()
	waitFor(t, roomWait(t), "the reader's room to catch up", func() bool {
		return !roomBehind(t, pair.reader, pair.artifactID)
	})
	before = pair.loads.loads.Load()
	if text, err := pair.reader.Text(ctx, pair.artifactID); err != nil || !strings.Contains(text, written) {
		t.Fatalf("the reader's read once caught up = %q, %v; want the edit", text, err)
	}
	if _, err := pair.reader.BlockForQuote(ctx, pair.artifactID, written); err != nil {
		t.Fatalf("docTree on the reader once caught up: %v", err)
	}
	if err := pair.joinedRead(t, func(ctx context.Context) error {
		_, err := pair.reader.Text(ctx, pair.artifactID)
		return err
	}); err != nil {
		t.Fatalf("the reader's joined read once caught up: %v", err)
	}
	if decoded := pair.loads.loads.Load() - before; decoded != 0 {
		t.Fatalf("reads of a room at the head decoded the stored document %d times, want none: they read the room", decoded)
	}
	if pair.reader.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("the reader's room was replaced rather than caught up")
	}
}

func TestAReadOfARoomBehindTheHeadHoldingItsOwnUpdateReadsTheStoreAndThatUpdate(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	ctx := context.Background()
	const written = "Second, written on the other process."
	const typed = "Typed into the room behind the head."

	pair.leaveReaderBehind(t, "the writer's edit", func() {
		if _, err := joinedApplyOps(pair.writer, pair.artifactID, []model.EditOp{
			{Op: "replace", Find: "Second.", With: written},
		}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			t.Fatalf("edit through the writer: %v", err)
		}
	})
	land := pair.typeIntoTheRoomBehindTheHead(t, typed)

	text, err := pair.reader.Text(ctx, pair.artifactID)
	if err != nil {
		t.Fatalf("the reader's read while its room holds an unstored keystroke: %v", err)
	}
	for _, want := range []string{typed, written} {
		if !strings.Contains(text, want) {
			t.Fatalf("the reader's read while its room holds an unstored keystroke = %q, want %q: the read is older than neither the room nor the store", text, want)
		}
	}
	for _, quote := range []string{typed, written} {
		if _, err := pair.reader.BlockForQuote(ctx, pair.artifactID, quote); err != nil {
			t.Fatalf("docTree on the room holding an unstored keystroke, asked for %q: %v; want its block", quote, err)
		}
	}
	if !roomBehind(t, pair.reader, pair.artifactID) {
		t.Fatal("the reader's room stands at the head while its catch-up is held: a read forced it")
	}

	land()
	text, err = pair.reader.Text(ctx, pair.artifactID)
	if err != nil {
		t.Fatalf("the reader's read once its append landed: %v", err)
	}
	for _, want := range []string{typed, written} {
		if !strings.Contains(text, want) {
			t.Fatalf("the reader's read once its append landed = %q, want %q", text, want)
		}
	}
}

func TestAReadOfARoomBehindTheHeadHoldsAParkedEditAPublishReleased(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	ctx := context.Background()
	const parked = "[the browser's parked words] "
	const written = "Second, written on the other process."
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, letGo)
	pair.reader.beforeParkedAppend = func(string) {
		entered <- struct{}{}
		<-release
	}
	appended := make(chan struct{})

	if err := joinedWrite(pair.reader, func(ctx context.Context) error {
		if err := pair.reader.JoinWrite(ctx, pair.artifactID); err != nil {
			return fmt.Errorf("open the transaction's write: %w", err)
		}
		write := joinedLiveWrite(ctx, pair.artifactID)
		if write == nil {
			t.Fatal("the transaction holds no write to the document")
		}
		readPointParkedOnTheWrite(t, pair.reader, pair.artifactID, "The quick brown", write,
			func(txn *crdt.Transaction, run *crdt.YXmlText) { run.Insert(txn, 1, parked, nil) })
		go func() {
			defer close(appended)
			pair.reader.handOffParked(pair.artifactID)
			pair.reader.parkedAppends.Wait()
		}()
		testwait.Receive(t, "the parked bytes' append to start", entered)
		return readPointApply(ctx, pair.reader, pair.artifactID,
			readPointReplaceOp("The quick brown", "The quick "+readPointPredictedInsert+"brown")...)
	}); err != nil {
		t.Fatalf("the reader's write beside the parked browser edit: %v", err)
	}
	if pending := pair.reader.srv.GetDoc(pair.artifactID).PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
		t.Fatalf("the room still parks %+v once the write published, so its publish released nothing", pending)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, parked) {
		t.Fatalf("the stored document = %q holds the parked edit while its append is held, so nothing here is tested", stored)
	}
	pair.leaveReaderBehind(t, "the writer's edit", func() {
		if _, err := joinedApplyOps(pair.writer, pair.artifactID, []model.EditOp{
			{Op: "replace", Find: "Second.", With: written},
		}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			t.Fatalf("edit through the writer: %v", err)
		}
	})

	text, err := pair.reader.Text(ctx, pair.artifactID)
	if err != nil {
		t.Fatalf("the reader's read while the parked bytes' append is held: %v", err)
	}
	for _, want := range []string{parked, written} {
		if !strings.Contains(text, want) {
			t.Fatalf("the reader's read while the parked bytes' append is held = %q, want %q: the read is older than neither the room nor the store", text, want)
		}
	}

	pair.gate.open()
	waitFor(t, roomWait(t), "the reader's room to catch up", func() bool {
		return !roomBehind(t, pair.reader, pair.artifactID)
	})
	letGo()
	testwait.Receive(t, "the parked bytes' append to return", appended)
	if stored := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(stored, parked) {
		t.Fatalf("the stored document = %q once the parked bytes' append returned, want %q in it", stored, parked)
	}
}

func TestVerifyMarkOnTheOtherProcessSeesAMarkTheWriterStored(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	pair.reader.markWait = roomWait(t)

	pair.leaveReaderBehind(t, "the writer's mark", func() {
		browserMark(t, pair.writer, pair.artifactID, "proofComment", "held-mark", "quick")
		waitForLandedAppends(t, pair.writer, pair.artifactID)
	})
	before := pair.loads.loads.Load()
	missed := false
	pair.reader.afterMarkMiss = func(string) { missed = true }
	var anchored Anchored
	if err := pair.joinedRead(t, func(ctx context.Context) (err error) {
		anchored, err = pair.reader.VerifyMark(ctx, pair.artifactID, MarkComment, "held-mark")
		return err
	}); err != nil || anchored.Quote != "quick" {
		t.Fatalf("VerifyMark on the reader of the mark the writer stored = %q, %v; want %q", anchored.Quote, err, "quick")
	}
	pair.reader.afterMarkMiss = nil
	if missed {
		t.Fatal("VerifyMark missed the stored mark on its first look: it waited rather than read the store")
	}
	if pair.loads.loads.Load() == before {
		t.Fatal("VerifyMark on a room behind the head did not read the store")
	}
	if !roomBehind(t, pair.reader, pair.artifactID) {
		t.Fatal("the reader's room stands at the head while its catch-up is held")
	}

	pair.gate.open()
	waitFor(t, roomWait(t), "the reader's room to catch up", func() bool {
		return !roomBehind(t, pair.reader, pair.artifactID)
	})
	warmed := make(chan struct{}, 1)
	pair.reader.afterReadWarm = func(string) {
		select {
		case warmed <- struct{}{}:
		default:
		}
	}
	type verified struct {
		anchored Anchored
		err      error
	}
	result := make(chan verified, 1)
	go func() {
		anchored, err := pair.reader.VerifyMark(context.Background(), pair.artifactID, MarkComment, "late-mark")
		result <- verified{anchored, err}
	}()
	select {
	case <-warmed:
	case got := <-result:
		t.Fatalf("VerifyMark answered %q, %v before it subscribed to the reader's room", got.anchored.Quote, got.err)
	case <-testwait.Context(t).Done():
		t.Fatal("VerifyMark never subscribed to the reader's room by the test's give-up")
	}
	browserMark(t, pair.writer, pair.artifactID, "proofComment", "late-mark", "fox")
	waitForLandedAppends(t, pair.writer, pair.artifactID)
	got := <-result
	if got.err != nil || got.anchored.Quote != "fox" {
		t.Fatalf("VerifyMark on the reader, waiting while the writer stored the mark = %q, %v; want %q", got.anchored.Quote, got.err, "fox")
	}
}

func TestVerifyMarkOnARoomBehindTheHeadHoldingItsOwnUpdateFindsTheStoredMark(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	pair.reader.markWait = roomWait(t)
	const typed = "Typed into the room behind the head."

	pair.leaveReaderBehind(t, "the writer's mark", func() {
		browserMark(t, pair.writer, pair.artifactID, "proofComment", "held-mark", "quick")
		waitForLandedAppends(t, pair.writer, pair.artifactID)
	})
	land := pair.typeIntoTheRoomBehindTheHead(t, typed)
	defer land()

	missed := false
	pair.reader.afterMarkMiss = func(string) { missed = true }
	var anchored Anchored
	if err := pair.joinedRead(t, func(ctx context.Context) (err error) {
		anchored, err = pair.reader.VerifyMark(ctx, pair.artifactID, MarkComment, "held-mark")
		return err
	}); err != nil || anchored.Quote != "quick" {
		t.Fatalf("VerifyMark on the reader, its room behind the head and holding an unstored keystroke = %q, %v; want %q", anchored.Quote, err, "quick")
	}
	if missed {
		t.Fatal("VerifyMark missed the stored mark on its first look: it waited rather than read the store")
	}
	if text, err := pair.reader.Text(context.Background(), pair.artifactID); err != nil || !strings.Contains(text, typed) {
		t.Fatalf("the reader's read beside that VerifyMark = %q, %v; want the room's own unstored keystroke", text, err)
	}
	if !roomBehind(t, pair.reader, pair.artifactID) {
		t.Fatal("the reader's room stands at the head while its catch-up is held")
	}
}

func TestTheTokenOfARoomBehindTheHeadHoldingItsOwnUpdateIsTheWholeDocuments(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	ctx := context.Background()
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	const written = "Second, written on the other process."
	const typed = "Typed into the room behind the head."

	pair.leaveReaderBehind(t, "the writer's edit", func() {
		if _, err := joinedApplyOps(pair.writer, pair.artifactID, []model.EditOp{
			{Op: "replace", Find: "Second.", With: written},
		}, actor, nil); err != nil {
			t.Fatalf("edit through the writer: %v", err)
		}
	})
	land := pair.typeIntoTheRoomBehindTheHead(t, typed)

	_, token, err := pair.reader.TextWithToken(ctx, pair.artifactID)
	if err != nil {
		t.Fatalf("the reader's read while its room is behind the head and holds an unstored keystroke: %v", err)
	}

	land()
	pair.gate.open()
	waitFor(t, roomWait(t), "the reader's room to catch up", func() bool {
		return !roomBehind(t, pair.reader, pair.artifactID)
	})
	outcome, err := joinedApplyOps(pair.reader, pair.artifactID, nil, actor, &model.EditPrecondition{Document: token})
	if err != nil {
		t.Fatalf("a conditional edit on the reader with the token read while its room was behind the head: %v; want it accepted: that token is the document's", err)
	}
	if outcome.Token != token {
		t.Fatalf("the token of the document the conditional edit met = %s, want the token read while the room was behind the head %s", outcome.Token, token)
	}
}

func tokenOfStored(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	_, token, err := renderTokenTree(pmdoc.CurrentSchemaContext(), persistedProofTree(t, database, artifactID))
	if err != nil {
		t.Fatalf("render the stored document's token: %v", err)
	}
	return token
}
