package docs

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type lossCheck struct {
	client     crdt.ClientID
	since      uint64
	blocks     []map[string]struct{}
	inserted   pmdoc.AuthoredText
	suggestion string
	rejected   bool
}

func newLossCheck(client crdt.ClientID, since uint64, blocks []map[string]struct{}, inserted pmdoc.AuthoredText) *lossCheck {
	claimed := pmdoc.AuthoredText{}
	for _, written := range blocks {
		for block := range written {
			if runs, wrote := inserted[block]; wrote {
				claimed[block] = runs
			}
		}
	}
	if len(claimed) == 0 {
		return nil
	}
	return &lossCheck{client: client, since: since, blocks: blocks, inserted: claimed}
}

func recordInsertedText(
	ctx context.Context,
	artifactID, suggestion string,
	rejected bool,
	fragment *crdt.YXmlFragment,
	since uint64,
	only map[string]struct{},
	blocks func(candidates map[string]struct{}) []map[string]struct{},
	write func() error,
) error {
	live := joinedLiveWrite(ctx, artifactID)
	if live == nil {
		return write()
	}
	if err := write(); err != nil {
		return err
	}
	inserted, err := pmdoc.AuthoredTextRuns(fragment, live.clientID, since, only)
	if err != nil {
		return documentSchemaError(err)
	}
	if len(inserted) == 0 {
		return nil
	}
	candidates := make(map[string]struct{}, len(inserted))
	for block := range inserted {
		candidates[block] = struct{}{}
	}
	if check := newLossCheck(live.clientID, since, blocks(candidates), inserted); check != nil {
		check.suggestion, check.rejected = suggestion, rejected
		live.loss = check
	}
	return nil
}

func (s *Service) refuseLostWrite(ctx context.Context, room string, write *liveWrite, actor *model.Actor) error {
	if write.loss == nil {
		return nil
	}
	lost, err := s.lostSinceTheRead(write)
	if err != nil {
		return err
	}
	answers, _, err := s.roomQueries.ask(ctx, s.queryFrom(ctx), room, roomQueryShare)
	if err != nil {
		return err
	}
	if len(lost) == 0 && sharedAnyUpdates(answers) {
		// The write holds no document of its own, so the state its operations left is built
		// here, and only where another process shared updates to judge it against: with none,
		// nothing of the kind is built (the recorder's `loaded`, tagged loss).
		judged, err := s.lossJudgementDocument(write)
		if err != nil {
			return err
		}
		if lost, err = lostWithSharedUpdates(s.logger, room, write.loss, judged, answers); err != nil {
			return err
		}
	}
	if len(lost) == 0 {
		return nil
	}
	refusal := &ErrEditLost{
		ArtifactID:   write.artifactID,
		Suggestion:   write.loss.suggestion,
		Rejected:     write.loss.rejected,
		Participants: s.lostWriteParticipants(room, actor, answers),
	}
	if refusal.Suggestion == "" {
		refusal.Ops = lost
	}
	return refusal
}

func lostWithSharedUpdates(logger *slog.Logger, room string, check *lossCheck, base *crdt.Doc, answers []roomAnswer) ([]int, error) {
	if check == nil || base == nil {
		return nil, nil
	}
	shared := make([][]byte, 0, len(answers))
	for _, answer := range answers {
		if len(answer.updates) > 0 {
			shared = append(shared, answer.updates)
		}
	}
	if len(shared) == 0 {
		return nil, nil
	}
	lost, applyErr, readErr := lostInState(check, base, shared)
	if applyErr == nil {
		return lost, readErr
	}
	kept := shared[:0:0]
	for _, answer := range answers {
		if len(answer.updates) == 0 {
			continue
		}
		next, applyErr, readErr := lostInState(check, base, append(kept, answer.updates))
		if applyErr != nil {
			logTo(logger).Warn("dispatch: apply another process's not-yet-stored updates to judge a write's loss; judging without them",
				"room", room, "process", answer.process, "error", applyErr)
			continue
		}
		if readErr != nil {
			return nil, readErr
		}
		kept = append(kept, answer.updates)
		lost = next
	}
	if len(kept) == 0 {
		return nil, nil
	}
	return lost, nil
}

func (s *Service) lostSinceTheRead(write *liveWrite) ([]int, error) {
	live := s.residentRoomAt(write.artifactID, write.deletes)
	if live == nil || !s.committedSince(write.artifactID, live, write.point) {
		return nil, nil
	}
	lost, applyErr, readErr := lostInState(write.loss, live, s.statePastTheRoom(live, write))
	if applyErr != nil {
		return nil, applyErr
	}
	return lost, readErr
}

// statePastTheRoom is what the write holds that live, the room document resident for its
// document, does not: for a write made on a document read from the store, whatever that document
// holds the room never took, and then the write's own updates, in the order they were made. It
// is the priors of the speculation that judges the write against the room (lostSinceTheRead).
func (s *Service) statePastTheRoom(live *crdt.Doc, write *liveWrite) [][]byte {
	priors := write.priors()
	if write.private == nil {
		return priors
	}
	held := crdt.EncodeStateAsUpdateV1(write.private, live.StateVector())
	return append([][]byte{held}, priors...)
}

