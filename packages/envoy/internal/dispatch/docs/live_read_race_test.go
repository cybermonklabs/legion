package docs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rules is count horizontal rules in a row, a block a walk of the live tree meets no lock at,
// unlike a run of text (YXmlText.ToDelta): seeding a document with enough of them in a row gives a
// keystroke room to land inside an unlocked walk.
func rules(count int) string { return strings.Repeat("***\n\n", count) }

// Cold reads never open a room. Another task can still append while they run, advancing the
// stored stamp under cached hits and shared folds. The reader service must stay roomless and each
// read must observe one complete stored state.
func TestColdReadsRunBesideStoredWrites(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	versioned := NewPgVersioned(database)
	reader := newReadCacheService(t, database, versioned)
	seedServiceText(t, reader, artifactID, "# Heading\n\nwrite 0\n")
	headingID := firstBlockID(t, reader, artifactID)
	if reader.srv.GetDoc(artifactID) != nil {
		t.Fatal("seeding and the first cold read made the reader's room resident")
	}

	loaded, err := versioned.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load writer state: %v", err)
	}
	writer := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(writer, loaded.Update, nil); err != nil {
		t.Fatalf("open writer state: %v", err)
	}
	texts := paragraphTexts(writer)
	if len(texts) == 0 {
		t.Fatal("writer document has no paragraph")
	}

	const writes = 20
	var readCount atomic.Int64
	errs := make(chan error, writes*4)
	for write := 1; write <= writes; write++ {
		before := writer.StateVector()
		text := texts[0]
		previous := text.ToString()
		value := fmt.Sprintf("write %d", write)
		writer.Transact(func(txn *crdt.Transaction) {
			text.Delete(txn, 0, len(previous))
			text.Insert(txn, 0, value, nil)
		})
		update := crdt.EncodeStateAsUpdateV1(writer, before)
		appended := make(chan error, 1)
		go func() {
			_, err := versioned.AppendUpdate(context.Background(), artifactID, update)
			appended <- err
		}()

		var readers sync.WaitGroup
		for range 4 {
			readers.Add(1)
			go func() {
				defer readers.Done()
				markdown, _, err := reader.TextWithToken(context.Background(), artifactID)
				if err == nil && !strings.HasPrefix(markdown, "# Heading\n\nwrite ") {
					err = fmt.Errorf("text = %q, want one complete written state", markdown)
				}
				if err == nil {
					blocks, blockErr := reader.Blocks(context.Background(), artifactID)
					if blockErr != nil {
						err = blockErr
					} else if len(blocks) == 0 || blocks[0].ID != headingID {
						err = fmt.Errorf("blocks = %#v, want heading %q", blocks, headingID)
					} else {
						// The slice a reader owns must not race another reader's cached entry.
						blocks[0].References.Comments++
						_, err = reader.BlockPath(context.Background(), artifactID, headingID)
					}
				}
				if err == nil {
					_, err = reader.Text(context.Background(), artifactID)
				}
				if err != nil {
					errs <- err
					return
				}
				readCount.Add(1)
			}()
		}
		readers.Wait()
		if err := <-appended; err != nil {
			t.Fatalf("append write %d: %v", write, err)
		}
	}
	select {
	case err := <-errs:
		t.Fatalf("cold read beside stored write: %v", err)
	default:
	}
	if got := readCount.Load(); got == 0 {
		t.Fatal("cold readers completed no reads")
	}
	if reader.srv.GetDoc(artifactID) != nil {
		t.Fatal("cold readers loaded the document room")
	}
	want := fmt.Sprintf("# Heading\n\nwrite %d\n", writes)
	if text, err := reader.Text(context.Background(), artifactID); err != nil || text != want {
		t.Fatalf("final cold read = %q (%v), want %q", text, err, want)
	}
}

