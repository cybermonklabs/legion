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

// A person's answer is held once, on the ask's node, and no reader of this build reads it from an
// attribute of an ask block. The release before this one kept a second copy in the block: the
// ask's state, who answered it, when, what they chose and wrote, and, on a copy of an ask on
// another document, the ask and the document it was copied from. A page of that release still
// reads them from the block, so while a process of it serves beside one of this build, settlement
// keeps them in step with the asks row, which both builds write (rollWindowAskAttributes). Once
// processes.Live shows the whole fleet on one build, the fleet guard (anotherBuildServes), read at
// each write, makes every write keep only what a stored version's readers of that release still
// read - the state of an ask that is not open, for an answered ask who answered and when, and a
// copy's provenance (keptAskState) - and take the answer's words and selection out of the live
// document. The text routes take all eight off what they serve this build's readers
// (TextWithAsks). The schema declares them as it always did, so the build before compiles the
// store's schema as it compiles its own; only `invalid` is declared `markdown: false`, never
// reaches stored bytes, and stays in the live tree for the ask card to read. A version that
// differs from the approved one in these attributes alone carries its approval (R5, carryVerdict).

// anotherBuildServes reports whether processes.Live, read through q, lists a process of a build
// that still reads an ask's state and answer from the attributes of its block: one whose
// registered schema version is below the version at which answers left the markdown
// (answersLeftTheMarkdown). That version is fixed: the `decision` type's since, the version of the
// release that took the answer out of the markdown. A process of a release below it makes two
// builds, and so does a process of a build older still, which registers no schema number at all
// and whose row holds the column's default, 0 (processes.Process.PredatesFleetColumns). A process
// at that version or past it - this build's among them, whatever version its own schema reads -
// reads every answer from the server, as this build does, so to this guard the fleet is one
// build however many commits and schema versions it serves: a later release, which still holds
// this guard, reads a process of this release as one of its own fleet rather than as a reader of
// block attributes, and writes them back into nobody's documents.
//
// The rule reads the schema numbers, never the commits among themselves, for two reasons. This
// process writes documents before it registers - main restores the decided wordings, repairs the
// issues' asks and starts settlement's resumption before joinRegistry - and after a lapsed
// heartbeat drops its row from the live window, and a fleet of base processes alone lists one
// commit then, though the base's pages read every block's attributes. And a later release deployed
// over this one lists two commits while both read answers from the server, so comparing commits
// would open a roll window that serves no page. The decisions step compares commits with its own
// (DecisionStep.anotherBuildLive), since any other build, whatever schema it reads, can write a
// row without its node; this guard is the ask attributes' alone. A database no process registers
// in, as a docs test's is, lists none and holds no other build either.
//
// Where q is the transaction a ledger queues the writes of (queueFor), the live processes are the
// ones an answer's or a resolution's copies read read ahead of its block write where it did
// (blockWriteReads), which this takes rather than reading them again.
//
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

// blockWriteReads are the reads the write of a block ask's state into its block makes
// (KeepAskBlockInStep) after its retire check and before any lock of the document, which every
// route that makes that write sends ahead of it with its copies read (SettleCopiesOf,
// lockedCopiesOf), one round trip, and keeps on the ledger for it: the live processes
// anotherBuildServes reads (processes.QueueLive), and, where the transaction holds no write to the
// document yet, the room-sync members its live write's flush reads, with whether this connection
// holds the document's lock (flushOtherRooms, queueRoomQueryMembers). The copies read comes after
// the document owner's lock and the copy lock, and before the document's lock, where the write
// reads them too. Each is taken by the first read it stands in for (Ledger.takeLiveAhead,
// Ledger.takeMembersAhead), and the members are dropped once the transaction takes the
// document's lock (lockDocumentRoom), which their read no longer answers for.
//
// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
type blockWriteReads struct {
	ledger  *Ledger
	room    string
	live    []processes.Process
	members *roomMembersRead
}

