//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startWork(t *testing.T, work func()) (id uint64, ended <-chan struct{}) {
	t.Helper()
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		work()
	}()
	return testwait.Receive(t, "the work's goroutine to start", ids), done
}

func repairLetGoFirst(t *testing.T, instance *roomInstance, failing uint64, fail func()) bool {
	t.Helper()
	instance.unstoredMu.Lock()
	unlock := sync.OnceFunc(instance.unstoredMu.Unlock)
	testcleanup.Add(t, unlock)
	if open := len(instance.delivery.repairs); open != 1 {
		t.Fatalf("the instance holds %d open repairs, want one", open)
	}
	repair := instance.delivery.repairs[0].slot

	fail()
	testwait.Until(t, "the failure to wait for the instance's lock", func() (string, bool) {
		trace, _ := goroutinetest.Trace(failing)
		return trace, strings.Contains(trace, "sync.Mutex.Lock") && strings.Contains(trace, "(*roomInstance).failDelivery")
	})
	defer unlock()
	select {
	case <-repair.ready:
		return true
	default:
		return false
	}
}

func carriedAfter(text string, stored ...string) frameRule {
	return frameRule{text: text, stored: stored}
}

func (f *heldFrames) syncMessages() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.received)
}

func (f *heldFrames) carriedDeletionOf(client crdt.ClientID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, message := range f.received {
		ids, err := crdt.ContentIDsFromUpdateV1(message.update)
		if err != nil {
			return false, err
		}
		if slices.Contains(ids.Deletes.Clients(), client) {
			return true, nil
		}
	}
	return false, nil
}

func requireClosedWith(t *testing.T, frames *heldFrames, who string, code int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to close %s", who), func() (string, bool) {
		ended := frames.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
	var closed *gws.CloseError
	if ended := frames.end(); !errors.As(ended, &closed) || closed.Code != code {
		t.Fatalf("%s ended with %v, want a close with %d", who, ended, code)
	}
}

func (r *storeHoldRig) closeEverySocket(cause error) {
	admissions := &r.service.schemaAdmissions
	admissions.mu.Lock()
	defer admissions.mu.Unlock()
	for admission := range admissions.sockets {
		if admission.key.room == r.artifactID {
			admission.closeForStore(cause)
		}
	}
}

func requireEnded(t *testing.T, frames *heldFrames, who string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to end %s", who), func() (string, bool) {
		ended := frames.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
}

func requireNoneSaw(t *testing.T, readers map[string]*heldFrames, text, why string) {
	t.Helper()
	for who, frames := range readers {
		if frames.saw(text) {
			t.Fatalf("no frame holds an edit that doc_updates lacks: %s received %q, %s", who, text, why)
		}
	}
}

func (r *storeHoldRig) queuedRepair(t *testing.T) []byte {
	t.Helper()
	var repair []byte
	testwait.Until(t, "the repair to be queued on the room", func() (string, bool) {
		state := r.service.lockExistingState(r.artifactID)
		if state == nil {
			return "the service holds no record of the room", false
		}
		defer r.service.unlockState(r.artifactID, state)
		for _, class := range state.updateClasses {
			if !class.durable {
				repair = bytes.Clone(class.update)
				return "the room queues the repair", true
			}
		}
		return fmt.Sprintf("the room queues %d updates, none of them a repair", len(state.updateClasses)), false
	})
	return repair
}

func appendedParagraph(t *testing.T, text string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(text + "\n")
	if err != nil {
		t.Fatalf("parse the appended paragraph: %v", err)
	}
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

func applyInRoom(service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) error {
	var editErr error
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := pmdoc.Read(fragment)
		if err != nil {
			editErr = err
			return
		}
		want := edit(tree)
		transact(func(txn *crdt.Transaction) { editErr = pmdoc.Update(txn, fragment, want) })
	})
	return errors.Join(err, editErr)
}

func pingAnswered(t *testing.T, connection *gws.Conn, artifactID, what string) {
	t.Helper()
	writeHocuspocusFrame(t, connection, artifactID, hocuspocusPing, nil)
	if err := connection.SetReadDeadline(socketDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			continue
		}
		tag, err := decoder.ReadVarUint()
		if err != nil {
			continue
		}
		switch tag {
		case hocuspocusPong:
			return
		case hocuspocusSyncStatus:
			if status, err := decoder.ReadVarUint(); err == nil && status == 1 {
				t.Fatalf("the writer's receipt came while the store was held: its edit was answered 1 before doc_updates held it")
			}
		}
	}
}

