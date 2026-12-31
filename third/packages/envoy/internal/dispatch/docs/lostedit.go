package docs

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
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

func authoredClock(ctx context.Context, artifactID string, txn *crdt.Transaction) uint64 {
	live := joinedLiveWrite(ctx, artifactID)
	if live == nil || txn == nil {
		return 0
	}
	return txn.StateVector()[live.clientID]
}

func recordInsertedText(
	ctx context.Context,
	artifactID, suggestion string,
	rejected bool,
	fragment *crdt.YXmlFragment,
	since uint64,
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
	inserted, err := pmdoc.AuthoredTextRuns(fragment, live.clientID, since, nil)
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
		ledgerFrom(ctx).stageLoss(live, check)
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
	standing, err := roomowner.Read(ctx, s.queryFrom(ctx), room)
	if err != nil {
		return fmt.Errorf("read the document's owner to judge the write: %w", err)
	}
	answers, askErr := s.askRoomOwner(ctx, standing, roombus.QueryShare)
	if askErr != nil {
		s.log().Warn("dispatch: judge a lost write with the room answers received before the owner's query ended",
			"room", room, "error", askErr)
	}
	if len(lost) == 0 && sharedAnyUpdates(answers) {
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
	live := s.residentRoomForWrite(write)
	if live == nil || !s.committedSince(write.artifactID, live, write.point) {
		return nil, nil
	}
	lost, applyErr, readErr := lostInState(write.loss, live, statePastTheRoom(live, write))
	if applyErr != nil {
		return nil, applyErr
	}
	return lost, readErr
}

func statePastTheRoom(live *crdt.Doc, write *liveWrite) [][]byte {
	priors := write.priors()
	if write.private == nil {
		return priors
	}
	held := crdt.EncodeStateAsUpdateV1(write.private, live.StateVector())
	return append([][]byte{held}, priors...)
}

func (s *Service) lossJudgementDocument(write *liveWrite) (*crdt.Doc, error) {
	state, err := s.writeStateDocument(write)
	if err != nil || state == nil {
		return nil, err
	}
	live := s.residentRoomForWrite(write)
	if live == nil || !write.cold {
		return state, nil
	}
	if err := crdt.ApplyUpdateV1(state, crdt.EncodeStateAsUpdateV1(live, state.StateVector()), nil); err != nil {
		return nil, fmt.Errorf("merge the room into the state judging a write's loss: %w", err)
	}
	return state, nil
}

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
