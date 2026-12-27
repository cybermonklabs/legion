package docs

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/reearth/ygo/crdt"
)

// Read-point test hooks inject a commit after capture and expose the write's judgement clock.
// read_point_test.go discovers both methods by reflection so job.sh can copy its source into
// a comparison checkout without these implementation symbols.

// SetAfterFirstSpeculationForTest makes every live write of this service from now on call run
// once its first speculation has returned and let go of ygo's write lock, and before the write's
// next operation and its commit. It runs once for each write, after the speculation that took the
// read point: a test lands a browser's commit in it, which takes the document's write lock that
// speculation held. A nil function takes the hook off.
func (s *Service) SetAfterFirstSpeculationForTest(run func()) {
	if run == nil {
		s.commitHooks.afterFirstSpeculation.Store(nil)
		return
	}
	s.commitHooks.afterFirstSpeculation.Store(&run)
}

// SetAfterSpeculativeMutationForTest makes every live operation of this service from now on call
// run once its speculative mutation has made its change and before anything else reads what the
// speculation left, which is where a test raises a panic the operation must answer
// (TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged). A nil function takes the hook off.
func (s *Service) SetAfterSpeculativeMutationForTest(run func()) {
	s.afterSpeculativeMutation.Store(&run)
}

// ReadPointClockForTest is the clock the open write of artifactID judges by - the read point's
// state vector with the write's own updates, which is the state its decode check weighs
// (refuseUndecodable) and its version is made on - as JSON:
//
//	{"client": 42, "clock": 7, "sum": 915}
//
// client is the write's author, clock that author's next clock in the state, and sum the sum of
// the clocks of the whole state, which the decode check takes. The three are read from the
// speculation of the write's latest recorded operation (liveWrite.spec), so a commit the room
// took since that operation is in none of them. It is nil where no write of this process is open
// on the document and where the open write has recorded no operation.
func (s *Service) ReadPointClockForTest(artifactID string) []byte {
	state := s.lockExistingState(artifactID)
	if state == nil {
		return nil
	}
	write := state.liveWriter
	s.unlockState(artifactID, state)
	if write == nil || write.spec.forkVector == nil {
		return nil
	}
	client := crdt.ClientID(write.clientID)
	return []byte(`{"client":` + strconv.FormatUint(uint64(client), 10) +
		`,"clock":` + strconv.FormatUint(write.spec.forkVector[client], 10) +
		`,"sum":` + strconv.FormatUint(write.spec.clocks, 10) + `}`)
}

// WriteStateForTest is a document of its own holding the state the calling transaction's write
// to artifactID has left: the document its operations ran on with its updates applied
// (writeStateDocument). It is nil outside a write and where the write's document is gone. The
// Lost-text tests use it to judge the write without retaining a mutable room document.
func (s *Service) WriteStateForTest(ctx context.Context, artifactID string) *crdt.Doc {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		return nil
	}
	state, err := s.writeStateDocument(write)
	if err != nil {
		return nil
	}
	return state
}

// LiveWriteReleasesForTest is how many live operations this service released, by the cause each
// was released for (liveWriteReleaseCauses), as JSON:
//
//	{"a counted catch-up": 1, "a commit of the target block": 0}
//
// Every cause is listed, those no operation was released for among them. A failure to encode
// them is answered as the one entry naming it, so a caller reads the failure rather than an
// empty count.
func (s *Service) LiveWriteReleasesForTest() []byte {
	encoded, err := json.Marshal(s.liveWrites.releasesByCause())
	if err != nil {
		return []byte(`{` + strconv.Quote("encode the live write releases: "+err.Error()) + `: 1}`)
	}
	return encoded
}

// ForkReleasedForTest reports whether err wraps this build's private write-release sentinel.
func (s *Service) ForkReleasedForTest(err error) bool {
	return errors.Is(err, errForkReleased)
}