// readAheadOfBlockWrite takes, in tx, the owner's lock of the document artifactID, whose ask block
// KeepAskBlockInStep writes next, with the read beside it of whether the issue is open and the
// document retired (lockArtifactOwner): the first lock and read that write makes, which the ledger
// keeps for its retire check and its live write. It answers the reads that write makes after them
// (blockWriteReads), for the copies read before it to send in its batch, and nil, with no lock
// taken, where no ledger queues tx's writes. A retired document's block is written nothing, so
// its reads answer nil too.
//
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

// queue queues the reads in b.
func (r *blockWriteReads) queue(b *pgx.Batch) {
	processes.QueueLive(b, &r.live)
	if r.ledger.liveWriteFor(r.room) == nil {
		r.members = &roomMembersRead{}
		queueRoomQueryMembers(b, r.room, true, r.members)
	}
}

// keep keeps on the ledger what the reads found, once the batch that held them has run.
func (r *blockWriteReads) keep() {
	r.ledger.liveAhead = &r.live
	if r.members != nil {
		if r.ledger.membersAhead == nil {
			r.ledger.membersAhead = make(map[string]roomMembersRead, 1)
		}
		r.ledger.membersAhead[r.room] = *r.members
	}
}

// takeLiveAhead is the live processes a copies read read ahead of a block write (blockWriteReads),
// which it takes; false where none was read, and once the write phase has begun.
//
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

// takeMembersAhead is the room-sync members of room a copies read read ahead of a block write
// (blockWriteReads), which it takes; false where none was read, and once the write phase has
// begun.
//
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

// dropMembersAhead drops the room-sync members of room read ahead of a block write
// (blockWriteReads), once the transaction has taken room's lock (lockDocumentRoom).
//
// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func (l *Ledger) dropMembersAhead(room string) {
	if l != nil {
		delete(l.membersAhead, room)
	}
}

// answersLeftTheMarkdown is the schema version from which no build reads an ask's answer from
// its block: the version that introduced the `decision` type, read off the installed schema (its
// since), the version of the release that took the answer out of the markdown. The rule bounds
// the fleet at the `decision` type's since and not at this build's own version, which a later
// bump of the block schema moves past it: a process at that since reads every answer from the
// server and counts as this fleet, and one below it does not. A later schema keeps that since as
// it keeps every element's, so the number does not move with the build reading it. A manifest
// that declares no `decision` type - only one a test installs in place of this build's - bounds
// the fleet at its own version. It serves anotherBuildServes alone, and goes with it.
//
// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func answersLeftTheMarkdown() int {
	if versions, declared := (pmdoc.Element{Kind: pmdoc.TypedBlockElement, Name: "decision"}).Versions(); declared {
		return versions.Since
	}
	return pmdoc.SchemaVersion()
}

// keptAskState is the write of an ask block's stored attributes once the fleet is one build, for
// the readers of the release before that read a stored version: that release's
// `dispatch request-approval` judges each ask block by the `state` the latest version's opener
// holds (refuseOpenDecisionBlocks), reads an opener that holds none as open, and refuses for good
// a decided block whose opener holds none; and its pages draw a stored version's ask from the
// block, an opener with no state as open. So every version written once the fleet is one build
// keeps, in step with ask - the block's own ask, or the ask of another document it is a copy of,
// whose document's address is copied - the state where the ask is not open (answered or resolved,
// a decline among the resolved), and none where it is open, which both of those readers read as
// open already; for an answered ask who answered and when; and for a copy, whatever its state,
// that ask and its document. That is the block that release wrote where its document had no room
// for the answer (rollWindowAskAttributesWithheld) but for an open ask's state, and the carry's
// agreement reads either as in step with the ask (askAgreesWithItsNode, copyAgreesWithItsSource).
// The answer's words and selection are left out. It reports whether it changed the
// block. Every write of an ask's state makes it on a fleet of one build as it makes
// rollWindowAskAttributes while two builds serve: the answer, resolve and decline routes
// (KeepAskBlockInStep), an issue's close and reopen (WriteIssueAskStates; the reopen takes the
// state off again) and settlement (askReadableWrite), so each decision settles into a version
// whose opener the release before's reader answers as that release did.
//
// kept for one release: stored-ask-state
func keptAskState(ask model.Ask, copied string) func(*pmdoc.Node) bool {
	if ask.State == asks.StateOpen {
		ask.State = ""
	}
	return rollWindowAskWrite(ask, copied, false)
}

