package docs

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func anotherBuildServes(ctx context.Context, q store.Queryer) (bool, error) {
	var live []processes.Process
	ahead := false
	if tx, inTransaction := q.(pgx.Tx); inTransaction {
		live, ahead = queueFor(ctx, tx).takeLiveAhead()
	}
	if !ahead {
		var err error
		if live, err = processes.Live(ctx, q); err != nil {
			return false, err
		}
	}
	left := answersLeftTheMarkdown()
	for _, process := range live {
		if process.SchemaVersion < left {
			return true, nil
		}
	}
	return false, nil
}

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
type blockWriteReads struct {
	ledger  *Ledger
	room    string
	live    []processes.Process
	members *roomMembersRead
}

// kept for one release: roll-window-attributes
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
	processes.QueueLive(b, &r.live)
	if r.ledger.liveWriteFor(r.room) == nil {
		r.members = &roomMembersRead{}
		queueRoomQueryMembers(b, r.room, true, r.members)
	}
}

func (r *blockWriteReads) keep() {
	r.ledger.liveAhead = &r.live
	if r.members != nil {
		if r.ledger.membersAhead == nil {
			r.ledger.membersAhead = make(map[string]roomMembersRead, 1)
		}
		r.ledger.membersAhead[r.room] = *r.members
	}
}

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func (l *Ledger) takeLiveAhead() ([]processes.Process, bool) {
	if l == nil || l.sealed || l.liveAhead == nil {
		return nil, false
	}
	live := *l.liveAhead
	l.liveAhead = nil
	return live, true
}

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func (l *Ledger) takeMembersAhead(room string) (roomMembersRead, bool) {
	if l == nil || l.sealed {
		return roomMembersRead{}, false
	}
	read, ahead := l.membersAhead[room]
	delete(l.membersAhead, room)
	return read, ahead
}

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func (l *Ledger) dropMembersAhead(room string) {
	if l != nil {
		delete(l.membersAhead, room)
	}
}

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func answersLeftTheMarkdown() int {
	if versions, declared := (pmdoc.Element{Kind: pmdoc.TypedBlockElement, Name: "decision"}).Versions(); declared {
		return versions.Since
	}
	return pmdoc.SchemaVersion()
}

// kept for one release: stored-ask-state
func keptAskState(schema pmdoc.SchemaContext, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	if ask.State == asks.StateOpen {
		ask.State = ""
	}
	return rollWindowAskWrite(schema, ask, copied, false)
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
func shownAsks(ctx context.Context, tx pgx.Tx, twoBuilds bool, read blockAsks) (func(model.Ask) model.Ask, error) {
	// kept for one release: roll-window-attributes
	if twoBuilds {
		return func(ask model.Ask) model.Ask { return ask }, nil
	}
	nodes, err := askNodeAnswers(ctx, tx, read.askIDs())
	if err != nil {
		return nil, err
	}
	return func(ask model.Ask) model.Ask { return keptFromItsNode(ask, nodes) }, nil
}

func fleetAskAttributes(schema pmdoc.SchemaContext, twoBuilds bool, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	// kept for one release: roll-window-attributes
	if twoBuilds {
		return rollWindowAskAttributes(schema, true, ask, copied)
	}
	// kept for one release: stored-ask-state
	return keptAskState(schema, ask, copied)
}

// kept for one release: roll-window-attributes
func rollWindowAskAttributes(schema pmdoc.SchemaContext, twoBuilds bool, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	if !twoBuilds {
		return nil
	}
	return rollWindowAskWrite(schema, ask, copied, true)
}

// kept for one release: roll-window-attributes
func rollWindowAskAttributesWithheld(schema pmdoc.SchemaContext, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	return rollWindowAskWrite(schema, ask, copied, false)
}

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func rollWindowAskWrite(schema pmdoc.SchemaContext, ask model.Ask, copied string, words bool) func(*pmdoc.Node) bool {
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
		if words {
			view.SetSelected(ask.Answer.Selected)
			if ask.Answer.Text != nil {
				view.SetAnswer(*ask.Answer.Text)
			}
		}
	}
	return func(node *pmdoc.Node) bool {
		changed := false
		for _, name := range schema.ServerAttributesInMarkdown(node.Type) {
			want, wanted := desired[name]
			got, held := node.Attrs.Block[name]
			if !wanted {
				if held {
					delete(node.Attrs.Block, name)
					changed = true
				}
				continue
			}
			if items, list := want.([]string); list {
				if previous, ok := got.([]string); ok && previous != nil && slices.Equal(previous, items) {
					continue
				}
				want = append([]string{}, items...)
			} else if held && got == want {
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

// kept for one release: roll-window-attributes
func holdsAnswerWords(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	_, selected := view.Selected()
	_, answered := view.Answer()
	return selected || answered
}

// kept for one release: roll-window-attributes
func grownBy(schema pmdoc.SchemaContext, document rendering, from, to *pmdoc.Node) (rendering, error) {
	was, _, err := renderTreeForSchema(schema, &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{from}})
	if err != nil {
		return rendering{}, err
	}
	is, _, err := renderTreeForSchema(schema, &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{to}})
	if err != nil {
		return rendering{}, err
	}
	return rendering{bytes: document.bytes + len(is) - len(was), measured: document.measured}, nil
}

// kept for one release: roll-window-attributes
func answerHasRoom(schema pmdoc.SchemaContext, tree, block *pmdoc.Node, attrs pmdoc.Attrs) (bool, error) {
	markdown, _, err := renderTreeForSchema(schema, tree)
	if err != nil {
		return false, err
	}
	document := renderingOf(schema, markdown)
	answered := *block
	answered.Attrs = attrs
	grown, err := grownBy(schema, document, block, &answered)
	if err != nil {
		return false, err
	}
	return weigh(document, grown) == nil, nil
}

// kept for one release: roll-window-attributes
func withoutIndexes[T any](items []T, dropped map[int]bool) []T {
	if len(dropped) == 0 {
		return items
	}
	kept := items[:0]
	for index, item := range items {
		if !dropped[index] {
			kept = append(kept, item)
		}
	}
	return kept
}

func withoutStoredAskAttributes(schema pmdoc.SchemaContext) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool {
		changed := false
		for _, name := range schema.ServerAttributesInMarkdown(node.Type) {
			if _, held := node.Attrs.Block[name]; held {
				delete(node.Attrs.Block, name)
				changed = true
			}
		}
		return changed
	}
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
func askBlocksWithAnAsk(ctx context.Context, tx pgx.Tx, document string, schema pmdoc.SchemaContext, tree *pmdoc.Node) (map[string]bool, error) {
	blocks, _ := readableAskBlocks(schema, tree)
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

func askReadableWrite(schema pmdoc.SchemaContext, twoBuilds bool, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	return askReadableWith(fleetAskAttributes(schema, twoBuilds, ask, copied))
}

// kept for one release: roll-window-attributes
func askReadableWriteWithheld(schema pmdoc.SchemaContext, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	return askReadableWith(rollWindowAskAttributesWithheld(schema, ask, copied))
}

func askReadableWith(keep func(*pmdoc.Node) bool) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool {
		changed := clearAskInvalidAttribute(node)
		return keep(node) || changed
	}
}
