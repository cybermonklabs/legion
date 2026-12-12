package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rules is count horizontal rules in a row, a block a walk of the live tree meets no lock at,
// unlike a run of text (YXmlText.ToDelta): seeding a document with enough of them in a row gives a
// keystroke room to land inside an unlocked walk.
func rules(count int) string { return strings.Repeat("***\n\n", count) }

// Every read of a resident room runs while the room's websocket peers write it. A walk of the live
// tree takes no lock (YXmlFragment.Children), so a read that walks it beside a peer's update reads
// that update halfway - a torn tree, or the process's death on a concurrent map read and write -
// and under -race it is a data race. Each read below runs over and over while a peer types into
// the document (typeIntoDocument), until enough of its runs have overlapped one of the peer's
// updates (overlapping), and must take the document's lock for its read or read a copy taken under
// it. A walk of the tree meets a lock at each text it reads (YXmlText.ToDelta) and none in a run of
// rules, so the document holds one long enough that a keystroke lands inside the walk. Each subtest
// has a service, a database and a room of its own, so they run side by side.
func TestReadsOfALiveDocumentRunBesideItsPeers(t *testing.T) {
	t.Parallel()
	seeded := "# Heading\n\n" + rules(200) + "before\n\nafter\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	reads := []struct {
		name string
		// read runs one read of the room and returns any error it should not have met.
		read func(ctx context.Context, service *Service, artifactID, headingID string) error
	}{
		{"GET text", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, _, err := service.TextWithToken(ctx, artifactID)
			return err
		}},
		{"GET blocks", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, err := service.Blocks(ctx, artifactID)
			return err
		}},
		{"GET text with blocks", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, _, err := service.TextWithBlocks(ctx, artifactID)
			return err
		}},
		{"GET text with token and blocks", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, _, _, err := service.TextWithTokenAndBlocks(ctx, artifactID)
			return err
		}},
		{"GET kept text", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, err := service.KeptText(ctx, artifactID, true)
			return err
		}},
		{"GET block path", func(ctx context.Context, service *Service, artifactID, headingID string) error {
			_, err := service.BlockPath(ctx, artifactID, headingID)
			return err
		}},
		{"rendered text", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, err := service.Text(ctx, artifactID)
			return err
		}},
		{"admission held tree", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, _, err := service.heldTree(ctx, artifactID)
			return err
		}},
		{"quote's block", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, err := service.BlockForQuote(ctx, artifactID, "before")
			return err
		}},
		{"suggestion kind", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, err := service.SuggestionKind(ctx, artifactID, "absent")
			return allowing(err, ErrAnchorMissing)
		}},
		{"browser mark", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, err := service.VerifyMark(ctx, artifactID, MarkComment, "absent")
			return allowing(err, ErrAnchorMissing)
		}},
		{"edit token", func(ctx context.Context, service *Service, artifactID, _ string) error {
			_, err := service.currentToken(ctx, artifactID)
			return err
		}},
		{"table edit prevalidation", func(ctx context.Context, service *Service, artifactID, headingID string) error {
			// The heading is no table, so the check refuses the operation after it has read the tree.
			_, err := service.prevalidateLiveOperations(ctx, artifactID, []model.EditOp{
				{Op: "delete_row", Block: headingID, Index: json.RawMessage("1")},
			})
			if err == nil {
				return errors.New("deleting a heading's row was not refused")
			}
			return nil
		}},
		{"block id backfill", func(ctx context.Context, service *Service, artifactID, _ string) error {
			return service.backfillBlockIDs(ctx, artifactID).Err
		}},
	}
	for _, test := range reads {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, serverURL := newPeeredService(t, seeded, clocktest.Held())
			markWaitOnFake(service)
			headingID := firstBlockID(t, service, artifactID)
			peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
			// The shared wait's context ends a read that waits on the room, as VerifyMark's wait
			// does, at the shared wait's give-up.
			ctx := testwait.Context(t)
			overlapping(t, func() bool {
				before := peerApplied(service, artifactID, peer)
				if err := test.read(ctx, service, artifactID, headingID); err != nil {
					t.Fatalf("read the live document: %v", err)
				}
				return peerApplied(service, artifactID, peer) > before
			})
		})
	}

	// A version's capture reads the room inside the Apply that holds it, between a transaction's
	// database work and the version's, so a run counts as overlapping only when the first peer's
	// update reached the room after the capture held the room (afterReadWarm), and its document
	// leads with a longer run of rules, as settlement's does. A second peer types beside the first.
	t.Run("version capture", func(t *testing.T) {
		t.Parallel()
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded, clocktest.Held())
		// The hook is set before the peers type, as settlement's are.
		var peer atomic.Value
		var held atomic.Uint64
		applied := func() uint64 {
			client, _ := peer.Load().(crdt.ClientID)
			return peerApplied(service, artifactID, client)
		}
		service.afterReadWarm = func(string) { held.Store(applied() + 1) }
		peer.Store(typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond))
		typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		ctx := context.Background()
		overlapping(t, func() bool {
			held.Store(0)
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.SnapshotVersion(joined, artifactID, alice); err != nil {
				t.Fatalf("capture a version of the live document: %v", err)
			}
			at := held.Load()
			return at > 0 && applied()+1 > at
		})
	})

	// The unrecorded-mark sweep reads inside the transaction that unmarks, which holds the
	// document's lock, so none of the peer's updates lands while it reads: rather than until its
	// runs have overlapped one, it sweeps until the room has applied sweptKeystrokes of the peer's
	// keystrokes since the first sweep.
	t.Run("unrecorded mark sweep", func(t *testing.T) {
		t.Parallel()
		service, artifactID, serverURL := newPeeredService(t, seeded, clocktest.Held())
		peer := startTypist(t, service, serverURL, artifactID)
		ctx := testwait.Context(t)
		from := peer.applied.Load()
		for swept := int64(0); swept < sweptKeystrokes; swept = peer.applied.Load() - from {
			if t.Failed() {
				t.Fatalf("the room applied %d of the %d keystrokes the sweeps run beside before the test failed", swept, sweptKeystrokes)
			}
			if ctx.Err() != nil {
				t.Fatalf("the room applied %d of the %d keystrokes the sweeps run beside by the moment the shared wait gives up", swept, sweptKeystrokes)
			}
			if err := service.unmarkExpired(artifactID, []pmdoc.MarkRef{{Type: string(MarkComment), ID: "absent"}}); err != nil {
				t.Fatalf("sweep the live document: %v", err)
			}
		}
	})

	// A published write reads the room back for the text it wrote (recordPublishedLoss), once per
	// write. One write is committed and published, then its read-back runs over and over: a whole
	// write per read would leave too few reads beside the peer's updates to meet one.
	t.Run("published edit", func(t *testing.T) {
		t.Parallel()
		service, artifactID, serverURL := newPeeredService(t, seeded, clocktest.Held())
		peer := startTypist(t, service, serverURL, artifactID)
		ctx := context.Background()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
			{Op: "insert", After: "end", Markdown: "agent\n"},
		}, alice, nil); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		write := ledger.liveWriteFor(artifactID)
		if write == nil || !write.lostVerdict || len(write.lost) != 0 {
			t.Fatalf("the published write's read-back = %+v, want nothing lost", write)
		}
		overlapping(t, func() bool {
			before := peerApplied(service, artifactID, peer.client)
			write.lostVerdict = false
			service.recordPublishedLoss(write)
			if !write.lostVerdict || len(write.lost) != 0 {
				t.Fatalf("the published write's read-back = lost %v, verdict %t; want nothing lost", write.lost, write.lostVerdict)
			}
			return peerApplied(service, artifactID, peer.client) > before
		})
	})

	// Settlement reads the room without waiting for persistence. Its peer's pauses only pace
	// the keystrokes. Only a settlement that read the room counts, overlapping when the peer's
	// update reached the room between the settlement's
	// lock and the end of its read (afterSettleLock, afterSettleRead). Its document leads with a
	// longer run of rules, since the database work around its read leaves the walk a smaller share
	// of each run. The peer deletes each paragraph it types, so settlement also meets a block its
	// read counted to stamp that is gone when it stamps.
	t.Run("settlement", func(t *testing.T) {
		t.Parallel()
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded, clocktest.Held())
		// The hooks are set before the peer types, since a settlement can run on a timer from then.
		var peer atomic.Value
		var locked, read atomic.Uint64
		applied := func() uint64 {
			client, _ := peer.Load().(crdt.ClientID)
			return peerApplied(service, artifactID, client)
		}
		service.afterSettleLock = func(string) { locked.Store(applied()) }
		service.afterSettleRead = func(string) { read.Store(applied()) }
		peer.Store(typeIntoDocument(t, service, serverURL, artifactID, 20*time.Millisecond))
		overlapping(t, func() bool {
			state := service.room(artifactID)
			state.mu.Lock()
			generation := state.roomGeneration
			state.mu.Unlock()
			read.Store(0)
			service.settleRoom(artifactID, generation)
			return read.Load() > locked.Load()
		})
	})

	// TextWithAsks on an ask-holding resident room beside a peer that inserts and deletes a second
	// ask block: each answer's asks must name exactly the ask blocks of its own markdown read back
	// with pmdoc.ParseRendering, proving the tree and rendering come from one generation.
	t.Run("TextWithAsks", func(t *testing.T) {
		t.Parallel()
		askSeed := "# Heading\n\n" + rules(200) +
			":::ask{#ask-kept urgency=\"high\" multiple=\"false\"}\n" +
			"Keep this ask?\n\n" +
			"* Yes: Keep\n" +
			"* No: Drop\n" +
			":::\n\n" +
			"after\n"
		service, artifactID, serverURL := newPeeredService(t, askSeed, clocktest.Held())
		peer := toggleAskInDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		// The shared wait's context ends a read that waits on the room at the shared wait's
		// give-up, as the reads above do.
		ctx := testwait.Context(t)
		overlapping(t, func() bool {
			before := peerApplied(service, artifactID, peer)
			answer, err := service.TextWithAsks(ctx, artifactID, true)
			if err != nil {
				t.Fatalf("TextWithAsks: %v", err)
			}
			parsed, err := pmdoc.ParseRendering(answer.Markdown)
			if err != nil {
				t.Fatalf("parse TextWithAsks markdown: %v\n%s", err, answer.Markdown)
			}
			var want []string
			pmdoc.WalkAskBlocks(parsed, func(id string) {
				want = append(want, id)
			})
			got := make([]string, len(answer.Asks))
			for index, ask := range answer.Asks {
				got[index] = ask.BlockID
			}
			if !slices.Equal(got, want) {
				t.Fatalf("TextWithAsks asks = %q, want markdown's ask blocks %q", got, want)
			}
			return peerApplied(service, artifactID, peer) > before
		})
	})

	// The room's own commit note renders the room under the write lock while another peer's
	// update can be waiting to apply: two peers type as fast as the room takes their keystrokes
	// until the room has applied observedKeystrokes of each one's.
	t.Run("update observer", func(t *testing.T) {
		t.Parallel()
		service, artifactID, serverURL := newPeeredService(t, seeded, clocktest.Held())
		peers := []*typingPeer{
			startTypist(t, service, serverURL, artifactID),
			startTypist(t, service, serverURL, artifactID),
		}
		testwait.Until(t, fmt.Sprintf("the room to apply %d of each peer's keystrokes", observedKeystrokes), func() (string, bool) {
			if t.Failed() {
				t.Fatal("a peer's typing failed before the room applied its keystrokes")
			}
			reading, done := "the room has applied keystrokes", true
			for _, peer := range peers {
				applied := peer.applied.Load()
				reading += fmt.Sprintf(" %d", applied)
				done = done && applied >= observedKeystrokes
			}
			return reading, done
		})
	})
}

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
		testwait.Returns(t, fmt.Sprintf("write %d's four cold readers to return", write), readers.Wait)
		if err := testwait.Receive(t, fmt.Sprintf("write %d's append to return", write), appended); err != nil {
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
// typing brings that evidence at whatever speed the loaded machine allows, so no bound of the
// test's own ends the runs. The loop ends with the test's failure once the test has failed, which
// is how a peer whose send failed reports it (startTypist, typeIntoDocument), and at the moment the
// shared wait gives up (testwait.Context), so a room that stopped taking the peer's updates fails
// the subtest by name rather than in the binary's timeout panic, with the margin the shared wait
// leaves for the subtest's peers to stop and their room to drain.
func overlapping(t *testing.T, read func() bool) {
	t.Helper()
	ctx := testwait.Context(t)
	runs := 0
	for overlapped := 0; overlapped < overlapsWanted; runs++ {
		if t.Failed() {
			t.Fatalf("%d of %d runs overlapped a peer's update before the test failed, want %d", overlapped, runs, overlapsWanted)
		}
		if ctx.Err() != nil {
			t.Fatalf("%d of %d runs overlapped a peer's update by the moment the shared wait gives up, want %d", overlapped, runs, overlapsWanted)
		}
		if read() {
			overlapped++
		}
	}
	t.Logf("%d runs, %d of them beside a peer's update", runs, overlapsWanted)
}

const (
	overlapsWanted = 50
	// sweptKeystrokes is how many of a peer's keystrokes the room applies beside the
	// unrecorded-mark sweeps, where a sweep cannot say whether a run met one, since it reads under
	// the lock that holds the peer's updates off.
	sweptKeystrokes = 100
	// observedKeystrokes is how many of each peer's keystrokes the room applies while its commit
	// note renders the room under the write lock beside the other peer's updates.
	observedKeystrokes = 75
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
// the URL its document websocket answers on. Each socket write ends at the test's give-up and not
// at ygo's ten seconds of the wall clock (srv.PeerWriteTimeout, the span New gives for
// Deps.PeerWriteDeadline), so a peer a loaded machine is slow to write to keeps its socket; it is
// set before the server starts, so before any socket upgrades.
// Service timers run on serviceClock; markWaitOnFake controls only the separate mark wait.
func newPeeredService(t *testing.T, markdown string, serviceClock clock.Clock) (*Service, string, string) {
	t.Helper()
	service, artifactID := newTestServiceOnClock(t, nil, serviceClock)
	service.settle = time.Hour
	service.srv.PeerWriteTimeout = socketGiveUp(t)
	seedServiceText(t, service, artifactID, markdown)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return service, artifactID, server.URL
}

// markWaitOnFake puts VerifyMark's wait for a browser's update (markTimer) on a fake clock, which
// the test moves past the wait (markWait) each time a look has missed the mark (afterMarkMiss): a
// read of a mark no browser writes then ends once it has looked and missed, rather than once
// markWait has passed on the wall clock, and a room update that came first still wakes the wait
// for another look. The hooks are read only by the test's own reads.
func markWaitOnFake(service *Service) {
	marks := clocktest.New(time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	service.markTimer = markTimerOn(marks)
	service.afterMarkMiss = func(string) { marks.Advance(service.markWait) }
}

func firstBlockID(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	blocks, err := service.Blocks(context.Background(), artifactID)
	if err != nil || len(blocks) == 0 {
		t.Fatalf("blocks = %v, %v; want the seeded heading", blocks, err)
	}
	return blocks[0].ID
}

// typists counts, per room, the peers typeKeystrokes has typing into it.
var typists sync.Map

// keystrokeRound is the round of a browser's keystrokes a typing peer writes into fragment: a
// paragraph inserted at the start, a word typed into it, the paragraph deleted, each its own
// update.
func keystrokeRound(fragment *crdt.YXmlFragment) []func(*crdt.Transaction) {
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
}

// typeIntoDocument connects a peer that writes the document as a browser's keystrokes do
// (keystrokeRound), round after round until the test ends, waiting a random time up to gap between
// updates so a read's start does not fall into step with them, and never running further ahead of
// the room than keepUp allows (runPeerRounds). It returns, once the peer has sent its first update
// and the room is resident, the peer's client id.
func typeIntoDocument(t *testing.T, service *Service, serverURL, artifactID string, gap time.Duration) crdt.ClientID {
	t.Helper()
	return runPeerRounds(t, service, serverURL, artifactID, gap, "update", keystrokeRound)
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
// the test ends (typeKeystrokes), waiting a random time up to gap between updates and staying
// within keepUp. The pause is the peer's pace only: it ends no wait of the test, and no verdict
// reads it. It returns the peer's client id once the peer has sent its first update and the room
// is resident.
func runPeerRounds(t *testing.T, service *Service, serverURL, artifactID string, gap time.Duration, label string, round func(*crdt.YXmlFragment) []func(*crdt.Transaction)) crdt.ClientID {
	t.Helper()
	peer := connectPeer(t, serverURL, artifactID, "alice")
	first := make(chan struct{})
	var wrote sync.Once
	// exited closes when the writing goroutine returns, which before the test ends it does only
	// once a send failed.
	exited := typeKeystrokes(t, service, artifactID, peer, label, round, func(stopped <-chan struct{}) bool {
		wrote.Do(func() { close(first) })
		keepUp(service, artifactID, peer.Doc, stopped)
		time.Sleep(rand.N(gap))
		return true
	})
	waitFor(t, "the peer's first "+label, func() bool {
		select {
		case <-first:
			return true
		default:
		}
		select {
		case <-exited:
			t.Fatalf("the peer stopped typing before its first %s: its send failed", label)
		default:
		}
		return false
	})
	waitFor(t, "the room to load", func() bool {
		return service.srv.GetDoc(artifactID) != nil
	})
	return peer.Doc.ClientID()
}

// typingPeer is a peer that writes the document as typeIntoDocument's does (keystrokeRound), round
// after round until the test ends, each keystroke once the room has applied the one before: after
// each keystroke it sends a sync step 1, which the room answers only once it has applied every
// message the peer sent before it, since it reads a connection's messages in turn. So the peer is
// never more than one keystroke ahead of the room, no clock paces it, and its keystrokes land at
// whatever moment of a reader's run the room applies them.
type typingPeer struct {
	// client is the peer's client id, whose clock the room's state vector holds (peerApplied).
	client crdt.ClientID
	// applied counts the keystrokes the room has answered for.
	applied atomic.Int64
}

// startTypist connects a typingPeer to artifactID's room and starts it once the room has answered
// the sync step 1 the peer sent as it connected (docstest.Dial), which it does once the room is
// resident. The writing ends as the test ends, before the peer leaves the room as every typing
// peer does (stopTyping) and before its connection closes. A send that fails, or a connection that
// ends before the room answers, fails the test without ending it, and the runs end on that failure
// (overlapping).
func startTypist(t *testing.T, service *Service, serverURL, artifactID string) *typingPeer {
	t.Helper()
	peer := connectPeer(t, serverURL, artifactID, "alice")
	testwait.Receive(t, "the room's answer to the sync step 1 the peer sent as it connected", peer.Answers)
	typist := &typingPeer{client: peer.Doc.ClientID()}
	typeKeystrokes(t, service, artifactID, peer, "keystroke", keystrokeRound, func(stopped <-chan struct{}) bool {
		if err := peer.Write(ygsync.EncodeSyncStep1(peer.Doc)); err != nil {
			t.Errorf("ask the room for what follows the peer's keystroke: %v", err)
			return false
		}
		select {
		case <-peer.Answers:
			typist.applied.Add(1)
			return true
		case <-peer.Ended:
			t.Errorf("the peer's connection ended before the room answered its keystroke")
			return false
		case <-stopped:
			return false
		}
	})
	return typist
}

// typeKeystrokes has peer, connected to artifactID's room, write the transactions round returns
// (keystrokeRound for a typing peer) on a goroutine of its own, round after round until the test
// ends, running afterSend after each update it sends: afterSend gets the channel closed as the
// test ends and answers false to stop the writing. A send that fails fails the test, naming label,
// without ending it and stops the writing. The writing ends as the test ends, before the peer
// leaves the room as every typing peer does (stopTyping) and before its connection closes. It
// returns the channel closed when the writing goroutine returns.
func typeKeystrokes(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, label string, round func(*crdt.YXmlFragment) []func(*crdt.Transaction), afterSend func(stopped <-chan struct{}) bool) <-chan struct{} {
	t.Helper()
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	stopped := make(chan struct{})
	exited := make(chan struct{})
	typing := startTyping(artifactID)
	go func() {
		defer close(exited)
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
				if !afterSend(stopped) {
					return
				}
			}
		}
	}()
	// Registered after the peer's connection, so it runs first: the writing ends, then the peer
	// leaves the room as every typing peer does (stopTyping), before the connection closes. The
	// writing goroutine returns at its next check of stopped, or once its send or its afterSend
	// returns, which the room's answer or the peer's end ends, so its exit is a fact the shared wait
	// waits for.
	testcleanup.Add(t, func() {
		close(stopped)
		testwait.Receive(t, "the typing peer's writing to stop once the test ended", exited)
		stopTyping(t, service, artifactID, peer, typing)
	})
	return exited
}

// startTyping counts a peer that starts typing into artifactID's room (typists), for stopTyping.
func startTyping(artifactID string) *atomic.Int64 {
	value, _ := typists.LoadOrStore(artifactID, new(atomic.Int64))
	typing := value.(*atomic.Int64)
	typing.Add(1)
	return typing
}

// stopTyping is a typing peer's end, run in its cleanup once it has stopped writing and before its
// connection closes: the room applies the peer's last update (awaitPeerApplied), and, once no
// other peer is typing into the room, it makes every update durable. The service's shutdown then
// has none of the peers' updates left to drain inside its budget, which a backlog of keystrokes
// would overrun. Each wait ends on its fact, its one bound the shared wait's (testwait.Context).
func stopTyping(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, typing *atomic.Int64) {
	t.Helper()
	awaitPeerApplied(t, service, artifactID, peer)
	// The room counts the updates it has not stored across all its peers (pendingUpdates), and a
	// peer still typing keeps that count above zero for as long as it types whenever the room
	// stores more slowly than it types, so only the last peer to stop waits for it.
	if typing.Add(-1) > 0 {
		return
	}
	typists.Delete(artifactID)
	ctx := testwait.Context(t)
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Errorf("wait for the peer's updates to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Errorf("wait for the peer's updates to become durable: %v", err)
	}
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
// backlog it had queued; one bounded this loosely still keeps the room busy with its updates. It
// runs on the peer's goroutine, which has no t, so it waits through the shared wait's form for a
// helper (testwait.InHelper): at that wait's give-up, 30 s before the test binary's deadline, it
// says so on stderr and returns, and the peer's cleanup fails the test by name (awaitPeerApplied).
func keepUp(service *Service, artifactID string, peer *crdt.Doc, stopped <-chan struct{}) {
	client := peer.ClientID()
	sent := peer.StateVector().Clock(client)
	state := service.room(artifactID)
	_ = testwait.InHelper("keepUp", "the room to take the typing peer's updates within its lead and backlog", func() bool {
		select {
		case <-stopped:
			return true
		default:
		}
		room := service.srv.GetDoc(artifactID)
		if room == nil {
			return true
		}
		state.mu.Lock()
		unstored := int64(state.pendingUpdates)
		state.mu.Unlock()
		unstored += state.durableAppends.Load()
		return sent <= room.StateVector().Clock(client)+typingLead && unstored <= typingBacklog
	})
}

// awaitPeerApplied waits until the room holds every update peer has made, or until peer's reader
// has stopped, and fails the test in the second case, naming what stopped it. The wait has no
// bound but the test binary's own (waitFor), so only a fact may end it: the room applying the
// updates, or the reader ending, after which nothing the peer does reaches this wait again.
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
	waitFor(t, "the room to apply the peer's last update, or the peer's reader to end", func() bool {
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

// allowing is err unless it is want, which the read is expected to meet.
func allowing(err, want error) error {
	if errors.Is(err, want) {
		return nil
	}
	return err
}
