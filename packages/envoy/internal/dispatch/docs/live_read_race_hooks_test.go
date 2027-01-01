//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReadsOfALiveDocumentRunBesideItsPeers(t *testing.T) {
	t.Parallel()
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		t.Fatal("UNKNOWN: no output directory for the live read profile")
	}
	file, err := os.Create(filepath.Join(directory, "live-read-cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		file.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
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
			}, nil, model.Actor{}, notInTransaction)
			if err == nil {
				return errors.New("deleting a heading's row was not refused")
			}
			return nil
		}},
		{"block id backfill", func(ctx context.Context, service *Service, artifactID, _ string) error {
			return allowing(service.backfillBlockIDs(ctx, artifactID).Err, errEditsOutranItemCount)
		}},
	}
	service, artifactID, serverURL := newPeeredService(t, seeded)
	service.markWait = 10 * time.Millisecond
	headingID := firstBlockID(t, service, artifactID)
	for _, test := range reads {
		t.Run(test.name, func(t *testing.T) {
			peer := typeIntoDocument(t, service, serverURL, artifactID)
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
		origin := time.Now()
		var warmed atomic.Int64
		var beforeWarm, afterWarm time.Duration
		var captures, warmHooks int
		service.afterReadWarm = func(string) {
			held.Store(applied() + 1)
			warmed.Store(time.Since(origin).Nanoseconds())
		}
		peer.Store(typeIntoDocument(t, service, serverURL, artifactID))
		typeIntoDocument(t, service, serverURL, artifactID)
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
			warmed.Store(0)
			begin := time.Since(origin)
			if _, err := service.SnapshotVersion(joined, artifactID, alice); err != nil {
				t.Fatalf("capture a version of the live document: %v", err)
			}
			end := time.Since(origin)
			captures++
			if at := time.Duration(warmed.Load()); at >= begin && at <= end {
				warmHooks++
				beforeWarm += at - begin
				afterWarm += end - at
			}
			at := held.Load()
			return at > 0 && applied()+1 > at
		})
		t.Logf("live read capture: calls=%d hooks=%d before_warm_ns=%d after_warm_ns=%d",
			captures, warmHooks, beforeWarm.Nanoseconds(), afterWarm.Nanoseconds())
	})

	t.Run("unrecorded mark sweep", func(t *testing.T) {
		peer := typeIntoDocument(t, service, serverURL, artifactID)
		for typed, ended := peerApplied(service, artifactID, peer)+200, testwait.Context(t); peerApplied(service, artifactID, peer) < typed; {
			if err := service.unmarkExpired(artifactID, []pmdoc.MarkRef{{Type: string(MarkComment), ID: "absent"}}); err != nil || ended.Err() != nil {
				t.Fatalf("sweep the live document while the peer types: %v (the test's give-up: %v)", err, ended.Err())
			}
		}
	})

	t.Run("published edit", func(t *testing.T) {
		peer := typeIntoDocument(t, service, serverURL, artifactID)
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
			service.recordPublishedLoss(write, nil)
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
		origin := time.Now()
		var atLock, atRead atomic.Int64
		var beforeLock, lockedToRead, afterRead time.Duration
		var settlements, fullHooks int
		service.afterSettleLock = func(string) {
			locked.Store(applied())
			atLock.Store(time.Since(origin).Nanoseconds())
		}
		service.afterSettleRead = func(string) {
			read.Store(applied())
			atRead.Store(time.Since(origin).Nanoseconds())
		}
		peer.Store(typeIntoDocument(t, service, serverURL, artifactID))
		overlapping(t, func() bool {
			state := service.room(artifactID)
			state.mu.Lock()
			generation := state.roomGeneration
			state.mu.Unlock()
			read.Store(0)
			atLock.Store(0)
			atRead.Store(0)
			begin := time.Since(origin)
			service.settleRoom(artifactID, generation)
			end := time.Since(origin)
			settlements++
			lock, readAt := time.Duration(atLock.Load()), time.Duration(atRead.Load())
			if begin <= lock && lock <= readAt && readAt <= end {
				fullHooks++
				beforeLock += lock - begin
				lockedToRead += readAt - lock
				afterRead += end - readAt
			}
			return read.Load() > locked.Load()
		})
		t.Logf("live read settlement: calls=%d hooks=%d before_lock_ns=%d lock_to_read_ns=%d after_read_ns=%d",
			settlements, fullHooks, beforeLock.Nanoseconds(), lockedToRead.Nanoseconds(), afterRead.Nanoseconds())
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
		peer := toggleAskInDocument(t, service, serverURL, artifactID)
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
		first := typeIntoDocument(t, service, serverURL, artifactID)
		second := typeIntoDocument(t, service, serverURL, artifactID)
		testwait.Until(t, "the room to apply 200 clocks of each peer's typing", func() (uint64, bool) {
			typed := min(peerApplied(service, artifactID, first), peerApplied(service, artifactID, second))
			return typed, typed >= 200
		})
	})
}

func toggleAskInDocument(t *testing.T, service *Service, serverURL, artifactID string) crdt.ClientID {
	t.Helper()
	return runPeerRounds(t, service, serverURL, artifactID, "ask update", func(fragment *crdt.YXmlFragment) []func(*crdt.Transaction) {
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

func allowing(err, want error) error {
	if errors.Is(err, want) {
		return nil
	}
	return err
}