func nextSyncStatus(t *testing.T, connection *gws.Conn) uint64 {
	t.Helper()
	if err := connection.SetReadDeadline(socketDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("read the writer's receipt: %v", err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			continue
		}
		if tag, err := decoder.ReadVarUint(); err != nil || tag != hocuspocusSyncStatus {
			continue
		}
		status, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatalf("read the writer's receipt: %v", err)
		}
		return status
	}
}

func TestNoSocketReceivesAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write func(t *testing.T, rig *storeHoldRig, writer *gws.Conn)
	}{
		{
			name: "the relay of a peer's update",
			write: func(t *testing.T, rig *storeHoldRig, writer *gws.Conn) {
				sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
			},
		},
		{
			name: "the fan-out of Apply",
			write: func(t *testing.T, rig *storeHoldRig, _ *gws.Conn) {
				if err := applyInRoom(rig.service, rig.artifactID, appendedParagraph(t, heldEdit)); err != nil {
					t.Fatalf("apply the edit through Server.Apply: %v", err)
				}
			},
		},
		{
			name: "an injected update",
			write: func(t *testing.T, rig *storeHoldRig, _ *gws.Conn) {
				injected := cluster.Inbound{Room: rig.artifactID, Kind: cluster.KindSync, Data: typedParagraph(t, heldEdit)}
				if err := rig.service.srv.Inject(context.Background(), injected); err != nil {
					t.Fatalf("inject the update: %v", err)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			writer := rig.writerSocket(t)
			readers := rig.watchedReaders(t, anEdit(heldEdit))

			rig.holdTheStore(t)
			row.write(t, rig, writer)
			rig.roomHoldsUnstored(t, heldEdit)
			rig.everySentThrough(t, readers)
			requireNoEarlyFrame(t, "the room took an edit the store cannot take", readers)

			rig.releaseTheStore(t)
			awaitEveryReader(t, readers, heldEdit)
			requireNoEarlyFrame(t, "the store took the edit", readers)
		})
	}

	t.Run("the writer's receipt waits for the store and its read loop is never blocked", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered while its receipt waits for the held store")
		rig.roomHoldsUnstored(t, heldEdit)
		rig.everySentThrough(t, readers)
		requireNoEarlyFrame(t, "the writer's Ping was answered", readers)

		rig.releaseTheStore(t)
		if status := nextSyncStatus(t, writer); status != 1 {
			t.Fatalf("the writer's edit was answered %d once the store took it, want 1", status)
		}
		awaitEveryReader(t, readers, heldEdit)
		requireNoEarlyFrame(t, "the store took the edit", readers)
	})

	t.Run("the answer to a SyncStep1", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)

		askers := map[string]*heldFrames{}
		for _, capable := range []bool{false, true} {
			who := fmt.Sprintf("the asking socket (capability %t)", capable)
			asking := rig.readerSocket(t, capable)
			askers[who] = rig.watch(who, asking, anEdit(heldEdit))
			sendSyncStep1(t, asking, rig.artifactID)
			rig.sentThrough(t, asking, askers[who], who)
		}
		requireNoEarlyFrame(t, "a socket asked for the document while the store could not take an edit the room holds", askers)

		rig.releaseTheStore(t)
		awaitEveryReader(t, askers, heldEdit)
		requireNoEarlyFrame(t, "the store took the edit", askers)
	})

	t.Run("the answer to a SyncStep1 while a deletion the room parked waits for its store", func(t *testing.T) {
		t.Parallel()
		const deleter = crdt.ClientID(9)
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
		sendUpdate(t, writer, rig.artifactID, parkedDeletion(deleter))
		rig.awaitParkedTaken(t, 1)
		if pending := rig.service.srv.GetDoc(rig.artifactID).PendingStats(); pending.DeleteRanges == 0 || pending.Guarded != 0 {
			t.Fatalf("the room parks %+v, want the deletion parked as ordinary bytes, so nothing here is tested", pending)
		}

		askers := map[string]*heldFrames{}
		for _, capable := range []bool{false, true} {
			who := fmt.Sprintf("the asking socket (capability %t)", capable)
			asking := rig.readerSocket(t, capable)
			askers[who] = rig.watch(who, asking)
			sendSyncStep1(t, asking, rig.artifactID)
			rig.sentThrough(t, asking, askers[who], who)
		}
		if held, err := rig.storeHoldsDeletionOf(deleter); err != nil || held {
			t.Fatalf("doc_updates holds the parked deletion (%v) while its append is held, so the row tests nothing", err)
		}
		for who, frames := range askers {
			if carried, err := frames.carriedDeletionOf(deleter); err != nil || carried {
				t.Fatalf("no frame holds an edit that doc_updates lacks: %s received the deletion the room parked while its append was held (%v)", who, err)
			}
		}

		rig.switches.Set(safedeletehooks.Settings{})
		for who, frames := range askers {
			testwait.Until(t, fmt.Sprintf("%s to receive the parked deletion once doc_updates holds it", who), func() (string, bool) {
				if ended := frames.end(); ended != nil {
					t.Fatalf("%s ended before it received the parked deletion: %v", who, ended)
				}
				carried, err := frames.carriedDeletionOf(deleter)
				if err != nil {
					t.Fatalf("read what %s received: %v", who, err)
				}
				return fmt.Sprintf("received the deletion: %t", carried), carried
			})
		}
		if held, err := rig.storeHoldsDeletionOf(deleter); err != nil || !held {
			t.Fatalf("the asking sockets received the parked deletion, and doc_updates holds no deletion of client %d (%v)", deleter, err)
		}
	})

	t.Run("Server.BroadcastUpdate", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit), carriedAfter(broadcastBytes, heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)
		if err := rig.service.srv.BroadcastUpdate(context.Background(), rig.artifactID, typedParagraph(t, broadcastBytes)); err != nil {
			t.Fatalf("broadcast an update to the room's peers: %v", err)
		}
		rig.everySentThrough(t, readers)
		requireNoEarlyFrame(t, "the server broadcast an update while the room held an edit the store cannot take", readers)

		rig.releaseTheStore(t)
		awaitEveryReader(t, readers, heldEdit, broadcastBytes)
		requireNoEarlyFrame(t, "the store took the edit", readers)
	})

	t.Run("a commit the room has not classified yet", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit), carriedAfter(secondHeldEdit, heldEdit, secondHeldEdit), carriedAfter(broadcastBytes, heldEdit))

		rig.switches.Set(safedeletehooks.Settings{ObserverDelayMS: 3000})
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		testwait.Until(t, fmt.Sprintf("the room to hold %q before its observer lists it", heldEdit), func() (string, bool) {
			live := rig.service.srv.GetDoc(rig.artifactID)
			if live == nil {
				return "the room is not resident", false
			}
			if !bytes.Contains(crdt.EncodeStateAsUpdateV1(live, nil), []byte(heldEdit)) {
				return "the room does not hold it yet", false
			}
			if instance := rig.service.instanceOf(live); instance != nil {
				for _, class := range instance.unstoredUpdates() {
					if bytes.Contains(class.update, []byte(heldEdit)) {
						t.Fatalf("the room's observer listed %q before the row could act in the gap: observer_delay_ms did not hold it", heldEdit)
					}
				}
			}
			return "the room holds it, unlisted", true
		})
		if stored, err := rig.storeHolds(heldEdit); err != nil || stored {
			t.Fatalf("doc_updates holds %q (%v) while the room's observer has not run: the row has no gap to act in", heldEdit, err)
		}

		askers := map[string]*heldFrames{}
		for _, capable := range []bool{false, true} {
			who := fmt.Sprintf("the asking socket (capability %t)", capable)
			asking := rig.readerSocket(t, capable)
			askers[who] = rig.watch(who, asking, anEdit(heldEdit))
			sendSyncStep1(t, asking, rig.artifactID)
		}
		if err := rig.service.srv.BroadcastUpdate(context.Background(), rig.artifactID, typedParagraph(t, broadcastBytes)); err != nil {
			t.Fatalf("broadcast an update to the room's peers: %v", err)
		}
		gapEdit := appendedParagraph(t, secondHeldEdit)
		applied := make(chan error, 1)
		go func() { applied <- applyInRoom(rig.service, rig.artifactID, gapEdit) }()
		rig.switches.Set(safedeletehooks.Settings{})

		if err := testwait.Receive(t, "the Apply made in the gap to return", applied); err != nil {
			t.Fatalf("apply an edit in the gap: %v", err)
		}
		awaitEveryReader(t, readers, heldEdit, secondHeldEdit, broadcastBytes)
		awaitEveryReader(t, askers, heldEdit)
		requireNoEarlyFrame(t, "no reader receives E before doc_updates holds it", readers)
		requireNoEarlyFrame(t, "no reader receives E before doc_updates holds it", askers)
	})

	for _, repair := range []struct {
		name string
		run  func(rig *storeHoldRig) error
	}{
		{
			name: "a settlement's repair waits for its commit",
			run: func(rig *storeHoldRig) error {
				settleNow(rig.service, rig.artifactID)
				return nil
			},
		},
		{
			name: "the block-id backfill's repair waits for its commit",
			run: func(rig *storeHoldRig) error {
				reports, err := rig.service.BackfillBlockIDs(context.Background())
				if err != nil {
					return err
				}
				for _, report := range reports {
					if report.Err != nil {
						return report.Err
					}
					if report.ArtifactID == rig.artifactID && report.Stamped == 0 {
						return fmt.Errorf("the backfill stamped no block of %s: %+v", rig.artifactID, report)
					}
				}
				return nil
			},
		},
	} {
		t.Run(repair.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			readers := rig.watchedReaders(t, anEdit(heldEdit))
			editLiveTree(t, rig.service, rig.artifactID, appendUnidentifiedBlocks(t, heldEdit))
			awaitEveryReader(t, readers, heldEdit)

			reached := make(chan struct{})
			var once sync.Once
			rig.service.beforeSettleCommit = func(room string) {
				if room == rig.artifactID {
					once.Do(func() { close(reached) })
				}
			}
			rig.switches.Set(safedeletehooks.Settings{SettlementCommitPause: rig.artifactID})
			rig.settling.Store(true)
			done := make(chan error, 1)
			go func() { done <- repair.run(rig) }()
			testwait.Receive(t, "the repair's transaction to reach its commit", reached)
			stamp := rig.queuedRepair(t)
			if err := rig.service.srv.BroadcastUpdate(context.Background(), rig.artifactID, stamp); err != nil {
				t.Fatalf("broadcast the repair's bytes: %v", err)
			}
			rig.everySentThrough(t, readers)

			rig.settling.Store(false)
			rig.switches.Set(safedeletehooks.Settings{})
			if err := testwait.Receive(t, "the repair's transaction to end", done); err != nil {
				t.Fatalf("write and store the repair: %v", err)
			}
			for who, frames := range readers {
				testwait.Until(t, fmt.Sprintf("%s to receive the repair once its transaction committed", who), func() (string, bool) {
					if ended := frames.end(); ended != nil {
						t.Fatalf("%s ended before it received the repair: %v", who, ended)
					}
					received, _ := frames.carried(stamp)
					return fmt.Sprintf("received %t", received), received
				})
				if _, early := frames.carried(stamp); early {
					t.Fatalf("the repair waits for its commit: %s received the stamp while the transaction that stores it was still open", who)
				}
			}
			requireNoEarlyFrame(t, "the repair's transaction committed", readers)
		})
	}

	t.Run("a close while messages are held", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered once the room has relayed its edit")
		rig.closeEverySocket(errStoreLate)
		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, heldEdit)
		requireNoneSaw(t, readers, heldEdit, "after its close")
	})

	t.Run("a releaser leaves the room of an instance another path failed to that path", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered once the room has relayed its edit")
		instance := rig.service.liveInstance(rig.artifactID)
		testwait.Until(t, "a releaser to wait for the store", func() (string, bool) {
			instance.unstoredMu.Lock()
			defer instance.unstoredMu.Unlock()
			return fmt.Sprintf("releasing %t", instance.delivery.releasing), instance.delivery.releasing
		})
		instance.failDelivery(errStoreDropped)
		testwait.Until(t, "the releaser to end", func() (string, bool) {
			instance.unstoredMu.Lock()
			defer instance.unstoredMu.Unlock()
			return fmt.Sprintf("releasing %t", instance.delivery.releasing), !instance.delivery.releasing
		})
		if failure := rig.service.roomFailure(rig.artifactID); failure != nil {
			t.Fatalf("the releaser failed the room of an instance another path had failed: %v", failure)
		}

		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, heldEdit)
		requireNoneSaw(t, readers, heldEdit, "after its close")
	})

	t.Run("a failed store closes the room's sockets", func(t *testing.T) {
		t.Parallel()
		var failing failingRoomAppendStore
		rig := newStoreHoldRigWith(t, func(deps *Deps) {
			failing.VersionedStore = NewPgVersioned(deps.Store)
			deps.Persistence = &failing
		})
		writer := rig.writerSocket(t)
		sending := rig.watch("the sending socket", writer)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		failing.failing.Store(true)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))

		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		requireClosedWith(t, sending, "the sending socket", contracts.DocumentAdmissionRevokedCloseCode)
		requireNoneSaw(t, readers, heldEdit, "whose store failed")
		requireNoEarlyFrame(t, "the store failed", readers)
	})

	t.Run("a store past its delivery limit closes the room's sockets", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.StoreDeliveryLimit = 500 * time.Millisecond })
		writer := rig.writerSocket(t)
		sending := rig.watch("the sending socket", writer)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))

		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		requireClosedWith(t, sending, "the sending socket", contracts.DocumentAdmissionRevokedCloseCode)
		requireNoneSaw(t, readers, heldEdit, "which the store never took in time")
	})

	t.Run("an append that fails while nothing is held closes its sockets with 4412", func(t *testing.T) {
		t.Parallel()
		var failing failingRoomAppendStore
		rig := newStoreHoldRigWith(t, func(deps *Deps) {
			failing.VersionedStore = NewPgVersioned(deps.Store)
			deps.Persistence = &failing
		})
		writer := rig.writerSocket(t)
		sending := rig.watch("the sending socket", writer)
		reader := rig.watch("the reading socket", rig.readerSocket(t, true))
		awaitJoined(t, reader, "the reading socket")

		rig.switches.Set(safedeletehooks.Settings{HoldOffArtifact: rig.artifactID})
		failing.failing.Store(true)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		requireClosedWith(t, reader, "the reading socket", contracts.DocumentAdmissionRevokedCloseCode)
		requireClosedWith(t, sending, "the sending socket", contracts.DocumentAdmissionRevokedCloseCode)
	})

	t.Run("a failed instance's close frames go out before its room's eviction ends its sockets", func(t *testing.T) {
		t.Parallel()
		var failing failingRoomAppendStore
		rig := newStoreHoldRigWith(t, func(deps *Deps) {
			failing.VersionedStore = NewPgVersioned(deps.Store)
			deps.Persistence = &failing
			deps.CloseFrameDeadline = clock.DeadlineAt(testwait.GiveUpAt(t))
		})
		writer := rig.writerSocket(t)
		sockets := rig.watchedReaders(t, anEdit(heldEdit))
		sockets["the sending socket"] = rig.watch("the sending socket", writer)
		waiting := make(chan struct{})
		var once sync.Once
		rig.service.awaitingCloseFrames = func(room string) {
			if room == rig.artifactID {
				once.Do(func() { close(waiting) })
			}
		}

		hold := rig.listener.holdCloseFrames()
		failing.failing.Store(true)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		testwait.Receive(t, "a close frame to reach its connection", hold.held)
		testwait.Until(t, "the eviction to wait for the close frames, or to end a socket without one", func() (string, bool) {
			select {
			case <-waiting:
				return "the eviction waits for them", true
			default:
			}
			for who, frames := range sockets {
				if ended := frames.end(); ended != nil {
					return fmt.Sprintf("%s ended: %v", who, ended), true
				}
			}
			return "neither yet", false
		})
		close(hold.release)
		for who, frames := range sockets {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		requireNoneSaw(t, sockets, heldEdit, "whose store failed")
	})

	t.Run("a room's failure fails its instance and its eviction closes the sockets while the instance holds only a repair", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))
		editLiveTree(t, rig.service, rig.artifactID, appendUnidentifiedBlocks(t, heldEdit))
		awaitEveryReader(t, readers, heldEdit)
		instance := rig.service.liveInstance(rig.artifactID)
		if instance == nil {
			t.Fatal("the room lists no instance")
		}

		reached := make(chan struct{})
		var once sync.Once
		rig.service.beforeSettleCommit = func(room string) {
			if room == rig.artifactID {
				once.Do(func() { close(reached) })
			}
		}
		rig.switches.Set(safedeletehooks.Settings{SettlementCommitPause: rig.artifactID})
		testcleanup.Add(t, func() { rig.switches.Set(safedeletehooks.Settings{}) })
		rig.settling.Store(true)
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			settleNow(rig.service, rig.artifactID)
		}()
		testwait.Receive(t, "the settlement to reach its commit", reached)
		stamp := rig.queuedRepair(t)
		rig.everySentThrough(t, readers)

		evicting, evict := holdFailedEviction(t, rig.service, rig.artifactID)
		begin := make(chan struct{})
		failing, failed := startWork(t, func() {
			<-begin
			rig.service.failRoom(rig.artifactID, errInjectedRoomFailure)
		})
		if repairLetGoFirst(t, instance, failing, func() { close(begin) }) {
			t.Fatal("the room's failure let its open repair go before the instance held the failure: a send that waits for the repair can fail the instance first, as an edit the store dropped")
		}
		testwait.Receive(t, "the room's failure to return", failed)
		testwait.Receive(t, "the failed room's eviction to start", evicting)
		if failure := instance.deliveryFailure(); !errors.Is(failure, errInjectedRoomFailure) {
			t.Fatalf("the room's failure left its instance failed with %v as the eviction started, want the room's failure: the instance holding only a repair was not failed with its room", failure)
		}
		evict()
		for who, frames := range readers {
			requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
		}
		rig.settling.Store(false)
		rig.switches.Set(safedeletehooks.Settings{})
		testwait.Receive(t, "the paused settlement to end", settled)
		for who, frames := range readers {
			if received, _ := frames.carried(stamp); received {
				t.Fatalf("%s received the repair of a room that failed before the repair committed", who)
			}
		}
	})

	t.Run("an old instance's late failure leaves its replacement's sockets open", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		first := rig.watch("the old instance's socket", rig.readerSocket(t, true))
		old := rig.awaitLiveInstance(t, nil)
		if err := closeRoomJoined(t, rig.service, rig.artifactID, true); err != nil {
			t.Fatalf("close the room: %v", err)
		}
		requireEnded(t, first, "the old instance's socket")
		reader := rig.readerSocket(t, true)
		second := rig.watch("the replacement's socket", reader)
		replacement := rig.awaitLiveInstance(t, old)

		rig.service.failInstance(rig.artifactID, old, errStoreLate)
		rig.sentThrough(t, reader, second, "the replacement's socket")
		if failure := replacement.deliveryFailure(); failure != nil {
			t.Fatalf("the old instance's late failure failed its replacement: %v", failure)
		}
		if failure := rig.service.roomFailure(rig.artifactID); failure != nil {
			t.Fatalf("the old instance's late failure failed the room that replaced it: %v", failure)
		}
	})

	for _, refusal := range []struct {
		name    string
		refuse  func(service *Service, room string, instance *roomInstance)
		capable int
	}{
		{"the closed issue's", func(service *Service, room string, instance *roomInstance) {
			service.refuseClosedIssueAppend(room, instance, time.Now())
		}, contracts.DocumentAdmissionRevokedCloseCode},
		{"the delete's", (*Service).refuseDeletedDocumentAppend, contracts.DocumentDeletedCloseCode},
	} {
		t.Run(refusal.name+" refusal fails its instance before it closes the room", func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			readers := rig.watchedReaders(t, anEdit(heldEdit))
			release := make(chan struct{})
			rig.service.beforeRefusedAppendClose = func(room string) {
				if room == rig.artifactID {
					<-release
				}
			}
			testcleanup.Add(t, func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			instance := rig.service.liveInstance(rig.artifactID)
			refusal.refuse(rig.service, rig.artifactID, instance)
			if failure := instance.deliveryFailure(); failure == nil {
				t.Fatal("the refusal returned with its instance not failed: its close would end the instance's sockets with no close frame")
			}
			close(release)
			for who, frames := range readers {
				code := contracts.DocumentAdmissionRevokedCloseCode
				if who == "the reading socket with the capability" {
					code = refusal.capable
				}
				requireClosedWith(t, frames, who, code)
			}
			waitForRefusedAppendClose(t, rig.service)
		})
	}

	t.Run("a socket holding nothing reads no document message between the failure and the close", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		reader := rig.readerSocket(t, true)
		frames := rig.watch("the reading socket", reader, anEdit(heldEdit))
		awaitJoined(t, frames, "the reading socket")
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		awaitEveryReader(t, map[string]*heldFrames{"the reading socket": frames}, heldEdit)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, heldEdit)

		evicting, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		rig.service.beforeFailedEviction = func(room string) {
			if room == rig.artifactID {
				once.Do(func() { close(evicting) })
				<-release
			}
		}
		testcleanup.Add(t, func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		rig.service.failRoom(rig.artifactID, errInjectedRoomFailure)
		testwait.Receive(t, "the failed room's eviction to start", evicting)
		before := frames.syncMessages()
		_, pongs := frames.counts()
		sendSyncStep1(t, reader, rig.artifactID)
		writeHocuspocusFrame(t, reader, rig.artifactID, hocuspocusPing, nil)
		testwait.Until(t, "the reading socket's Pong after its request for the document", func() (int, bool) {
			_, read := frames.counts()
			return read, read > pongs
		})
		if read := frames.syncMessages() - before; read != 0 {
			t.Fatalf("the reading socket read %d document messages from the failed instance before its room's close", read)
		}
		close(release)
		requireClosedWith(t, frames, "the reading socket", contracts.DocumentAdmissionRevokedCloseCode)
	})

	t.Run("a socket that comes to a failed instance is refused before it joins", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		rig.watchedReaders(t)
		rig.service.liveInstance(rig.artifactID).failDelivery(errStoreDropped)

		connection, response, err := dialPage(t, rig.serverURL, rig.artifactID, page(pmdoc.SchemaVersion(), -1))
		if err == nil {
			_ = connection.Close()
			t.Fatal("a socket that came to the failed instance joined it: the close of its room would end it with no close frame")
		}
		if response == nil || response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a socket that came to the failed instance was answered %v (%v), want the refused upgrade's 401", response, err)
		}
		_ = response.Body.Close()
	})

	t.Run("a held queue over its byte bound closes the socket", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.PeerWriteQueueBytes = 1 << 10 })
		writer := rig.writerSocket(t)
		readers := rig.watchedReaders(t, anEdit(heldEdit))

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit+" "+strings.Repeat("held past the bound ", 128)))
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, secondHeldEdit))
		for who, frames := range readers {
			requireEnded(t, frames, who)
		}
		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, secondHeldEdit)
		requireNoneSaw(t, readers, heldEdit, "past its socket's bound")
		requireNoEarlyFrame(t, "the reading sockets' held messages passed their bound", readers)
	})

	t.Run("a write that fails closes the socket", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		reader := rig.readerSocket(t, true)
		readers := map[string]*heldFrames{"the failing socket": rig.watch("the failing socket", reader, anEdit(heldEdit))}
		awaitJoined(t, readers["the failing socket"], "the failing socket")

		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		pingAnswered(t, writer, rig.artifactID, "the writer's Ping is answered once the room has relayed its edit")
		rig.listener.failWritesTo(t, reader)
		rig.releaseTheStore(t)
		requireEnded(t, readers["the failing socket"], "the failing socket")
		requireNoneSaw(t, readers, heldEdit, "over a connection whose writes fail")
	})
}