// overlapping runs read until overlapsWanted runs have met a peer's update. A peer that keeps
// typing brings that evidence at whatever speed the loaded machine allows, so no fixed time bounds
// it. The loop ends with the test's failure once the test has failed, which is how a typing peer
// whose send failed reports it (typeIntoDocument), and once the test binary's deadline is within
// overlapMargin (testwait.Remaining), so a room that stopped taking the peer's updates fails the
// subtest by name rather than in the binary's timeout panic. A deadline that leaves no more than
// overlapMargin to begin with fails once, by name, before the loop, saying whether the -timeout was
// too short or the tests before used it up.
func overlapping(t *testing.T, read func() bool) {
	t.Helper()
	deadline := time.Now().Add(testwait.Remaining(t, overlapMargin))
	runs := 0
	for overlapped := 0; overlapped < overlapsWanted; runs++ {
		if t.Failed() {
			t.Fatalf("%d of %d runs overlapped a peer's update before the test failed, want %d", overlapped, runs, overlapsWanted)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d runs overlapped a peer's update with %s left before the test binary's deadline, want %d", overlapped, runs, overlapMargin, overlapsWanted)
		}
		if read() {
			overlapped++
		}
	}
	t.Logf("%d runs, %d of them beside a peer's update", runs, overlapsWanted)
}

const (
	overlapsWanted = 50
	// overlapMargin is what overlapping leaves of the test binary's deadline: time for the
	// subtest's typing peers to stop and their room to drain, which typeIntoDocument's cleanup
	// waits for at each step, so the failure is reported before the timeout panics.
	overlapMargin = 90 * time.Second
)

// peerApplied is how much of peer's typing the room has applied: its clock for the peer.
func peerApplied(service *Service, artifactID string, peer crdt.ClientID) uint64 {
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		return 0
	}
	return room.StateVector().Clock(peer)
}

// newPeeredService is a document service holding markdown, with settlement left to the test, and
// the URL its document websocket answers on.
func newPeeredService(t *testing.T, markdown string) (*Service, string, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return service, artifactID, server.URL
}

func firstBlockID(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	blocks, err := service.Blocks(context.Background(), artifactID)
	if err != nil || len(blocks) == 0 {
		t.Fatalf("blocks = %v, %v; want the seeded heading", blocks, err)
	}
	return blocks[0].ID
}

// typists counts, per room, the peers typeIntoDocument has typing into it.
var typists sync.Map

// typeIntoDocument connects a peer that writes the document as a browser's keystrokes do - a
// paragraph inserted at the start, a word typed into it, the paragraph deleted, each its own
// update - round after round until the test ends, waiting a random time up to gap between
// updates so a read's start does not fall into step with them, and never running further ahead of
// the room than keepUp allows. It returns, once the peer has sent its first update and the room is
// resident, the peer's client id.
func typeIntoDocument(t *testing.T, service *Service, serverURL, artifactID string, gap time.Duration) crdt.ClientID {
	t.Helper()
	return runPeerRounds(t, service, serverURL, artifactID, gap, "update", func(fragment *crdt.YXmlFragment) []func(*crdt.Transaction) {
		var paragraph *crdt.YXmlElement
		var run *crdt.YXmlText
		return []func(*crdt.Transaction){
			func(txn *crdt.Transaction) {
				paragraph = crdt.NewYXmlElement("paragraph")
				fragment.InsertElement(txn, 0, paragraph)
				run = crdt.NewYXmlText()
				paragraph.InsertText(txn, 0, run)
			},
			func(txn *crdt.Transaction) { run.Insert(txn, 0, "typed", nil) },
			// The room's own blocks reach the peer too, so it deletes its paragraph where it
			// stands rather than whatever block comes first.
			func(txn *crdt.Transaction) {
				for index, child := range fragment.Children() {
					if any(child) == any(paragraph) {
						fragment.Delete(txn, index, 1)
						return
					}
				}
			},
		}
	})
}

