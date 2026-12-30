package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// kept for one release: stored-ask-state
type blockWriteReads struct {
	ledger  *Ledger
	room    string
	members *roomMembersRead
}

// kept for one release: stored-ask-state
func readAheadOfBlockWrite(ctx context.Context, tx pgx.Tx, artifactID string) (*blockWriteReads, error) {
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return nil, nil
	}
	owner, _, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil || owner.Retired {
		return nil, err
	}
	return &blockWriteReads{ledger: ledger, room: artifactID}, nil
}

func (r *blockWriteReads) queue(b *pgx.Batch) {
	if r.ledger.liveWriteFor(r.room) == nil {
		r.members = &roomMembersRead{}
		queueRoomQueryMembers(b, r.room, true, r.members)
	}
}

func (r *blockWriteReads) keep() {
	if r.members != nil {
		if r.ledger.membersAhead == nil {
			r.ledger.membersAhead = make(map[string]roomMembersRead, 1)
		}
		r.ledger.membersAhead[r.room] = *r.members
	}
}

// kept for one release: stored-ask-state
func (l *Ledger) takeMembersAhead(room string) (roomMembersRead, bool) {
	if l == nil || l.writes.Sealed() {
		return roomMembersRead{}, false
	}
	read, ahead := l.membersAhead[room]
	delete(l.membersAhead, room)
	return read, ahead
}

// kept for one release: stored-ask-state
func (l *Ledger) dropMembersAhead(room string) {
	if l != nil {
		delete(l.membersAhead, room)
	}
}

// kept for one release: stored-ask-state
func keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool {
	if ask.State == asks.StateOpen {
		ask.State = ""
	}
	var desired pmdoc.BlockValues
	view := pmdoc.AskOfValues(&desired)
	if ask.State != "" {
		view.SetState(pmdoc.AskState(ask.State))
	}
	if copied != "" {
		view.SetCopiedFrom(ask.ID)
		view.SetCopiedFromDocument(copied)
	}
	if ask.State == asks.StateAnswered && ask.Answer != nil {
		if ask.Answer.User != "" {
			view.SetAnsweredBy(ask.Answer.User)
		}
		if !ask.Answer.At.IsZero() {
			view.SetAnsweredAt(asks.AnsweredAtValue(ask.Answer.At))
		}
	}
	return func(node *pmdoc.Node) bool {
		changed := false
		for _, name := range pmdoc.ServerAttributesInMarkdown(node.Type) {
			want, wanted := desired[name]
			got, held := node.Attrs.Block[name]
			if !wanted {
				if held {
					delete(node.Attrs.Block, name)
					changed = true
				}
				continue
			}
			if held && got == want {
				continue
			}
			if node.Attrs.Block == nil {
				node.Attrs.Block = make(pmdoc.BlockValues, len(desired))
			}
			node.Attrs.Block[name] = want
			changed = true
		}
		return changed
	}
}

// kept for one release: stored-ask-state
func withoutUnkeptAskAttributes(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	changed := view.ClearSelected()
	changed = view.ClearAnswer() || changed
	if state, _ := view.State(); state == pmdoc.AskStateOpen {
		changed = view.ClearState() || changed
	}
	return changed
}

// kept for one release: stored-ask-state
func onItsNode(ask model.Ask, nodes map[string]askNodeAnswer) model.Ask {
	held, stated := nodes[ask.ID]
	if !stated {
		return ask
	}
	ask.State, ask.Answer = held.State, nil
	if held.State == asks.StateAnswered {
		ask.Answer = &model.AskAnswer{User: held.AnsweredBy, Selected: held.Selected, Text: held.Answer}
		if held.AnsweredAt != nil {
			ask.Answer.At = *held.AnsweredAt
		}
	}
	return ask
}

// kept for one release: stored-ask-state
// kept for one release: catch-up
func keptFromItsNode(ask model.Ask, nodes map[string]askNodeAnswer) model.Ask {
	if held, stated := nodes[ask.ID]; stated && !held.planned && (held.State != ask.State || answeredOtherwise(ask, held.NodeAnswer)) {
		return ask
	}
	return onItsNode(ask, nodes)
}

// kept for one release: stored-ask-state
// kept for one release: catch-up
func answeredOtherwise(ask model.Ask, node asks.NodeAnswer) bool {
	return ask.State == asks.StateAnswered && ask.Answer != nil && !node.Gave(*ask.Answer)
}

// kept for one release: stored-ask-state
func shownAsks(ctx context.Context, tx pgx.Tx, read blockAsks) (func(model.Ask) model.Ask, error) {
	nodes, err := askNodeAnswers(ctx, tx, read.askIDs())
	if err != nil {
		return nil, err
	}
	return func(ask model.Ask) model.Ask { return keptFromItsNode(ask, nodes) }, nil
}

// kept for one release: stored-ask-state
func holdsAnswerWords(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	_, selected := view.Selected()
	_, answered := view.Answer()
	return selected || answered
}

func withoutStoredAskAttributes(node *pmdoc.Node) bool {
	changed := false
	for _, name := range pmdoc.ServerAttributesInMarkdown(node.Type) {
		if _, held := node.Attrs.Block[name]; held {
			delete(node.Attrs.Block, name)
			changed = true
		}
	}
	return changed
}

// kept for one release: stored-ask-state
func holdsKeptAskAttribute(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	state, hasState := view.State()
	_, hasAnswerer := view.AnsweredBy()
	_, hasTime := view.AnsweredAt()
	_, hasSource := view.CopiedFrom()
	_, hasSourceDocument := view.CopiedFromDocument()
	return (hasState && state != pmdoc.AskStateOpen) || hasAnswerer || hasTime || hasSource || hasSourceDocument
}

// kept for one release: stored-ask-state
func askBlocksWithAnAsk(ctx context.Context, tx pgx.Tx, document string, tree *pmdoc.Node) (map[string]bool, error) {
	blocks := readableAskBlocks(tree)
	read, err := readBlockAsks(ctx, tx, document, nil, blocks, readCopiedAskSources)
	if err != nil {
		return nil, err
	}
	withAsk := make(map[string]bool, len(read.rows)+len(read.sources))
	for id := range read.rows {
		withAsk[id] = true
	}
	for id := range read.sources {
		withAsk[id] = true
	}
	return withAsk, nil
}

func askReadableWrite(ask model.Ask, copied string) func(*pmdoc.Node) bool {
	// kept for one release: stored-ask-state
	keep := keptAskState(ask, copied)
	return func(node *pmdoc.Node) bool {
		changed := clearAskInvalidAttribute(node)
		return keep(node) || changed
	}
}
