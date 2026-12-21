package docs

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A measurement of a reconnecting page's wait for its answer on the real service, ygo and
// PostgreSQL store, while one to three writers type: the time from the page's SyncStep1 to its
// answer, which the page's join window waits on (ANSWER_BOUND_MS in
// packages/proof-editor/src/answer-series.ts). It is a measurement, not a test of the product: it
// runs only with LEGION_MEASURE_ANSWER_LATENCY=1, and a run logs its figures and fails on none of
// them.
//
// An answer-start Stateless message identifies the first answer frame exactly. Without that
// marker, Update frames can be either answer parts or live broadcasts. answerStartIn rejects
// broadcasts that park on the requested state, but an already-applicable broadcast can pass that
// check, so its first-frame figure is diagnostic, not proof of where the answer began. The
// SyncStep2 that ends the answer is unambiguous and no earlier than its first frame. The interval
// the page waits is therefore the marker's latency with a marker, and SyncStep2 latency without.

// The variables the measurement reads. It runs only where answerLatencyEnv is 1.
const (
	answerLatencyEnv = "LEGION_MEASURE_ANSWER_LATENCY"
	// answerLatencyReconnectsEnv is how many times, per size, the page reconnects asking for the
	// whole document; 150 when unset.
	answerLatencyReconnectsEnv = "LEGION_MEASURE_ANSWER_LATENCY_RECONNECTS"
	// answerLatencyStaleEnv is how many times, per size, the page reconnects with a stale state
	// vector, each the state one of those answers left it holding, spread over them; 4 when unset.
	answerLatencyStaleEnv = "LEGION_MEASURE_ANSWER_LATENCY_STALE"
	// answerLatencySizesEnv names the sizes measured, comma-separated (answerLatencySizes); all
	// when unset.
	answerLatencySizesEnv = "LEGION_MEASURE_ANSWER_LATENCY_SIZES"
	// answerLatencySeedEnv seeds each writer's sequence of keystrokes and pauses and the page's
	// awareness client, which the opening line logs; one from the clock when unset. A later run
	// with the same seed draws the same sequence from each writer's source, but where a reconnect
	// cuts a writer's burst depends on timing, which changes what the later draws stand for, and
	// the writers' client ids come from crypto/rand.
	answerLatencySeedEnv = "LEGION_MEASURE_ANSWER_LATENCY_SEED"
)

// staleKeystrokes is how many keystrokes the live writers make after a stale state is captured
// before the page reconnects with it.
const staleKeystrokes = 200

// answerLatencySize is one document measured: the prose fixture (proseMarkdown), of
// headings, marked-up paragraphs, lists, tables and code, up to bytes of markdown.
type answerLatencySize struct {
	name  string
	bytes int
}

// answerLatencySizes are a few KiB, a medium spec, and the most markdown a document may hold
// (pmdoc.MaxDocumentBytes), which the fixture fills near its element cap too.
var answerLatencySizes = []answerLatencySize{
	{"small", 4 << 10},
	{"medium", 100 << 10},
	{"large", pmdoc.MaxDocumentBytes},
}

// writerLetters is what a live writer types.
const writerLetters = "abcdefghijklmnopqrstuvwxyz     "

// answerSample is one reconnect of the page: the time from writing its SyncStep1 to reading the
// answer's first message (first) and its SyncStep2 (end); the answer's messages and bytes from its
// first; the live updates read before the answer's first message (held); the messages of the run
// ending at the SyncStep2 that came before the answer's first part, and their bytes (skipped,
// skippedBytes), which are relayed keystrokes of a few dozen bytes each where the answer was told
// apart right; and whether the server wrote the answer-start message.
type answerSample struct {
	size, vector                                 string
	index, writers                               int
	first, end                                   time.Duration
	messages, bytes, held, skipped, skippedBytes int
	marker                                       bool
	keystrokesSinceCapture                       int64
}

// answerArrival is one message the room sent the page, as read off its socket.
type answerArrival struct {
	at    time.Time
	frame roomFrame
}