// toggleAskInDocument connects a peer that repeatedly inserts and deletes a second ask block at
// the start of the fragment, beside reads of TextWithAsks.
func toggleAskInDocument(t *testing.T, service *Service, serverURL, artifactID string, gap time.Duration) crdt.ClientID {
	t.Helper()
	return runPeerRounds(t, service, serverURL, artifactID, gap, "ask update", func(fragment *crdt.YXmlFragment) []func(*crdt.Transaction) {
		var ask *crdt.YXmlElement
		return []func(*crdt.Transaction){
			func(txn *crdt.Transaction) {
				ask = crdt.NewYXmlElement("ask")
				fragment.InsertElement(txn, 0, ask)
				ask.SetAttribute(txn, pmdoc.BlockIDAttr, "ask-peer")
				ask.SetAttribute(txn, "urgency", "med")
				ask.SetAttributeValue(txn, "multiple", false)
				question := crdt.NewYXmlElement("paragraph")
				ask.InsertElement(txn, 0, question)
				text := crdt.NewYXmlText()
				question.InsertText(txn, 0, text)
				text.Insert(txn, 0, "Peer ask?", nil)
			},
			func(txn *crdt.Transaction) {
				for index, child := range fragment.Children() {
					if any(child) == any(ask) {
						fragment.Delete(txn, index, 1)
						return
					}
				}
			},
		}
	})
}

// runPeerRounds connects a peer that runs the transactions round returns, round after round until
// the test ends, waiting a random time up to gap between updates and staying within keepUp. It
// returns the peer's client id once the peer has sent its first update and the room is resident.
func runPeerRounds(t *testing.T, service *Service, serverURL, artifactID string, gap time.Duration, label string, round func(*crdt.YXmlFragment) []func(*crdt.Transaction)) crdt.ClientID {
	t.Helper()
	peer := connectWriter(t, serverURL, artifactID, "alice")
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	stopped := make(chan struct{})
	first, ended := make(chan struct{}), make(chan struct{})
	var wrote sync.Once
	var done sync.WaitGroup
	value, _ := typists.LoadOrStore(artifactID, new(atomic.Int64))
	typing := value.(*atomic.Int64)
	typing.Add(1)
	done.Go(func() {
		defer close(ended)
		for {
			for _, change := range round(fragment) {
				select {
				case <-stopped:
					return
				default:
				}
				update := docspeer.Transact(peer.Doc, change)
				if update == nil {
					continue
				}
				if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
					t.Errorf("send peer %s: %v", label, err)
					return
				}
				wrote.Do(func() { close(first) })
				keepUp(service, artifactID, peer.Doc, stopped)
				time.Sleep(rand.N(gap))
			}
		}
	})
	// Registered after the peer's connection, so it runs first: the writing ends, the room applies
	// the peer's last update, and, once no other peer is typing into the room, it makes every
	// update durable, before the connection closes. The service's shutdown then has none of the
	// peers' updates left to drain inside its budget, which a backlog of keystrokes would overrun.
	testcleanup.Add(t, func() {
		close(stopped)
		done.Wait()
		awaitPeerApplied(t, service, artifactID, peer)
		// The room counts the updates it has not stored across all its peers (pendingUpdates), and
		// a peer still typing keeps that count above zero for as long as it types whenever the
		// room stores more slowly than it types, so only the last peer to stop waits for it.
		if typing.Add(-1) > 0 {
			return
		}
		typists.Delete(artifactID)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
			t.Errorf("wait for the peer's updates to reach persistence: %v", err)
		}
		if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
			t.Errorf("wait for the peer's updates to become durable: %v", err)
		}
	})
	select {
	case <-first:
	case <-ended:
		t.Fatalf("the peer stopped writing before it sent a %s", label)
	case <-testwait.Context(t).Done():
		t.Fatalf("the peer sent no %s by the test's give-up", label)
	}
	waitFor(t, 10*time.Second, "the room to load", func() bool {
		return service.srv.GetDoc(artifactID) != nil
	})
	return peer.Doc.ClientID()
}

// A typing peer runs at most typingLead clocks of its own ahead of what the room has applied, and
// leaves the room at most typingBacklog updates it has not stored (keepUp).
const (
	typingLead    = 16
	typingBacklog = 16
)