// withoutUnkeptAskAttributes takes off node, an ask block, what no version written once the fleet
// is one build holds - the answer's words and selection, and an open state, which a
// version keeps of no ask (keptAskState) - and reports whether it held any. It is that write, for
// a block that has an ask (askBlocksWithAnAsk), of a writer that reads no ask's state: a version
// written without settling (storableVersionTree) and the decisions step's restore (writePresent,
// and movedBlockOf for a block a row of the spec names; a copy movedBlockOf moves takes its
// source's kept form from the source's node instead). The rest stays as the live tree holds it,
// which every write of an ask's state keeps in step with it (keptAskState).
//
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

// onItsNode is ask, a row of the asks table, with its state and answer as its node holds them
// (askNodeAnswers, read into nodes by ask id), each one the node holds no value of left empty, so
// a write takes it off the block. An ask whose row names no node is absent from nodes, which
// askNodeAnswers fills only for a row that names its node and for an ask whose change the
// transaction plans (plannedAskNodeAnswer), and it is kept as its row holds it, its answer's only
// record, the rule asks.NodeAnswer.ApplyTo follows: an ask a process of the release before wrote,
// until the boot step's backfill marks it, and an ask on a document whose address is past the
// store's bound, whose row no write marks (graphstore.AskFacts). The decisions step's catch-up
// catches up only a row this build marked, so such a row owes it nothing, and the rule is the
// kept state's alone. onItsNode is what the carry reads a version's ask blocks against
// (asksAgreeWithTheirNodes), which so reads an ask whose row names no node as its row holds it
// too, and what settlement and an issue's ask-state writes keep once the fleet is one build
// wherever the node the row names is not behind the row (keptFromItsNode).
//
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

// keptFromItsNode is ask, a row of the asks table, as a write on a fleet of one build keeps it on
// the ask's blocks (keptAskState): as onItsNode reads it, but as the row holds it where the node
// the row names is behind the row. The one writer of an answer state writes the row and the node
// in one transaction (asks.Settle), so the two differ only where a process of the release before
// wrote the row alone, before the decisions step's catch-up states it on the node at its next
// tick: an answer, a change of an answer, a resolution or a reopen that release wrote into the row
// of an ask whose node holds another state or answer, or none, as the node of an ask this build
// opened holds none. There the row is the newer of the two, and a node that holds no answer state,
// another state than the row's, or for an answered ask another answer (answeredOtherwise), that no
// change the transaction plans puts there (askNodeAnswer.planned), is behind it. That release's
// last process can leave the fleet before the tick, and a version written in between keeps the
// state, the answerer and the time that release recorded, which its CLI and pages read off the
// version (R5), where the node's would take them off for good, since the catch-up writes no
// version. Once the node is caught up it holds the row's state and answer, and the node decides
// (R3), so this comparison serves nothing once the catch-up's last pass has run clean. An ask whose
// row names no node is not compared here: onItsNode keeps it as its row holds it.
//
// kept for one release: stored-ask-state
// kept for one release: catch-up
func keptFromItsNode(ask model.Ask, nodes map[string]askNodeAnswer) model.Ask {
	if held, stated := nodes[ask.ID]; stated && !held.planned && (held.State != ask.State || answeredOtherwise(ask, held.NodeAnswer)) {
		return ask
	}
	return onItsNode(ask, nodes)
}

// answeredOtherwise reports whether node, the node of ask, a row of the asks table that holds it
// answered, holds another answer than the row: the node does not hold the row's answer as given
// (asks.NodeAnswer.Gave), the same person's at the same time. The release before lets a person
// change an answer while the ask stays answered, with a new time, and writes the change into the
// row alone, so such a node is behind the row as one in another state is (keptFromItsNode).
//
// kept for one release: stored-ask-state
// kept for one release: catch-up
func answeredOtherwise(ask model.Ask, node asks.NodeAnswer) bool {
	return ask.State == asks.StateAnswered && ask.Answer != nil && !node.Gave(*ask.Answer)
}