func TestMeasureTheTimeFromAPagesSyncStep1ToItsAnswer(t *testing.T) {
	// Not parallel: it times the server's answers in wall-clock time, which the work of the tests
	// beside it in the same process would lengthen, and it holds a 1 MiB document's room with one
	// to three writers typing into it.
	if os.Getenv(answerLatencyEnv) != "1" {
		t.Skipf("a measurement: set %s=1 to run it", answerLatencyEnv)
	}
	reconnects := answerLatencyCount(t, answerLatencyReconnectsEnv, 150)
	stale := answerLatencyCount(t, answerLatencyStaleEnv, 4)
	sizes := answerLatencySizesChosen(t)
	seed := answerLatencySeed(t)
	random := rand.New(rand.NewPCG(seed, 0))

	database := storetest.Open(t)
	logs, logger := testLogger(slog.LevelWarn)
	service := newTestServiceOnTo(t, database, logger)
	// A deployment's settle delay: a settlement runs once the writers have paused for it.
	service.settle = DefaultSettle
	var settlements atomic.Int64
	service.AfterSettleLockForTest(func(string) { settlements.Add(1) })
	server := newTestServer(t, service)

	names := make([]string, len(sizes))
	for index, size := range sizes {
		names[index] = size.name
	}
	t.Logf("answer-latency: GOMAXPROCS=%d reconnects=%d stale=%d sizes=%s seed=%d", runtime.GOMAXPROCS(0), reconnects, stale, strings.Join(names, ","), seed)
	var samples []answerSample
	for index, size := range sizes {
		samples = append(samples, measureAnswersOf(t, service, database, server.URL, index+1, size, reconnects, stale, &settlements, random)...)
	}
	reportAnswerLatency(t, names, samples)
	if warned := strings.TrimSpace(logs.String()); warned != "" {
		lines := strings.Split(warned, "\n")
		shown := min(len(lines), 40)
		t.Logf("answer-latency: the service logged %d warning or error line(s); the first %d:\n%s", len(lines), shown, strings.Join(lines[:shown], "\n"))
	}
}

// answerLatencyCount is the whole number name holds, at least 1, or fallback where it is unset.
func answerLatencyCount(t *testing.T, name string, fallback int) int {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	count, err := strconv.Atoi(value)
	if err != nil || count < 1 {
		t.Fatalf("%s=%q: want a whole number of at least 1", name, value)
	}
	return count
}

// answerLatencySeed is the seed answerLatencySeedEnv holds, or one from the clock where it is
// unset.
func answerLatencySeed(t *testing.T) uint64 {
	t.Helper()
	value := os.Getenv(answerLatencySeedEnv)
	if value == "" {
		return uint64(time.Now().UnixNano())
	}
	seed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		t.Fatalf("%s=%q: want a whole number of at most %d", answerLatencySeedEnv, value, uint64(math.MaxUint64))
	}
	return seed
}

// answerLatencySizesChosen is the sizes answerLatencySizesEnv names, in the order it names them.
func answerLatencySizesChosen(t *testing.T) []answerLatencySize {
	t.Helper()
	value := os.Getenv(answerLatencySizesEnv)
	if value == "" {
		return answerLatencySizes
	}
	var chosen []answerLatencySize
	for name := range strings.SplitSeq(value, ",") {
		at := slices.IndexFunc(answerLatencySizes, func(size answerLatencySize) bool { return size.name == strings.TrimSpace(name) })
		if at < 0 {
			t.Fatalf("%s=%q: %q is no size; the sizes are small, medium and large", answerLatencySizesEnv, value, name)
		}
		chosen = append(chosen, answerLatencySizes[at])
	}
	return chosen
}

