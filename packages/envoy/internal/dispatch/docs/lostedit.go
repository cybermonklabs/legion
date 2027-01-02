package docs

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type lossCheck struct {
	client     crdt.ClientID
	since      uint64
	blocks     []map[string]struct{}
	inserted   pmdoc.AuthoredText
	holders    pmdoc.TextHolders
	whole      bool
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

func authoredClock(ctx context.Context, artifactID string, doc *crdt.Doc) uint64 {
	live := joinedLiveWrite(ctx, artifactID)
	if live == nil || doc == nil {
		return 0
	}
	return doc.StateVector()[live.clientID]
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

func (s *Service) refuseOthersChanges(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, actor *model.Actor) error {
	if write.written.Empty() && write.loss == nil {
		return nil
	}
	answers, err := s.unstoredElsewhere(ctx, tx, write, s.roomAnswerWait())
	if err != nil {
		return err
	}
	if err := s.refuseChangedByOthers(write, answers); err != nil {
		return err
	}
	return s.refuseLostWrite(ctx, room, write, actor, answers)
}

func (s *Service) refuseLostWrite(ctx context.Context, room string, write *liveWrite, actor *model.Actor, answers []roombus.Answer) error {
	if write.loss == nil {
		return nil
	}
	lost, err := s.lostOfWrite(ctx, room, write, answers)
	if err != nil || len(lost) == 0 {
		return err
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

func (s *Service) lostOfWrite(ctx context.Context, room string, write *liveWrite, answers []roombus.Answer) ([]int, error) {
	if write.fork == nil {
		if lost, judged, err := s.lostInRoom(write, sharedUpdates(answers)); judged || err != nil {
			return lost, err
		}
		if _, err := s.forkLive(ctx, write); err != nil {
			return nil, err
		}
	}
	judged, moved := write.fork, s.movedSinceRead(write)
	var lost []int
	var err error
	if moved != nil && !write.loss.standsIn(moved, s.fragmentOf(moved), write.fork) {
		if judged, err = s.mergedInto(moved, write); err != nil {
			return nil, err
		}
		if lost, err = write.loss.lost(judged); err != nil {
			return nil, err
		}
		moved = nil
	}
	shared := sharedUpdates(answers)
	if len(lost) == 0 && len(shared) > 0 && (judged != write.fork || !write.loss.standsAfter(shared, write.fork)) {
		if moved != nil {
			if judged, err = s.mergedInto(moved, write); err != nil {
				return nil, err
			}
		}
		if lost, err = lostWithSharedUpdates(s.logger, room, write.loss, judged, answers); err != nil {
			return nil, err
		}
	}
	return lost, nil
}

func sharedUpdates(answers []roombus.Answer) [][]byte {
	var updates [][]byte
	for _, answer := range answers {
		if len(answer.Updates) > 0 {
			updates = append(updates, answer.Updates)
		}
	}
	return updates
}

func lostWithSharedUpdates(logger *slog.Logger, room string, check *lossCheck, base *crdt.Doc, answers []roombus.Answer) ([]int, error) {
	var scratch *crdt.Doc
	for _, answer := range answers {
		if len(answer.Updates) == 0 {
			continue
		}
		if scratch == nil {
			scratch = newDocumentCopy()
			if err := crdt.ApplyUpdateV1(scratch, crdt.EncodeStateAsUpdateV1(base, nil), nil); err != nil {
				return nil, fmt.Errorf("copy a write's fork to judge it against the other processes' rooms: %w", err)
			}
		}
		if err := crdt.ApplyUpdateV1(scratch, answer.Updates, nil); err != nil {
			logTo(logger).Warn("dispatch: apply another process's not-yet-stored updates to judge a write's loss; judging without them",
				"room", room, "process", answer.Process, "error", err)
		}
	}
	if scratch == nil {
		return nil, nil
	}
	return check.lost(scratch)
}

func (s *Service) movedSinceRead(write *liveWrite) *crdt.Doc {
	live := s.residentRoomForWrite(write)
	if live == nil || !s.committedSince(write.artifactID, live, write.point) {
		return nil
	}
	return live
}

func (c *lossCheck) standsIn(live *crdt.Doc, fragment *crdt.YXmlFragment, fork *crdt.Doc) (stands bool) {
	holders, whole := c.inserted.Holders(fork.GetXmlFragment(fragmentName), c.client, c.since)
	if !whole || parks(live) {
		return false
	}
	live.View(func(view *crdt.ApplyView) { stands = holders.StandIn(fragment, view.StateVector()) })
	return stands
}

func (c *lossCheck) standsAfter(updates [][]byte, fork *crdt.Doc) (stands bool) {
	fragment, seen := fork.GetXmlFragment(fragmentName), fork.StateVector()
	holders, whole := c.inserted.Holders(fragment, c.client, c.since)
	if !whole {
		return false
	}
	_, err := fork.Speculate(fork.ClientID(), updates, func(txn *crdt.Transaction) error {
		stands = len(txn.EncodePendingAsUpdateV1()) == 0 && holders.StandIn(fragment, seen)
		return nil
	})
	return err == nil && stands
}

func (s *Service) mergedInto(live *crdt.Doc, write *liveWrite) (*crdt.Doc, error) {
	state, _, _, err := s.readPoint(write.artifactID, live)
	if err != nil {
		return nil, err
	}
	merged := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(merged, state, nil); err != nil {
		return nil, fmt.Errorf("read the room for the lost-write check: %w", err)
	}
	if err := crdt.ApplyUpdateV1(merged, crdt.EncodeStateAsUpdateV1(write.fork, merged.StateVector()), nil); err != nil {
		return nil, fmt.Errorf("merge the write with the room for the lost-write check: %w", err)
	}
	return merged, nil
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
	written := make(map[string]struct{}, len(c.inserted))
	for block := range c.inserted {
		written[block] = struct{}{}
	}
	held, err := pmdoc.AuthoredTextRuns(fragment, c.client, c.since, written)
	if err != nil {
		return nil, documentSchemaError(err)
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

func (s *Service) lostWriteParticipants(room string, actor *model.Actor, answers []roombus.Answer) []model.Actor {
	participants := make(map[string]model.Actor)
	for _, connected := range s.connectedActors(room) {
		participants[actorKey(connected)] = connected
	}
	for _, answer := range answers {
		for _, connected := range answer.Actors {
			participants[actorKey(connected)] = connected
		}
	}
	if actor != nil {
		delete(participants, actorKey(*actor))
	}
	return actorSlice(participants)
}
