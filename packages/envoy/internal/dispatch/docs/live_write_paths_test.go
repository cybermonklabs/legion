package docs

// A room commit after a write's read point sends later operations to its stored state.
// liveWriteStoredStatePaths counts each kind separately. These rows check commits that park
// work, including ones that also change the margin: the parked state, not visible text, decides
// that category. The tests require those counters and reuse read_point_test.go's fixtures.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestACommitThatOnlyParksIsCountedAsParked holds the stored-state path's counters to the kind
// of the commit that sent the write there: a commit that integrates nothing of the browser's
// update and parks all of it is counted parked and under no other kind, and one that records a
// margin entry while it parks is counted parked too, since parking takes precedence.
func TestACommitThatOnlyParksIsCountedAsParked(t *testing.T) {
	t.Parallel()
	for _, margin := range []bool{false, true} {
		name := "a commit that only parks"
		if margin {
			name = "a commit that changes the margin and parks"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{
					Kind: MarkComment, ID: "00000000-0000-4000-8000-000000000031", By: readPointAlice,
				}, "Delta paragraph holds", nil)
				return err
			}); err != nil {
				t.Fatalf("anchor the comment the margin commit records: %v", err)
			}

			room := service.srv.GetDoc(artifactID)
			// The browser's two updates: the dependency the test holds back, an edit of
			// paragraph C, and the one that waits on it, an edit of paragraph D. The room can
			// integrate none of the second until the first arrives, so it parks all of it.
			browser := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
				t.Fatalf("sync the browser from the room: %v", err)
			}
			readPointTypeInto(t, browser, service, artifactID, "Charlie paragraph holds", "[the browser's first words] ")
			held := browser.StateVector()
			readPointTypeInto(t, browser, service, artifactID, "Delta paragraph holds", "[the browser's parked words] ")
			waits := crdt.EncodeStateAsUpdateV1(browser, held)
			if margin {
				// A margin record the room takes in the same commit: one client's structs
				// integrate while another's wait (interleaved_peers_test.go).
				marginPeer := newDocumentCopy()
				if err := crdt.ApplyUpdateV1(marginPeer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
					t.Fatalf("sync the margin writer from the room: %v", err)
				}
				at := marginPeer.StateVector()
				transactEdit(t, marginPeer, "the browser's margin record", setMarginRecord(
					"00000000-0000-4000-8000-000000000031", map[string]any{"kind": "comment", "by": "user:alice", "text": "the browser's note"}))
				merged, err := crdt.MergeUpdatesV1(crdt.EncodeStateAsUpdateV1(marginPeer, at), waits)
				if err != nil {
					t.Fatalf("merge the margin record with the parked edit: %v", err)
				}
				waits = merged
			}

			before := liveWritePathCounts(service)
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				// The commit that parks arrives between the two operations.
				if err := crdt.ApplyUpdateV1(room, waits, "peer"); err != nil {
					return fmt.Errorf("send the room the browser's update: %w", err)
				}
				if pending := room.PendingStats(); pending.Items == 0 {
					t.Fatal("the room parked nothing of the browser's update, so no parked edit stands between the operations")
				}
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
					return fmt.Errorf("the second operation: %w", err)
				}
				return nil
			}); err != nil {
				t.Fatalf("the write beside the parked commit: %v (counts %+v)", err, liveWritePathCounts(service).minus(before))
			}

			counts := liveWritePathCounts(service).minus(before)
			if counts.parked != 1 {
				t.Errorf("the write's later operation counted %d parked commits, want one: the commit between the two operations parked the browser's update (%+v)", counts.parked, counts)
			}
			if counts.changedFragment != 0 {
				t.Errorf("the write's later operation counted %d commits that changed the fragment, want none: a commit that parks is counted parked (%+v)", counts.changedFragment, counts)
			}
			if counts.marginOnly != 0 {
				t.Errorf("the write's later operation counted %d commits that changed only the margin, want none: a commit that parks is counted parked (%+v)", counts.marginOnly, counts)
			}
		})
	}
}

// liveWritePaths is a reading of the service's stored-state path counters
// (liveWriteStoredStatePaths).
type liveWritePaths struct {
	parked          uint64
	changedFragment uint64
	marginOnly      uint64
	// The releases a later operation met, which a row naming an unexpected 503 reports.
	noRegistration   uint64
	unknownCommit    uint64
	touchedBlock     uint64
	fragmentChildren uint64
}

func (p liveWritePaths) minus(earlier liveWritePaths) liveWritePaths {
	return liveWritePaths{
		parked:          p.parked - earlier.parked,
		changedFragment: p.changedFragment - earlier.changedFragment,
		marginOnly:      p.marginOnly - earlier.marginOnly,

		noRegistration:   p.noRegistration - earlier.noRegistration,
		unknownCommit:    p.unknownCommit - earlier.unknownCommit,
		touchedBlock:     p.touchedBlock - earlier.touchedBlock,
		fragmentChildren: p.fragmentChildren - earlier.fragmentChildren,
	}
}

func liveWritePathCounts(service *Service) liveWritePaths {
	return liveWritePaths{
		parked:          service.liveWrites.storedStateParked.Load(),
		changedFragment: service.liveWrites.storedStateChangedFragment.Load(),
		marginOnly:      service.liveWrites.storedStateMarginOnly.Load(),

		noRegistration:   service.liveWrites.releasedNoRegistration.Load(),
		unknownCommit:    service.liveWrites.releasedUnknownCommit.Load(),
		touchedBlock:     service.liveWrites.releasedTouchedBlock.Load(),
		fragmentChildren: service.liveWrites.releasedFragmentChildren.Load(),
	}
}