// shownAsks is how a write shows on its block each ask read holds, for the fleet as it stands
// (twoBuilds): while another build serves, as its row holds it; once the fleet is one build, as
// keptFromItsNode reads it off the nodes of read's asks (askNodeAnswers), which it reads then and
// only then. Settlement and an issue's ask-state writes read their blocks' asks through it
// (reconcileAskBlocks, readIssueAskStateWrites).
//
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

// fleetAskAttributes is the write of the attributes of an ask block for the fleet as it stands
// (twoBuilds), so no caller tells the two forms apart: while another build serves, the roll
// window's (rollWindowAskAttributes); once the fleet is one build, only what a version keeps
// (keptAskState). Each branch goes with the form it writes.
func fleetAskAttributes(twoBuilds bool, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	// kept for one release: roll-window-attributes
	if twoBuilds {
		return rollWindowAskAttributes(true, ask, copied)
	}
	// kept for one release: stored-ask-state
	return keptAskState(ask, copied)
}

// rollWindowAskAttributes is the write that keeps the attributes of an ask block in step with
// ask, its row, while another build serves (twoBuilds), as the release before keeps them: the
// state always; who answered, when, the options chosen (never a nil list, which renders as null
// from one tree and as [] from the room) and the words, for an answered ask; and for a copy, the
// ask and copied, the address of the document it is on. Each other attribute of the seven a
// version can store (pmdoc.ServerAttributesInMarkdown) is taken off. The write reports whether it changed the
// block, and is made again on the live document (repairLive). On a fleet of one build it is nil:
// each write then keeps only what a version keeps (keptAskState), which fleetAskAttributes answers
// in its place.
//
// The options chosen and the words are caller text, and a copy of them in a block grows its
// document as an edit does, so each write that makes that copy weighs it against what one upload
// may hold, as the release before does: the answer route (KeepAskBlockInStep) and settlement
// (withholdAnswersWithoutRoom) write a block whose answer the document has no room for without
// them (rollWindowAskAttributesWithheld), and the ask keeps the answer whole.
//
// kept for one release: roll-window-attributes
func rollWindowAskAttributes(twoBuilds bool, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	if !twoBuilds {
		return nil
	}
	return rollWindowAskWrite(ask, copied, true)
}

// rollWindowAskAttributesWithheld is rollWindowAskAttributes's write for a block whose answer the
// document has no room for: the block says who answered it and when, and carries neither the
// options chosen nor the words, as the release before wrote such a block.
//
// kept for one release: roll-window-attributes
func rollWindowAskAttributesWithheld(ask model.Ask, copied string) func(*pmdoc.Node) bool {
	return rollWindowAskWrite(ask, copied, false)
}

// rollWindowAskWrite is the write both of those make, with the answer's words where words. A value
// ask does not hold - no state, no answerer, no time, as an ask read off a node that holds none of
// them (onItsNode) - is taken off the block rather than written empty. It serves both kept writes,
// so it goes with the last of them.
//
// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func rollWindowAskWrite(ask model.Ask, copied string, words bool) func(*pmdoc.Node) bool {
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
			if items, list := want.([]string); list {
				if previous, ok := got.([]string); ok && previous != nil && slices.Equal(previous, items) {
					continue
				}
				// Stored selections are never null, and each block owns its slice.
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

// holdsAnswerWords reports whether an ask block carries a selection or answer text.
//
// kept for one release: roll-window-attributes
func holdsAnswerWords(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	_, selected := view.Selected()
	_, answered := view.Answer()
	return selected || answered
}

// grownBy is document, the rendering of a document holding the block from, grown by what to, the
// same block with other attributes, adds to the block's own rendering. An answer's words lengthen
// the block's directive line, which carries every attribute quoted, and make no element, so the
// document is measured as it was. A weight is no stored spelling, so each block renders with no
// search (renderUnsearched).
//
// kept for one release: roll-window-attributes
func grownBy(document rendering, from, to *pmdoc.Node) (rendering, error) {
	was, err := renderUnsearched(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{from}})
	if err != nil {
		return rendering{}, err
	}
	is, err := renderUnsearched(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{to}})
	if err != nil {
		return rendering{}, err
	}
	return rendering{bytes: document.bytes + len(is) - len(was), measured: document.measured}, nil
}