type failingRoomAppendStore struct {
	VersionedStore
	failing atomic.Bool
}

var errInjectedRoomAppend = errors.New("injected room append failure")

var errInjectedRoomFailure = errors.New("injected room failure")

func (s *failingRoomAppendStore) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	if s.failing.Load() {
		return 0, errInjectedRoomAppend
	}
	return s.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

func (s *failingRoomAppendStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	if s.failing.Load() {
		return 0, errInjectedRoomAppend
	}
	return s.VersionedStore.AppendUpdatesWithCredit(ctx, room, updates)
}

func waitForPersistedProofTextHolding(t *testing.T, database *store.Store, artifactID, text string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("doc_updates to hold an update carrying %q", text), func() (string, bool) {
		history := storedHistory(t, database, artifactID)
		return fmt.Sprintf("%d stored rows", len(history)), historyCarries(history, text)
	})
}

func (l *failableListener) failWritesTo(t *testing.T, client *gws.Conn) {
	t.Helper()
	address := client.NetConn().LocalAddr().String()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, conn := range l.conns {
		if conn.RemoteAddr().String() == address {
			conn.failing.Store(true)
			return
		}
	}
	t.Fatalf("no accepted connection is the server's end of %s", address)
}

// A repair that its settlement or its backfill sent and cannot store stays open until the room's
// instance holds the reason: a send that waits for the repair would otherwise wake first and fail the
// room with a dropped edit. Each case holds the instance's lock while the work fails, so the order
// does not depend on timing. A room whose issue only closed does not fail at all.
func TestAnOpenRepairIsLetGoOnlyOnceItsInstanceHoldsTheReason(t *testing.T) {
	t.Parallel()
	const lateEdit = "TYPED ON THE CLOSED ISSUE"
	settling := func(t *testing.T, rig *storeHoldRig) (settlement uint64, proceed func(), ended <-chan struct{}) {
		t.Helper()
		hold, reached, release := holdFirst(t, rig.artifactID)
		var reads atomic.Int64
		rig.service.afterSettleAuthorsTake = func(room string) {
			if reads.Add(1) == 2 {
				hold(room)
			}
		}
		settlement, ended = startWork(t, func() { settleNow(rig.service, rig.artifactID) })
		testwait.Receive(t, "the settlement to send its repair and read the room again", reached)
		rig.queuedRepair(t)
		return settlement, release, ended
	}
	for _, path := range []struct {
		name        string
		start       func(t *testing.T, rig *storeHoldRig) (failing uint64, fail func(), ended <-chan struct{})
		issueClosed bool
	}{
		{name: "a settlement whose connection ends", start: func(t *testing.T, rig *storeHoldRig) (uint64, func(), <-chan struct{}) {
			settlement, proceed, ended := settling(t, rig)
			return settlement, func() {
				var connections int
				if err := rig.database.Pool.QueryRow(context.Background(), `
					select count(*) filter (where pg_terminate_backend(pid)) from pg_stat_activity
					where datname = current_database() and pid <> pg_backend_pid() and state = 'idle in transaction'
				`).Scan(&connections); err != nil || connections != 1 {
					t.Fatalf("ended %d connections (%v), want the settlement's alone", connections, err)
				}
				proceed()
			}, ended
		}},
		{name: "a backfill canceled as it waits for the document's lock", start: func(t *testing.T, rig *storeHoldRig) (uint64, func(), <-chan struct{}) {
			ctx, cancel := context.WithCancel(context.Background())
			testcleanup.Add(t, cancel)
			holder, err := rig.database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin the transaction that holds the document's lock: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if err := lockDocumentRoom(context.Background(), holder, rig.artifactID); err != nil {
				t.Fatalf("hold the document's lock: %v", err)
			}
			backfill, ended := startWork(t, func() { rig.service.backfillBlockIDs(ctx, rig.artifactID) })
			rig.queuedRepair(t)
			if waiting := storetest.WaitForLockWaiters(t, holder, 1); waiting != 1 {
				t.Fatalf("%d backends wait for the document's lock, want the backfill's", waiting)
			}
			return backfill, func() {
				cancel()
				if err := holder.Rollback(context.Background()); err != nil {
					t.Fatalf("let the document's lock go: %v", err)
				}
			}, ended
		}},
		{name: "a settlement that is the first to find its issue closed", issueClosed: true, start: func(t *testing.T, rig *storeHoldRig) (uint64, func(), <-chan struct{}) {
			writer := rig.writerSocket(t)
			closeIssueAgo(t, rig.database, "DOC-1", 2*time.Minute)
			settlement, proceed, ended := settling(t, rig)
			sendUpdate(t, writer, rig.artifactID, typedParagraph(t, lateEdit))
			rig.roomHoldsUnstored(t, lateEdit)
			return settlement, proceed, ended
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRig(t)
			readers := rig.watchedReaders(t, anEdit(heldEdit))
			editLiveTree(t, rig.service, rig.artifactID, appendUnidentifiedBlocks(t, heldEdit))
			awaitEveryReader(t, readers, heldEdit)
			waitForLandedAppends(t, rig.service, rig.artifactID)
			instance := rig.awaitLiveInstance(t, nil)
			roomFailed := watchRoomFailed(t, rig.service, rig.artifactID)

			failing, fail, ended := path.start(t, rig)
			rig.everySentThrough(t, readers)
			if repairLetGoFirst(t, instance, failing, fail) {
				t.Fatal("the open repair was let go before the instance held the reason: a send that waits for the repair can fail the room first, as an edit the store dropped")
			}
			testwait.Receive(t, "the work that held the repair to end", ended)
			for who, frames := range readers {
				requireClosedWith(t, frames, who, contracts.DocumentAdmissionRevokedCloseCode)
			}
			waitForRefusedAppendClose(t, rig.service)
			failure := instance.deliveryFailure()
			if path.issueClosed {
				if failure == nil || !strings.Contains(failure.Error(), "the document's issue is closed") || roomFailed() {
					t.Fatalf("the instance failed with %v (its room failed: %t), want the closed issue and no failed room", failure, roomFailed())
				}
				return
			}
			if failure == nil || errors.Is(failure, errStoreDropped) || !roomFailed() {
				t.Fatalf("the instance failed with %v (its room failed: %t), want the failure of the work that held the repair and a failed room", failure, roomFailed())
			}
		})
	}
}
