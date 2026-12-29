//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each path runs until overlapsWanted of its runs overlapped a peer's update. Under the race
// detector, which slows every read and keystroke several times, each path stops at 5 such runs:
// each still reads beside the peer's write, so the detector sees both. The plain build
// (docs_norace_full_size_test) holds each path to overlapsWanted and runs the paths side by side:
// one after another they took about 40 s on 4 CPUs.
func TestReadsOfALiveDocumentRunBesideItsPeers(t *testing.T) {
	t.Parallel()
	overlaps := overlapsWanted
	if raceEnabled {
		overlaps = 5
	}
	sideBySide := func(t *testing.T) {
		if !raceEnabled {
			t.Parallel()
		}
	}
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
			sideBySide(t)
			service, artifactID, serverURL := newPeeredService(t, seeded)
			service.markWait = 10 * time.Millisecond
			headingID := firstBlockID(t, service, artifactID)
			peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
			ctx := context.Background()
			overlappingAtLeast(t, overlaps, func() bool {
				before := peerApplied(service, artifactID, peer)
				if err := test.read(ctx, service, artifactID, headingID); err != nil {
					t.Fatalf("read the live document: %v", err)
				}
				return peerApplied(service, artifactID, peer) > before
			})
		})
	}

	t.Run("version capture", func(t *testing.T) {
		sideBySide(t)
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
		overlappingAtLeast(t, overlaps, func() bool {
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
		sideBySide(t)
		service, artifactID, serverURL := newPeeredService(t, seeded)
		peer := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		// The first sweep runs whatever the peer's progress, so the case sweeps the live document at
		// least once while the peer types, even if this goroutine pauses beside its siblings before
		// its first check; then it sweeps until the peer has typed 200 clocks more.
		ended := testwait.Context(t)
		for typed, swept := peerApplied(service, artifactID, peer)+200, false; !swept || peerApplied(service, artifactID, peer) < typed; swept = true {
			if err := service.unmarkExpired(artifactID, []pmdoc.MarkRef{{Type: string(MarkComment), ID: "absent"}}); err != nil || ended.Err() != nil {
				t.Fatalf("sweep the live document while the peer types: %v (the test's give-up: %v)", err, ended.Err())
			}
		}
	})

	t.Run("published edit", func(t *testing.T) {
		sideBySide(t)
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
		overlappingAtLeast(t, overlaps, func() bool {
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
		sideBySide(t)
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
		overlappingAtLeast(t, overlaps, func() bool {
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
		sideBySide(t)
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
		overlappingAtLeast(t, overlaps, func() bool {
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
		sideBySide(t)
		service, artifactID, serverURL := newPeeredService(t, seeded)
		first := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		second := typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		testwait.Until(t, "the room to apply 200 clocks of each peer's typing", func() (uint64, bool) {
			typed := min(peerApplied(service, artifactID, first), peerApplied(service, artifactID, second))
			return typed, typed >= 200
		})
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

func allowing(err, want error) error {
	if errors.Is(err, want) {
		return nil
	}
	return err
}