// measureAnswersOf measures one size on a document of its own on issue DOC-<issue>: reconnects
// pages asking for the whole document, with one, two and three writers typing in turn, then
// stale pages asking from states those answers left them holding, with all three typing.
func measureAnswersOf(t *testing.T, service *Service, database *store.Store, serverURL string, issue int, size answerLatencySize, reconnects, stale int, settlements *atomic.Int64, random *rand.Rand) []answerSample {
	t.Helper()
	markdown := proseMarkdown(t, size.bytes)
	measured := pmdoc.MeasureDocument(markdown)
	artifactID := createIssueDocument(t, database, issue, markdown)
	seedServiceText(t, service, artifactID, markdown)
	writers := startLiveWriters(t, serverURL, artifactID, random)
	defer writers.stop(t)
	state := len(crdt.EncodeStateAsUpdateV1(service.srv.GetDoc(artifactID), nil))
	t.Logf("answer-latency: size=%s markdown=%dB elements=%d room-state=%dB live-writers=%d", size.name, measured.Bytes, measured.Elements, state, len(writers.peers))
	settledBefore, typedBefore := settlements.Load(), writers.keystrokes.Load()

	captureAt := make(map[int]bool, stale)
	for capture := range stale {
		captureAt[capture*reconnects/stale] = true
	}
	type staleCapture struct {
		state      []byte
		keystrokes int64
		perWriter  [3]int64
	}
	var captures []staleCapture
	var samples []answerSample
	for index := range reconnects {
		if err := writers.failure(); err != nil {
			t.Fatalf("a live writer stopped: %v", err)
		}
		active := 1 + index%len(writers.peers)
		writers.active.Store(int32(active))
		sample, built := measureOneAnswer(t, serverURL, artifactID, newDocumentCopy(), random)
		sample.size, sample.vector, sample.index, sample.writers = size.name, "empty", index, active
		logAnswerSample(t, sample)
		samples = append(samples, sample)
		if captureAt[index] {
			captured := staleCapture{state: crdt.EncodeStateAsUpdateV1(built, nil), keystrokes: writers.keystrokes.Load()}
			for writer := range writers.perWriter {
				captured.perWriter[writer] = writers.perWriter[writer].Load()
			}
			captures = append(captures, captured)
		}
		// A small room can answer faster than a writer's next keystroke, so the reconnects are
		// spaced over the live typing rather than all made in its opening burst.
		testwait.Span(t, 100*time.Millisecond, "the measurement's spacing of its reconnects over the writers' "+
			"typing and pauses, which no state, synctest.Wait or later action marks: a reconnect "+
			"timed off a keystroke would sample only the moments just after one")
	}
	writers.active.Store(int32(len(writers.peers)))
	for index, captured := range captures {
		waitFor(t, 0, "every live writer to type at least 50 keystrokes past a stale capture", func() bool {
			if writers.failure() != nil {
				return true
			}
			for writer := range writers.perWriter {
				if writers.perWriter[writer].Load()-captured.perWriter[writer] < 50 {
					return false
				}
			}
			return writers.keystrokes.Load()-captured.keystrokes >= staleKeystrokes
		})
		if err := writers.failure(); err != nil {
			t.Fatalf("a live writer stopped: %v", err)
		}
		base := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(base, captured.state, nil); err != nil {
			t.Fatalf("rebuild the page's stale document: %v", err)
		}
		waitFor(t, 0, "the room to hold updates from every writer beyond the page's stale state", func() bool {
			room, held := service.srv.GetDoc(artifactID).StateVector(), base.StateVector()
			for _, peer := range writers.peers {
				if room.Clock(peer.Doc.ClientID()) <= held.Clock(peer.Doc.ClientID()) {
					return false
				}
			}
			return true
		})
		typed := writers.keystrokes.Load() - captured.keystrokes
		sample, _ := measureOneAnswer(t, serverURL, artifactID, base, random)
		sample.size, sample.vector, sample.index, sample.writers = size.name, "stale", index, len(writers.peers)
		sample.keystrokesSinceCapture = typed
		logAnswerSample(t, sample)
		samples = append(samples, sample)
	}
	writers.stop(t)
	t.Logf("answer-latency: size=%s done: the live writers made %d keystrokes and the service ran %d settlement(s)", size.name, writers.keystrokes.Load()-typedBefore, settlements.Load()-settledBefore)
	return samples
}