// lossJudgementDocument is the one document this check builds: the state the write left as the
// document now standing holds it, which the updates the other processes shared are judged over
// (lostWithSharedUpdates). It is reached only where one of them shared something, so an
// uncontended write never pays for it.
//
// It is the write's own state (writeStateDocument, the recorder's `loaded` tagged loss) with,
// for a cold write while a room stands here, any room updates that state lacks.
// A warm write's state already includes the room with the write's updates over it.
func (s *Service) lossJudgementDocument(write *liveWrite) (*crdt.Doc, error) {
	state, err := s.writeStateDocument(write)
	if err != nil || state == nil {
		return nil, err
	}
	live := s.residentRoomAt(write.artifactID, write.deletes)
	if live == nil || !write.cold {
		return state, nil
	}
	if err := crdt.ApplyUpdateV1(state, crdt.EncodeStateAsUpdateV1(live, state.StateVector()), nil); err != nil {
		return nil, fmt.Errorf("merge the room into the state judging a write's loss: %w", err)
	}
	return state, nil
}

// lostInState is check's lost operations on the state doc holds once priors are applied, read
// inside one speculation on doc: the priors go in, the blocks the write inserted into are read
// (lostInFragment, which takes no lock of its own and so runs inside the transaction), and the
// speculation restores doc byte for byte, whatever it read. Nothing of doc is copied and nothing
// of it is left changed.
//
// Priors are applied without format cleanup, as newDocumentCopy applies room updates.
// Each apply retries pending work, so a parked browser deletion waiting on the write's own
// items is drained when the priors supply them.
// The first error is a prior's apply error; the second is the block reader's error. Keeping them
// separate prevents a schema refusal from being mistaken for a shared update to skip.
func lostInState(check *lossCheck, doc *crdt.Doc, priors [][]byte) (lost []int, applyErr, readErr error) {
	if check == nil || doc == nil {
		return nil, nil, nil
	}
	_, applyErr = doc.Speculate(check.client, priors, func(txn *crdt.Transaction) error {
		lost, readErr = check.lostInFragment(txn.GetXmlFragment(fragmentName))
		return nil
	}, crdt.WithoutFormatCleanup())
	return lost, applyErr, readErr
}

func (c *lossCheck) lost(doc *crdt.Doc) ([]int, error) {
	if c == nil || doc == nil {
		return nil, nil
	}
	return c.lostInFragment(doc.GetXmlFragment(fragmentName))
}

func (c *lossCheck) lostInFragment(fragment *crdt.YXmlFragment) ([]int, error) {
	if c == nil || fragment == nil {
		return nil, nil
	}
	held, err := c.held(fragment)
	if err != nil {
		return nil, err
	}
	missing := c.inserted.Missing(held)
	if len(missing) == 0 {
		return nil, nil
	}
	var lost []int
	for index, blocks := range c.blocks {
		for block := range blocks {
			if _, gone := missing[block]; gone {
				lost = append(lost, index)
				break
			}
		}
	}
	sort.Ints(lost)
	return lost, nil
}

func (c *lossCheck) held(fragment *crdt.YXmlFragment) (pmdoc.AuthoredText, error) {
	written := make(map[string]struct{}, len(c.inserted))
	for block := range c.inserted {
		written[block] = struct{}{}
	}
	held, err := pmdoc.AuthoredTextRuns(fragment, c.client, c.since, written)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return held, nil
}

func keepOwnDeletionsOut(write *liveWrite, fragment *crdt.YXmlFragment, change func() error) error {
	check := write.loss
	if check == nil {
		return change()
	}
	before, err := check.held(fragment)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	if write.loss != check {
		return nil
	}
	after, err := check.held(fragment)
	if err != nil {
		return err
	}
	own := before.Without(after)
	if len(own) == 0 {
		return nil
	}
	inserted := check.inserted.Without(own)
	if len(inserted) == 0 {
		write.loss = nil
		return nil
	}
	kept := *check
	kept.inserted = inserted
	write.loss = &kept
	return nil
}

type ErrEditLost struct {
	ArtifactID   string
	Ops          []int
	Suggestion   string
	Rejected     bool
	Participants []model.Actor
}

func (e *ErrEditLost) Error() string {
	var subject string
	switch {
	case e.Suggestion == "":
		subject = fmt.Sprintf("the text %s wrote", operationList(e.Ops))
	case e.Rejected:
		subject = "the text that rejecting the suggestion wrote again"
	default:
		subject = "the accepted suggestion's text"
	}
	return fmt.Sprintf(
		"%s was removed by a concurrent change to the document before this write could be versioned, so nothing was written%s; re-read the document and decide again",
		subject, participantList(e.Participants),
	)
}

func operationList(ops []int) string {
	if len(ops) == 1 {
		return fmt.Sprintf("operation %d", ops[0])
	}
	names := make([]string, 0, len(ops))
	for _, op := range ops {
		names = append(names, fmt.Sprint(op))
	}
	return "operations " + strings.Join(names, ", ")
}

func participantList(participants []model.Actor) string {
	if len(participants) == 0 {
		return ""
	}
	names := make([]string, 0, len(participants))
	for _, participant := range participants {
		names = append(names, participant.Kind+":"+participant.ID)
	}
	sort.Strings(names)
	return " (the document's other participants: " + strings.Join(names, ", ") + ")"
}

func (s *Service) lostWriteParticipants(room string, actor *model.Actor, answers []roomAnswer) []model.Actor {
	participants := make(map[string]model.Actor)
	for _, connected := range s.connectedActors(room) {
		participants[actorKey(connected)] = connected
	}
	for _, answer := range answers {
		for _, connected := range answer.actors {
			participants[actorKey(connected)] = connected
		}
	}
	if actor != nil {
		delete(participants, actorKey(*actor))
	}
	return actorSlice(participants)
}