// answerHasRoom reports whether the document tree, which holds block, has room for block with
// attrs, the attributes an answer's words are written into (rollWindowAskAttributes), by what one
// upload may hold (weigh), weighed on its rendering with no search (renderUnsearched).
//
// kept for one release: roll-window-attributes
func answerHasRoom(tree, block *pmdoc.Node, attrs pmdoc.Attrs) (bool, error) {
	markdown, err := renderUnsearched(tree)
	if err != nil {
		return false, err
	}
	document := renderingOf(markdown)
	answered := *block
	answered.Attrs = attrs
	grown, err := grownBy(document, block, &answered)
	if err != nil {
		return false, err
	}
	return weigh(document, grown) == nil, nil
}

// withoutIndexes is items but those at the indexes dropped names, in their order, in items' own
// array.
//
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

// withoutStoredAskAttributes takes the seven attributes a version can store
// (pmdoc.ServerAttributesInMarkdown) off node, an ask block, and reports whether it held any: the write once
// the fleet is one build to a block whose ask no write knows - one settlement cannot read and no
// row indexes, one the decisions step moves that no row names and is no copy (movedBlockOf), or
// one a version or the decisions step's restore writes that has no ask row and is no copy
// (storableVersionTree, writePresent, withoutAsklessAskAttributes) - whose state is no ask's, a
// forged state or answerer among them where a browser put them on it.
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

// holdsKeptAskAttribute reports whether node, an ask block, holds an attribute a version keeps of
// an ask, which withoutUnkeptAskAttributes leaves on it - a state other than open, an answerer, a
// time or a copy's provenance (keptAskState) - and which a block that has no ask row and is no
// copy of an ask holds none of (askBlocksWithAnAsk).
//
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

// askBlocksWithAnAsk is the id of each ask block of tree, the document as a write of it read it,
// that has an ask (readBlockAsks): one an ask of document indexes, or a readable block that is a
// copy of an ask on another document of its owner, as the close's final sweep tells them apart
// (readIssueAskStateWrites). Every other ask block of tree has no ask row and is no copy of an
// ask, so once the fleet is one build it keeps none of the eight (R5), whatever its live tree
// gives it: the state="resolved" a closed issue's settlement or the close's sweep wrote while
// another build served (resolveUnindexedAskBlock), or what a browser put on it. The rows are read
// as the caller's transaction, which holds the document owner's lock, reads them, and the owner
// only where a block no row indexes is left to read the copies of. It opens no ask from what it
// reads, so it takes no copy lock.
//
// kept for one release: stored-ask-state
func askBlocksWithAnAsk(ctx context.Context, tx pgx.Tx, document string, tree *pmdoc.Node) (map[string]bool, error) {
	blocks, _ := readableAskBlocks(tree)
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

// askReadableWrite is settlement's write to an ask block it reads (readAskBlockStrictly), whose
// ask, or the ask it is a copy of on the document whose address is copied, is ask: the block
// parses (askReadableWith), so it carries no `invalid` and no old reason shows on it; and its
// other server attributes are kept in step with ask while another build serves
// (rollWindowAskAttributes), and once the fleet is one build only those a version keeps
// (keptAskState), as fleetAskAttributes writes them.
func askReadableWrite(twoBuilds bool, ask model.Ask, copied string) func(*pmdoc.Node) bool {
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	return askReadableWith(fleetAskAttributes(twoBuilds, ask, copied))
}

// askReadableWriteWithheld is askReadableWrite while another build serves, for a block whose
// answer the document has no room for (rollWindowAskAttributesWithheld).
//
// kept for one release: roll-window-attributes
func askReadableWriteWithheld(ask model.Ask, copied string) func(*pmdoc.Node) bool {
	return askReadableWith(rollWindowAskAttributesWithheld(ask, copied))
}

// askReadableWith is a write to an ask block settlement reads (readAskBlockStrictly): the block
// parses, so it carries no `invalid` and no old reason shows on it, and keep writes its other
// server attributes. It reports whether either changed the block.
func askReadableWith(keep func(*pmdoc.Node) bool) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool {
		changed := clearAskInvalidAttribute(node)
		return keep(node) || changed
	}
}