// measureOneAnswer opens a page's socket to artifactID's room as the editor's provider does -
// its token, its SyncStep1 asking from base, its awareness, all at once, and its answer to the
// room's SyncStep1 - reads until the room's SyncStep2, closes the socket as a closing page does,
// and answers the sample and the document the answer leaves the page holding.
func measureOneAnswer(t *testing.T, serverURL, artifactID string, base *crdt.Doc, random *rand.Rand) (answerSample, *crdt.Doc) {
	t.Helper()
	connection, response, err := dialPage(t, serverURL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()))
	if err != nil {
		t.Fatalf("open the page's document socket: response=%v err=%v", response, err)
	}
	defer closePageSocket(connection)
	send := func(message []byte) {
		if err := connection.WriteMessage(gws.BinaryMessage, message); err != nil {
			t.Fatalf("send the room a message: %v", err)
		}
	}
	send(hocuspocusTokenMessage(artifactID, strconv.Itoa(pmdoc.SchemaVersion())))
	step1 := hocuspocusSyncMessage(artifactID, ygsync.EncodeSyncStep1(base))
	sent := time.Now()
	send(step1)
	send(awarenessMessageOf(artifactID, awarenessStates(uint64(random.Uint32()), 1, 1, `{"user":{"name":"alice"}}`)))
	var arrivals []answerArrival
	for {
		if err := connection.SetReadDeadline(time.Now().Add(answerDeadline)); err != nil {
			t.Fatalf("set the page's read deadline: %v", err)
		}
		_, message, err := connection.ReadMessage()
		at := time.Now()
		if err != nil {
			t.Fatalf("read message %d after the page's SyncStep1: %v", len(arrivals)+1, err)
		}
		frame, err := decodeRoomFrame(message)
		if err != nil {
			t.Fatalf("read message %d after the page's SyncStep1: %v", len(arrivals)+1, err)
		}
		arrivals = append(arrivals, answerArrival{at: at, frame: frame})
		if frame.tag != hocuspocusSync {
			continue
		}
		if frame.sync == ygsync.MsgSyncStep2 {
			break
		}
		if frame.sync == ygsync.MsgSyncStep1 {
			reply, err := ygsync.ApplySyncMessage(base, frame.message, nil)
			if err != nil {
				t.Fatalf("answer the room's SyncStep1: %v", err)
			}
			if reply != nil {
				send(hocuspocusSyncMessage(artifactID, reply))
			}
		}
	}
	last := len(arrivals) - 1
	run, start, built, err := answerStartIn(arrivals, base)
	if err != nil {
		t.Fatal(err)
	}
	sample := answerSample{
		first:    arrivals[start].at.Sub(sent),
		end:      arrivals[last].at.Sub(sent),
		messages: last - start + 1,
		skipped:  start - run,
	}
	for _, arrival := range arrivals[start:] {
		sample.bytes += arrival.frame.bytes
	}
	for _, arrival := range arrivals[run:start] {
		sample.skippedBytes += arrival.frame.bytes
	}
	for _, arrival := range arrivals[:start] {
		if arrival.frame.tag == hocuspocusSync && arrival.frame.sync == ygsync.MsgUpdate {
			sample.held++
		}
	}
	if marker := slices.IndexFunc(arrivals[:last], func(arrival answerArrival) bool {
		return arrival.frame.stateless == contracts.DocumentAnswerStartMessage
	}); marker >= 0 {
		if marker != start-1 {
			t.Errorf("the answer-start message is message %d after the page's SyncStep1, and the answer's first part message %d: want the part right after it", marker+1, start+1)
		}
		sample.marker = true
		sample.first = arrivals[marker].at.Sub(sent)
	}
	return sample, built
}

