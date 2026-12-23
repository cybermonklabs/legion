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
)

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
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			// The heading is no table, so the check refuses the operation after it has read the tree.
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

	// A version's capture reads the room inside the Apply that holds it, between a transaction's
	// database work and the version's, so a run counts as overlapping only when the first peer's
	// update reached the room after the capture held the room (afterReadWarm), and its document
	// leads with a longer run of rules, as settlement's does. A second peer types beside the first.
	t.Run("version capture", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded)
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
	// document's lock, so none of the peer's updates lands while it reads: it runs for a fixed time
	// rather than until its runs have overlapped one.
	t.Run("unrecorded mark sweep", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); {
			if err := service.unmarkExpired(artifactID, []pmdoc.MarkRef{{Type: string(MarkComment), ID: "absent"}}); err != nil {
				t.Fatalf("sweep the live document: %v", err)
			}
		}
	})

	// A published write reads the room back for the text it wrote (recordPublishedLoss), once per
	// write. One write is committed and published, then its read-back runs over and over: a whole
	// write per read would leave too few reads beside the peer's updates to meet one.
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

	// Settlement reads the room only once every update it has seen is durable, so it runs beside a
	// peer that pauses between keystrokes long enough for that, and only a settlement that read the
	// room counts, overlapping when the peer's update reached the room between the settlement's
	// lock and the end of its read (afterSettleLock, afterSettleRead). Its document leads with a
	// longer run of rules, since the database work around its read leaves the walk a smaller share
	// of each run. The peer deletes each paragraph it types, so settlement also meets a block its
	// read counted to stamp that is gone when it stamps.
	t.Run("settlement", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, rules(2_000)+seeded)
		// The hooks are set before the peer types, since a settlement can run on a timer from then.
		var peer atomic.Value
		var locked, read atomic.Uint64
		applied := func() uint64 {
			client, _ := peer.Load().(crdt.ClientID)
			return peerApplied(service, artifactID, client)
		}
		service.settleSeams.afterSettleLock = func(string) { locked.Store(applied()) }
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

	// The room's own commit note renders the room under the write lock while another peer's
	// update can be waiting to apply.
	t.Run("update observer", func(t *testing.T) {
		service, artifactID, serverURL := newPeeredService(t, seeded)
		typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		typeIntoDocument(t, service, serverURL, artifactID, 2*time.Millisecond)
		time.Sleep(500 * time.Millisecond)
	})
}

// allowing is err unless it is want, which the read is expected to meet.
func allowing(err, want error) error {
	if errors.Is(err, want) {
		return nil
	}
	return err
}