type countingColdLoadStore struct {
	VersionedStore
	room     string
	loads    atomic.Int64
	loadDocs atomic.Int64
}

func (s *countingColdLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if room == s.room {
		s.loads.Add(1)
	}
	return s.VersionedStore.Load(ctx, room)
}

func (s *countingColdLoadStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if room == s.room {
		s.loadDocs.Add(1)
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

// TestAColdConditionalTableEditLoadsOnce checks that a cold conditional table
// edit reuses the state prevalidation decoded instead of loading the document twice.
func TestAColdConditionalTableEditLoadsOnce(t *testing.T) {
	t.Parallel()
	counter := &countingColdLoadStore{}
	service, artifactID := readPointServiceOnStore(t, readPointTableDoc, func(base VersionedStore) VersionedStore {
		counter.VersionedStore = base
		return counter
	})
	counter.room = artifactID
	tableID := readPointBlockOfType(t, service, artifactID, "table")
	token := readPointStoredToken(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	counter.loads.Store(0)
	counter.loadDocs.Store(0)

	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
			{Op: "delete_row", Block: tableID, Index: []byte("1")},
		}, readPointAgent, &model.EditPrecondition{Document: token})
		return err
	}); err != nil {
		t.Fatalf("cold conditional delete_row: %v", err)
	}
	if got := counter.loads.Load() + counter.loadDocs.Load(); got != 1 {
		t.Fatalf("cold conditional table edit loaded the stored document %d times (Load=%d, LoadDocument=%d), want 1",
			got, counter.loads.Load(), counter.loadDocs.Load())
	}
}

// TestAFirstOperationAfterABrowserCommitTakesItsReadPointAgain lands a browser's commit in the
// room between a write's read of the document and its first operation. An unconditional write,
// which has recorded nothing and whose state nothing has read, takes its read point again at the
// room's present (retakeReadPoint): it decodes no stored state, and the document then holds both
// the browser's words and the agent's edit. A conditional edit takes its read point in its first
// speculation, so no commit lands between the two: its row lands the commit after that first
// operation, before a second one, which runs on the write's stored state.
func TestAFirstOperationAfterABrowserCommitTakesItsReadPointAgain(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		name := "an unconditional write"
		if conditional {
			name = "a conditional write"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			counter := &countingColdLoadStore{}
			service, artifactID := readPointServiceOnStore(t, readPointProse, func(base VersionedStore) VersionedStore {
				counter.VersionedStore = base
				return counter
			})
			readPointLoadRoom(t, service, artifactID)
			counter.room = artifactID
			room := service.srv.GetDoc(artifactID)
			var precondition *model.EditPrecondition
			if conditional {
				precondition = liveDocumentToken(t, service, artifactID)
			}
			browser := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
				t.Fatalf("sync the browser from the room: %v", err)
			}
			synced := browser.StateVector()
			readPointTypeInto(t, browser, service, artifactID, "Charlie paragraph holds", "Typed by the browser, ")
			typed := crdt.EncodeStateAsUpdateV1(browser, synced)
			land := func() {
				if err := crdt.ApplyUpdateV1(room, typed, "peer"); err != nil {
					t.Errorf("send the room the browser's update: %v", err)
				}
			}
			if conditional {
				var once sync.Once
				service.SetAfterFirstSpeculationForTest(func() { once.Do(land) })
				testcleanup.Add(t, func() { service.SetAfterFirstSpeculationForTest(nil) })
			} else {
				service.afterForkRead = onFirst(artifactID, land)
			}

			before, retaken := liveWritePathCounts(service), service.liveWrites.readPointsRetaken.Load()
			loads := counter.loads.Load() + counter.loadDocs.Load()
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds"),
					readPointAgent, precondition)
				if err != nil {
					return err
				}
				if conditional {
					if _, err := service.ApplyOps(ctx, artifactID, readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds"),
						readPointAgent, nil); err != nil {
						return fmt.Errorf("the second operation: %w", err)
					}
				}
				want := int64(0)
				if conditional {
					want = 1
				}
				if got := counter.loads.Load() + counter.loadDocs.Load() - loads; got != want {
					t.Errorf("the operation loaded stored state %d times, want %d", got, want)
				}
				return nil
			}); err != nil {
				t.Fatalf("the write beside the browser's commit: %v", err)
			}
			counts := liveWritePathCounts(service).minus(before)
			took := service.liveWrites.readPointsRetaken.Load() - retaken
			stored := counts.parked + counts.changedFragment + counts.marginOnly
			if conditional {
				if took != 0 || stored != 1 {
					t.Errorf("the conditional write took its read point again %d times and its stored state %d times, want none and once (%+v)", took, stored, counts)
				}
			} else if took != 1 || stored != 0 {
				t.Errorf("the write took its read point again %d times and its stored state %d times, want once and none (%+v)", took, stored, counts)
			}
			text, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			wants := []string{"Alpha paragraph now holds", "Typed by the browser, Charlie paragraph holds"}
			if conditional {
				wants = append(wants, "Bravo paragraph now holds")
			}
			for _, want := range wants {
				if !strings.Contains(text, want) {
					t.Errorf("the document holds no %q:\n%s", want, text)
				}
			}
		})
	}
}