// answerStartIn is where the answer begins in arrivals, which end at its SyncStep2: the first
// message of the run of sync messages ending there from which the run integrates on base as an
// answer does (applyAnswerOn). It answers the run's first message too, and the document the answer
// leaves the page holding.
func answerStartIn(arrivals []answerArrival, base *crdt.Doc) (run, start int, built *crdt.Doc, err error) {
	last := len(arrivals) - 1
	run = last
	for run > 0 && arrivals[run-1].frame.tag == hocuspocusSync && arrivals[run-1].frame.sync == ygsync.MsgUpdate {
		run--
	}
	var baseState []byte
	if len(base.StateVector()) > 0 {
		baseState = crdt.EncodeStateAsUpdateV1(base, nil)
	}
	var refused []string
	for start = run; start <= last; start++ {
		doc, refusal := applyAnswerOn(baseState, arrivals[start:last+1])
		if refusal == nil {
			return run, start, doc, nil
		}
		refused = append(refused, fmt.Sprintf("from message %d: %v", start+1, refusal))
	}
	return run, -1, nil, fmt.Errorf("no run of the %d message(s) ending at the SyncStep2 integrates on the page's document as an answer does: %s", last-run+1, strings.Join(refused, "; "))
}

// applyAnswerOn applies messages, a run ending at the answer's SyncStep2, to a document holding
// base, as the page applies an answer, and fails where a message before the last parks anything.
func applyAnswerOn(base []byte, messages []answerArrival) (*crdt.Doc, error) {
	doc := newDocumentCopy()
	if base != nil {
		if err := crdt.ApplyUpdateV1(doc, base, nil); err != nil {
			return nil, fmt.Errorf("rebuild the page's document: %w", err)
		}
	}
	for index, message := range messages {
		if _, err := ygsync.ApplySyncMessage(doc, message.frame.message, nil); err != nil {
			return nil, fmt.Errorf("message %d of %d: %w", index+1, len(messages), err)
		}
		if index == len(messages)-1 {
			break
		}
		if pending := doc.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
			return nil, fmt.Errorf("message %d of %d parks %d struct(s) and %d delete range(s)", index+1, len(messages), pending.Items, pending.DeleteRanges)
		}
	}
	return doc, nil
}

// closePageSocket ends connection as a closing page does: a close frame going away, and the
// connection dropped without waiting for the room's close in answer.
func closePageSocket(connection *gws.Conn) {
	_ = connection.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseGoingAway, ""), time.Now().Add(time.Second))
	_ = connection.Close()
}

// liveWriters are three browsers connected to the document while the page reconnects, of which
// the first active type. Each keystroke is a transaction of its own, 50 to 200 ms after the one
// before, in bursts of 5 to 40 with pauses of 0.3 to 3 s between them, so that the room settles
// (DefaultSettle) where they all pause; each sends an awareness update, as an editor's cursor does.
type liveWriters struct {
	active     atomic.Int32
	keystrokes atomic.Int64
	perWriter  [3]atomic.Int64
	peers      []*docstest.Peer
	cancel     context.CancelFunc
	typing     sync.WaitGroup
	stopped    sync.Once
	mu         sync.Mutex
	failed     error
}

// startLiveWriters connects the writers to artifactID's room and starts each typing on a line of
// its own, with one of them active.
func startLiveWriters(t *testing.T, serverURL, artifactID string, random *rand.Rand) *liveWriters {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	// A writer already typing stops with the test where a later one fails to connect.
	testcleanup.Add(t, cancel)
	writers := &liveWriters{cancel: cancel}
	writers.active.Store(1)
	for number, login := range []string{"bob", "carol", "dave"} {
		peer := connectWriter(t, serverURL, artifactID, login)
		testwait.Receive(t, login+"'s copy of the document", peer.Answers)
		fragment, enter := peer.Doc.GetXmlFragment(fragmentName), typeParagraph(peer.Doc, login+": ")
		var line *crdt.YXmlText
		if _, err := peer.Send(func(txn *crdt.Transaction) { line = newWriterLine(txn, fragment, enter) }); err != nil {
			t.Fatalf("%s's first line: %v", login, err)
		}
		writers.peers = append(writers.peers, peer)
		writers.typing.Add(1)
		// Each writer draws from a source of its own, seeded here on the test's goroutine, so the
		// seed decides each writer's sequence of draws.
		go writers.typeLive(ctx, number, login, peer, line, rand.New(rand.NewPCG(random.Uint64(), random.Uint64())))
	}
	return writers
}