// keepUp waits while the peer runs further ahead of the room than typingLead and typingBacklog
// allow, or until it stops typing. A peer that sent as fast as it could outran the room on a
// loaded machine, under -race or not, and the test's end then waited past its deadline for the
// backlog it had queued; one bounded this loosely still keeps the room busy with its updates.
func keepUp(service *Service, artifactID string, peer *crdt.Doc, stopped <-chan struct{}) {
	client := peer.ClientID()
	sent := peer.StateVector().Clock(client)
	state := service.room(artifactID)
	for {
		room := service.srv.GetDoc(artifactID)
		if room == nil {
			return
		}
		state.mu.Lock()
		unstored := int64(state.pendingUpdates)
		state.mu.Unlock()
		unstored += state.durableAppends.Load()
		if sent <= room.StateVector().Clock(client)+typingLead && unstored <= typingBacklog {
			return
		}
		select {
		case <-stopped:
			return
		case <-time.After(100 * time.Microsecond):
		}
	}
}

// awaitPeerApplied waits until the room has applied and counted for the store every update peer
// has made, or until peer's reader has stopped, and fails the test in the second case, naming what
// stopped it. The wait has no bound but the test binary's own (waitFor), so only a fact may end
// it: the room applying the updates, or the reader ending, after which nothing the peer does
// reaches this wait again.
// Waiting for the first fact alone holds a soak whose peer the server has closed until the
// binary's deadline: a planted close did so at 150.03 s under -timeout 3m, and under CI's 60m it
// would hold the leg for most of an hour. In job 140239891619, before waitFor lost its span, the
// same close cost two 30 s waits (TestStoredOrderSoak: two peers' writes failed with a broken
// pipe). The reader's end is asked first, and an absent room is no answer: the room is gone only
// once its sockets are, so its absence leaves the wait to the peer's end rather than passing a
// peer whose update never landed.
func awaitPeerApplied(t *testing.T, service *Service, artifactID string, peer *docstest.Peer) {
	t.Helper()
	client := peer.Doc.ClientID()
	sent := peer.Doc.StateVector().Clock(client)
	held := func() (clock uint64, present bool) {
		room := service.srv.GetDoc(artifactID)
		if room == nil {
			return 0, false
		}
		return room.StateVector().Clock(client), true
	}
	ended := false
	waitFor(t, 0, "the room to apply the peer's last update, or the peer's reader to end", func() bool {
		select {
		case <-peer.Ended:
			ended = true
			return true
		default:
		}
		clock, present := held()
		return present && clock >= sent
	})
	if !ended {
		// The clock does not move for a deletion, and the room renders an update before its
		// observers have counted it for the store, which the caller's wait for the room's appends
		// reads (ygo fires observers once the commit has released the document). The room takes
		// the peer's messages one at a time, applying each and running its observers before it
		// reads the next, so its answer to an ask sent after the peer's last update is the fact;
		// an ask that cannot be sent, or a reader that ends first, leaves the clock read above.
		for drained := false; !drained; {
			select {
			case <-peer.Answers:
			default:
				drained = true
			}
		}
		if err := peer.AskForDocument(); err != nil {
			return
		}
		waitFor(t, 0, "the room to answer the peer's ask sent after its last update, or the peer's reader to end", func() bool {
			select {
			case <-peer.Answers:
				return true
			case <-peer.Ended:
				return true
			default:
				return false
			}
		})
		return
	}
	// An update the room applied as the reader ended still counts.
	clock, present := held()
	if present && clock >= sent {
		return
	}
	room := fmt.Sprintf("the room holds clock %d of the peer's %d", clock, sent)
	if !present {
		room = fmt.Sprintf("the room is gone, and the peer had made clock %d", sent)
	}
	if gaveUp, err := peer.ReaderGaveUp(); gaveUp {
		t.Errorf("the peer's reader stopped at %s with its socket still open, before the room applied its last update: %v; %s",
			peer.EndedAt().Format(time.RFC3339Nano), err, room)
		return
	}
	dropped, readErr := peer.DroppedWithoutCloseFrame()
	t.Errorf("the peer's connection ended at %s before the room applied its last update: %s; close frame %d, close code %d, dropped without a close frame %t, read error: %v",
		peer.EndedAt().Format(time.RFC3339Nano), room, peer.CloseFrame(), peer.CloseCode(), dropped, readErr)
}
