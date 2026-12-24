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

func rules(count int) string { return strings.Repeat("***\n\n", count) }

<<<<<<< ours
// Cold reads never open a room. Another task can still append while they run, advancing the
// stored stamp under cached hits and shared folds. The reader service must stay roomless and each
// read must observe one complete stored state.
||||||| base
// Every read of a resident room runs while the room's websocket peers write it. A walk of the live
// tree takes no lock (YXmlFragment.Children), so a read that walks it beside a peer's update reads
// that update halfway - a torn tree, or the process's death on a concurrent map read and write -
// and under -race it is a data race. Each read below runs over and over while a peer types into
// the document, until enough of its runs have overlapped one of the peer's updates (overlapping),
// and must take the document's lock for its read or read a copy taken under it. A walk of the tree
// meets a lock at each text it reads (YXmlText.ToDelta) and none in a run of rules, so the document
// holds one long enough that a keystroke lands inside the walk.
func TestReadsOfALiveDocumentRunBesideItsPeers(t *testing.T) {
	t.Parallel()
	seeded := "# Heading\n\n" + rules(200) + "before\n\nafter\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	reads := []struct {
		name string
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
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			_, err = service.prevalidateLiveOperations(joined, tx, artifactID, []model.EditOp{
				{Op: "delete_row", Block: headingID, Index: json.RawMessage("1")},
			}, nil, model.Actor{})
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
			service, artifactID, serverURL := newPeeredService(t, seeded)
			service.markWait = 10 * time.Millisecond
			headingID := firstBlockID(t, service, artifactID)
			peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
			ctx := context.Background()
			overlapping(t, func() bool {
				before := peerApplied(service, artifactID, peer)
				if err := test.read(ctx, service, artifactID, headingID); err != nil {
					t.Fatalf("read the live document: %v", err)
				}
				return peerApplied(service, artifactID, peer) > before
			})
		})
	}

	t.Run("version capture", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded)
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

	t.Run("unrecorded mark sweep", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); {
			if err := service.unmarkExpired(artifactID, []pmdoc.MarkRef{{Type: string(MarkComment), ID: "absent"}}); err != nil {
				t.Fatalf("sweep the live document: %v", err)
			}
		}
	})

	t.Run("published edit", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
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
			before := peerApplied(service, artifactID, peer)
			write.lostVerdict = false
			service.recordPublishedLoss(write)
			if !write.lostVerdict || len(write.lost) != 0 {
				t.Fatalf("the published write's read-back = lost %v, verdict %t; want nothing lost", write.lost, write.lostVerdict)
			}
			return peerApplied(service, artifactID, peer) > before
		})
	})

	t.Run("settlement", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded)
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

	t.Run("TextWithAsks", func(t *testing.T) {
		askSeed := "# Heading\n\n" + rules(200) +
			":::ask{#ask-kept urgency=\"high\" multiple=\"false\"}\n" +
			"Keep this ask?\n\n" +
			"* Yes: Keep\n" +
			"* No: Drop\n" +
			":::\n\n" +
			"after\n"
		service, artifactID, serverURL := newPeeredService(t, askSeed)
		peer := toggleAskInDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		ctx := context.Background()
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

	t.Run("update observer", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		time.Sleep(500 * time.Millisecond)
	})
}

// Cold reads never open a room. Another task can still append while they run, advancing the
// stored stamp under cached hits and shared folds. The reader service must stay roomless and each
// read must observe one complete stored state.
=======
func TestReadsOfALiveDocumentRunBesideItsPeers(t *testing.T) {
	t.Parallel()
	seeded := "# Heading\n\n" + rules(200) + "before\n\nafter\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	reads := []struct {
		name string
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
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			_, err = service.prevalidateLiveOperations(joined, tx, artifactID, []model.EditOp{
				{Op: "delete_row", Block: headingID, Index: json.RawMessage("1")},
			}, nil, model.Actor{})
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
			service, artifactID, serverURL := newPeeredService(t, seeded)
			service.markWait = 10 * time.Millisecond
			headingID := firstBlockID(t, service, artifactID)
			peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
			ctx := context.Background()
			overlapping(t, func() bool {
				before := peerApplied(service, artifactID, peer)
				if err := test.read(ctx, service, artifactID, headingID); err != nil {
					t.Fatalf("read the live document: %v", err)
				}
				return peerApplied(service, artifactID, peer) > before
			})
		})
	}

	t.Run("version capture", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded)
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

	t.Run("unrecorded mark sweep", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		for typed, ended := peerApplied(service, artifactID, peer)+200, testwait.Context(t); peerApplied(service, artifactID, peer) < typed; {
			if err := service.unmarkExpired(artifactID, []pmdoc.MarkRef{{Type: string(MarkComment), ID: "absent"}}); err != nil || ended.Err() != nil {
				t.Fatalf("sweep the live document while the peer types: %v (the test's give-up: %v)", err, ended.Err())
			}
		}
	})

	t.Run("published edit", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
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
			before := peerApplied(service, artifactID, peer)
			write.lostVerdict = false
			service.recordPublishedLoss(write)
			if !write.lostVerdict || len(write.lost) != 0 {
				t.Fatalf("the published write's read-back = lost %v, verdict %t; want nothing lost", write.lost, write.lostVerdict)
			}
			return peerApplied(service, artifactID, peer) > before
		})
	})

	t.Run("settlement", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded)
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

	t.Run("TextWithAsks", func(t *testing.T) {
		askSeed := "# Heading\n\n" + rules(200) +
			":::ask{#ask-kept urgency=\"high\" multiple=\"false\"}\n" +
			"Keep this ask?\n\n" +
			"* Yes: Keep\n" +
			"* No: Drop\n" +
			":::\n\n" +
			"after\n"
		service, artifactID, serverURL := newPeeredService(t, askSeed)
		peer := toggleAskInDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		ctx := context.Background()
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

	t.Run("update observer", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		first := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		second := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		testwait.Until(t, "the room to apply 200 clocks of each peer's typing", func() (uint64, bool) {
			typed := min(peerApplied(service, artifactID, first), peerApplied(service, artifactID, second))
			return typed, typed >= 200
		})
	})
}

>>>>>>> theirs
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
	overlapMargin  = 90 * time.Second
)

func peerApplied(service *Service, artifactID string, peer crdt.ClientID) uint64 {
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		return 0
	}
	return room.StateVector().Clock(peer)
}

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

var typists sync.Map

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
	testcleanup.Add(t, func() {
		close(stopped)
		done.Wait()
		awaitPeerApplied(t, service, artifactID, peer)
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

const (
	typingLead    = 16
	typingBacklog = 16
)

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