// newWriterLine starts a new first paragraph with enter (typeParagraph), as an Enter at the
// document's start and the typing after it do, and answers its text. Nothing else integrates
// inside txn, so fragment's first child is the paragraph enter inserted.
func newWriterLine(txn *crdt.Transaction, fragment *crdt.YXmlFragment, enter func(*crdt.Transaction)) *crdt.YXmlText {
	enter(txn)
	var line *crdt.YXmlText
	fragment.EachChild(func(_ int, paragraph crdt.XMLNode) bool {
		line = paragraph.(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
		return false
	})
	return line
}

// typeLive types on peer's line until ctx ends, while number is below the active writers: a
// letter or a space mostly, a backspace three keystrokes in forty, a new line one in forty.
func (w *liveWriters) typeLive(ctx context.Context, number int, login string, peer *docstest.Peer, line *crdt.YXmlText, random *rand.Rand) {
	defer w.typing.Done()
	fragment, enter := peer.Doc.GetXmlFragment(fragmentName), typeParagraph(peer.Doc, login+": ")
	client := uint64(peer.Doc.ClientID())
	for ctx.Err() == nil {
		if int(w.active.Load()) <= number {
			pauseUnlessDone(ctx, 20*time.Millisecond)
			continue
		}
		for range 5 + random.IntN(36) {
			if ctx.Err() != nil || int(w.active.Load()) <= number {
				break
			}
			key := random.IntN(40)
			var cursor int
			if _, err := peer.Send(func(txn *crdt.Transaction) {
				switch {
				case key == 0:
					line = newWriterLine(txn, fragment, enter)
				case key < 4 && line.Len() > 0:
					line.Delete(txn, line.Len()-1, 1)
				default:
					line.Insert(txn, line.Len(), string(writerLetters[random.IntN(len(writerLetters))]), nil)
				}
				cursor = line.Len()
			}); err != nil {
				w.fail(fmt.Errorf("%s's keystroke: %w", login, err))
				return
			}
			w.keystrokes.Add(1)
			w.perWriter[number].Add(1)
			if err := peer.SetAwareness(client, map[string]any{"user": map[string]string{"name": login}, "cursor": cursor}); err != nil {
				w.fail(fmt.Errorf("%s's awareness: %w", login, err))
				return
			}
			pauseUnlessDone(ctx, time.Duration(50+random.IntN(151))*time.Millisecond)
		}
		pauseUnlessDone(ctx, time.Duration(300+random.IntN(2701))*time.Millisecond)
	}
}

func pauseUnlessDone(ctx context.Context, span time.Duration) {
	timer := time.NewTimer(span)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (w *liveWriters) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failed == nil {
		w.failed = err
	}
}

func (w *liveWriters) failure() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

// stop ends the typing and closes the writers' sockets, once.
func (w *liveWriters) stop(t *testing.T) {
	t.Helper()
	w.stopped.Do(func() {
		w.cancel()
		w.typing.Wait()
		for _, peer := range w.peers {
			peer.Close()
		}
		if err := w.failure(); err != nil {
			t.Errorf("a live writer stopped: %v", err)
		}
	})
}

func logAnswerSample(t *testing.T, sample answerSample) {
	t.Helper()
	t.Logf("answer-latency: sample size=%s vector=%s index=%d writers=%d first_ms=%.2f end_ms=%.2f messages=%d bytes=%d held=%d skipped=%d skipped_bytes=%d marker=%t keystrokes_since_capture=%d",
		sample.size, sample.vector, sample.index, sample.writers, milliseconds(sample.first), milliseconds(sample.end),
		sample.messages, sample.bytes, sample.held, sample.skipped, sample.skippedBytes, sample.marker, sample.keystrokesSinceCapture)
}

func milliseconds(span time.Duration) float64 {
	return float64(span) / float64(time.Millisecond)
}

// latencyStats is a distribution's count, least, nearest-rank 50th, 90th and 99th percentiles,
// and most.
type latencyStats struct {
	count                      int
	least, p50, p90, p99, most time.Duration
}

func latencyStatsOf(spans []time.Duration) latencyStats {
	sorted := slices.Sorted(slices.Values(spans))
	rank := func(quantile float64) time.Duration {
		return sorted[max(int(math.Ceil(quantile*float64(len(sorted)))), 1)-1]
	}
	return latencyStats{len(sorted), sorted[0], rank(0.50), rank(0.90), rank(0.99), sorted[len(sorted)-1]}
}

func (s latencyStats) String() string {
	return fmt.Sprintf("min %8.2f p50 %8.2f p90 %8.2f p99 %8.2f max %8.2f",
		milliseconds(s.least), milliseconds(s.p50), milliseconds(s.p90), milliseconds(s.p99), milliseconds(s.most))
}

// reportAnswerLatency logs the distributions of first and end per size and vector, per size, per
// number of live writers and overall, and the largest interval the page waits.
func reportAnswerLatency(t *testing.T, sizes []string, samples []answerSample) {
	t.Helper()
	t.Logf("answer-latency: first_ms is exact with marker=true, otherwise a diagnostic candidate that can include an already-applicable live Update; end_ms is the unambiguous SyncStep2 latency and no earlier than the answer's first frame. The page waits first_ms with a marker and end_ms without one. Percentiles use nearest rank.")
	summarize := func(label string, keep func(answerSample) bool) {
		var first, end []time.Duration
		var held, messages int
		for _, sample := range samples {
			if !keep(sample) {
				continue
			}
			first, end = append(first, sample.first), append(end, sample.end)
			held, messages = max(held, sample.held), max(messages, sample.messages)
		}
		if len(first) == 0 {
			return
		}
		t.Logf("answer-latency: %-14s n=%-4d first %s | end %s | held max %d | messages max %d",
			label, len(first), latencyStatsOf(first), latencyStatsOf(end), held, messages)
	}
	for _, size := range sizes {
		for _, vector := range []string{"empty", "stale"} {
			summarize(size+" "+vector, func(sample answerSample) bool { return sample.size == size && sample.vector == vector })
		}
		summarize(size+" all", func(sample answerSample) bool { return sample.size == size })
	}
	for writers := 1; writers <= 3; writers++ {
		summarize(fmt.Sprintf("%d writer(s)", writers), func(sample answerSample) bool { return sample.writers == writers })
	}
	summarize("overall", func(answerSample) bool { return true })

	worst := slices.MaxFunc(samples, func(a, b answerSample) int { return int(answerLatencyBound(a) - answerLatencyBound(b)) })
	slowest := slices.MaxFunc(samples, func(a, b answerSample) int { return int(a.end - b.end) })
	markers := 0
	for _, sample := range samples {
		if sample.marker {
			markers++
		}
	}
	t.Logf("answer-latency: %d of %d answers began with the answer-start message; the slowest SyncStep2 came %.2f ms after its SyncStep1 (%s %s, index %d)",
		markers, len(samples), milliseconds(slowest.end), slowest.size, slowest.vector, slowest.index)
	t.Logf("answer-latency: the largest interval the page waits is %.2f ms (%s %s, index %d, marker=%t)",
		milliseconds(answerLatencyBound(worst)), worst.size, worst.vector, worst.index, worst.marker)
}

func answerLatencyBound(sample answerSample) time.Duration {
	if sample.marker {
		return sample.first
	}
	return sample.end
}
