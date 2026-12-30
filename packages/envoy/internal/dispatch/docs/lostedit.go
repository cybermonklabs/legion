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
		live.loss = check
	}
	return nil
}

func (s *Service) recheckEditPrecondition(ctx context.Context, room string, ops []model.EditOp, precondition *model.EditPrecondition) error {
	edit, prepared := ctx.Value(preloadedEditKey{}).(*preloadedEdit)
	if !prepared || edit.artifactID != room {
		return nil
	}
	write, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), room)
	if err != nil {
		return err
	}
	fork, err := s.forkLive(ctx, write)
	if err != nil {
		return err
	}
	answers, _, err := s.roomQueries.ask(ctx, s.queryFrom(ctx), room, roomQueryShare)
	if err != nil {
		return err
	}
	write.shared, write.sharedBeforeGuard = answers, true
	merged, err := s.mergedSinceRead(write)
	if err != nil {
		return err
	}
	base := merged
	if base == nil {
		base = fork
	}
	shared, err := withSharedUpdates(s.logger, room, base, answers)
	if err != nil {
		return err
	}
	if shared == nil {
		shared = merged
	}
	if shared == nil {
		return nil
	}
	tree, err := treeOf(shared)
	if err != nil {
		return err
	}
	_, err = checkEditPrecondition(tree, *precondition)
	return adviseRemovedPreconditionBlock(newBatchTree(tree), ops, err)
}

func (s *Service) refuseLostWrite(ctx context.Context, room string, write *liveWrite, actor *model.Actor) error {
	if write.loss == nil {
		return nil
	}
	merged, err := s.mergedSinceRead(write)
	if err != nil {
		return err
	}
	var lost []int
	if merged != nil {
		if lost, err = write.loss.lost(merged); err != nil {
			return err
		}
	}
	answers := write.shared
	if !write.sharedBeforeGuard {
		answers, _, err = s.roomQueries.ask(ctx, s.queryFrom(ctx), room, roomQueryShare)
		if err != nil {
			return err
		}
	}
	if len(lost) == 0 {
		judged := merged
		if judged == nil {
			judged = write.fork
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
	scratch, err := withSharedUpdates(logger, room, base, answers)
	if err != nil || scratch == nil {
		return nil, err
	}
	return check.lost(scratch)
}

func withSharedUpdates(logger *slog.Logger, room string, base *crdt.Doc, answers []roomAnswer) (*crdt.Doc, error) {
	var scratch *crdt.Doc
	for _, answer := range answers {
		if len(answer.updates) == 0 {
			continue
		}
		if scratch == nil {
			scratch = newDocumentCopy()
			if err := crdt.ApplyUpdateV1(scratch, crdt.EncodeStateAsUpdateV1(base, nil), nil); err != nil {
				return nil, fmt.Errorf("copy a write's fork to judge it against the other processes' rooms: %w", err)
			}
		}
		if err := crdt.ApplyUpdateV1(scratch, answer.updates, nil); err != nil {
			logTo(logger).Warn("dispatch: apply another process's not-yet-stored updates to judge a write's loss; judging without them",
				"room", room, "process", answer.process, "error", err)
		}
	}
	return scratch, nil
}

func (s *Service) mergedSinceRead(write *liveWrite) (*crdt.Doc, error) {
	live := s.residentRoomForWrite(write)
	if live == nil || !s.committedSince(write.artifactID, live, write.point) {
		return nil, nil
	}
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
