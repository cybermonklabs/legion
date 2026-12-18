package docs

import (
	"errors"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// kept_asks_test.go holds the room's keeping of an ask's block from a socket a broker-issued token
// opened (kept_asks.go). Each row runs on DOC-1's spec (newRestoreIssue), whose ask of block q-own
// alice answers before the socket opens, but for the open-ask row's.

const (
	keptAnswersHead = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	keptAnswersTail = "The corpus is read nightly.\n\nThe readers are agents.\n"
	// keptAnswersCallout holds q-own inside a callout, c1.
	keptAnswersCallout = "::::callout{#c1 kind=\"note\" title=\"Held\"}\n" +
		":::ask{#q-own urgency=\"med\" multiple=\"false\"}\nWhich store holds the corpus?\n:::\n::::\n\n"
)

// keptAnswersSpec is the spec most rows run on: a heading, a requirement, q-own, and two
// paragraphs after it.
var keptAnswersSpec = keptAnswersHead + removedRestoreAsk("q-own", "Which store holds the corpus?") + keptAnswersTail

// agentTokenSession is tokenSession for a broker-issued token, naming session, whose credential
// does not hold the person scope: its act names no scope, and the api package hands it
// PersonScoped false. Each row names a session of its own.
func agentTokenSession(session string) model.Actor {
	actor := tokenSession()
	actor.ID = session
	actor.Act.Session, actor.Act.Scopes = session, nil
	return actor
}

// answeredAskSocket is DOC-1's spec holding markdown, whose ask of block q-own alice answers, and
// a socket the api package hands caller to it (socketOn). It answers the issue, the ask's id and
// the socket. Alice's answer writes the ask's state into its block in her name, so the room is
// settled before the socket opens: a version the socket's edits then make lists their author
// alone, and names no one else as the remover of a block they take out (versionPerson).
func answeredAskSocket(t *testing.T, markdown string, caller SocketCaller) (*restoreIssue, string, *docstest.Peer) {
	t.Helper()
	issue := newRestoreIssue(t, markdown)
	ask := issue.answer(issue.spec, "q-own", "The database we run.")
	settleCurrentGeneration(t, issue.service, issue.spec)
	return issue, ask, socketOn(t, issue, caller)
}

// socketOn opens a socket the api package hands caller to issue's spec (handedCallerServer),
// admitted read-write and holding the room's text.
func socketOn(t *testing.T, issue *restoreIssue, caller SocketCaller) *docstest.Peer {
	t.Helper()
	server := handedCallerServer(t, issue.service, caller)
	return connectWithScope(t, server.URL, issue.spec, "bob", "read-write", roomRendered(t, issue.service, issue.spec))
}

// roomRendered is the room's tree rendered as peerMarkdown renders a peer's copy.
func roomRendered(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	rendered, err := pmdoc.Render(liveTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("render the room's tree: %v", err)
	}
	return rendered
}

// rewrite is a transaction of a document copy that rewrites fragment to what change makes of its
// tree, as an editor's keystroke writes the tree it changed.
func rewrite(t *testing.T, fragment *crdt.YXmlFragment, change func(*pmdoc.Node) *pmdoc.Node) func(*crdt.Transaction) {
	return func(txn *crdt.Transaction) {
		current, err := treeOfTransaction(txn, fragment)
		if err != nil {
			t.Errorf("read the copy's tree: %v", err)
			return
		}
		if err := pmdoc.Update(txn, fragment, change(current)); err != nil {
			t.Errorf("rewrite the copy's tree: %v", err)
		}
	}
}

// sendTreeAs sends the room the update that rewrites peer's copy of the document (rewrite) and
// answers that update, with a channel closed once the room's update observer has run for it
// (observeBrowserUpdate) and what removes that observer.
func sendTreeAs(t *testing.T, service *Service, artifactID string, peer *docstest.Peer, change func(*pmdoc.Node) *pmdoc.Node) ([]byte, <-chan struct{}, func()) {
	t.Helper()
	// This takes the copy's lock itself, so it is read before the transaction that holds it.
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	recorded, unsubscribe := observeBrowserUpdate(t, service, artifactID, peer)
	update, err := peer.Send(rewrite(t, fragment, change))
	if err != nil {
		unsubscribe()
		t.Fatalf("send the socket's edit: %v", err)
	}
	return update, recorded, unsubscribe
}

// withoutBlockByID is the tree with the block of id taken out, wherever it stands.
func withoutBlockByID(id string) func(*pmdoc.Node) *pmdoc.Node {
	var cut func(*pmdoc.Node) *pmdoc.Node
	cut = func(node *pmdoc.Node) *pmdoc.Node {
		out := *node
		var children []*pmdoc.Node
		for _, child := range node.Children {
			if child.ID() != id {
				children = append(children, cut(child))
			}
		}
		out.Children = children
		return &out
	}
	return cut
}

// withBlockRetyped is the tree whose top-level block of id is a paragraph under the same id,
// holding that block's first paragraph's words.
func withBlockRetyped(id string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := *tree
		out.Children = slices.Clone(tree.Children)
		for index, child := range out.Children {
			if child.ID() == id && len(child.Children) > 0 {
				paragraph := *child.Children[0]
				paragraph.Attrs.BlockID = child.Attrs.BlockID
				out.Children[index] = &paragraph
			}
		}
		return &out
	}
}

// withBlockLast is the tree with its top-level block of id moved to the end.
func withBlockLast(id string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := *tree
		out.Children = nil
		var moved []*pmdoc.Node
		for _, child := range tree.Children {
			if child.ID() == id {
				moved = append(moved, child)
				continue
			}
			out.Children = append(out.Children, child)
		}
		out.Children = append(out.Children, moved...)
		return &out
	}
}

// withBlockAppended is the tree with block added at its end.
func withBlockAppended(block *pmdoc.Node) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := *tree
		out.Children = append(slices.Clone(tree.Children), block)
		return &out
	}
}

// askElementIn is the element of fragment, at any depth, whose blockId attribute is id, nil where
// it holds none. It is read outside a transaction, so the element it answers can be written in one.
func askElementIn(fragment *crdt.YXmlFragment, id string) *crdt.YXmlElement {
	var found *crdt.YXmlElement
	var walk func(element *crdt.YXmlElement)
	walk = func(element *crdt.YXmlElement) {
		if found != nil {
			return
		}
		if held, ok := element.GetAttribute(pmdoc.BlockIDAttr); ok && held == id {
			found = element
			return
		}
		for _, child := range element.Children() {
			if nested, ok := child.(*crdt.YXmlElement); ok {
				walk(nested)
			}
		}
	}
	for _, child := range fragment.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok {
			walk(element)
		}
	}
	return found
}

// renamingBlockID sends the room an update that writes renamed over the blockId attribute of the
// block id, and nothing else. It is the rename a deletion does not describe, whose own delete set
// is empty (requireDeletesNothing). The document holds no block under id afterwards, as a removal
// leaves none.
func renamingBlockID(id, renamed string) func(*testing.T, *restoreIssue, *docstest.Peer) func() {
	return func(t *testing.T, _ *restoreIssue, peer *docstest.Peer) func() {
		t.Helper()
		fragment := peer.Doc.GetXmlFragment(fragmentName)
		element := askElementIn(fragment, id)
		if element == nil {
			t.Fatalf("the socket's copy holds no block %s to rename", id)
		}
		update, err := peer.Send(func(txn *crdt.Transaction) {
			element.SetAttribute(txn, pmdoc.BlockIDAttr, renamed)
		})
		if err != nil {
			t.Fatalf("send the rename of block %s: %v", id, err)
		}
		requireDeletesNothing(t, update)
		return func() {}
	}
}

// sendingTree sends the room the update that rewrites the socket's copy to what change makes of its
// tree (sendTreeAs), and answers what removes the room's observer of it.
func sendingTree(change func(*pmdoc.Node) *pmdoc.Node) func(*testing.T, *restoreIssue, *docstest.Peer) func() {
	return func(t *testing.T, issue *restoreIssue, peer *docstest.Peer) func() {
		t.Helper()
		_, _, unsubscribe := sendTreeAs(t, issue.service, issue.spec, peer, change)
		return unsubscribe
	}
}

// requireAskBlockKeptClose fails unless the room closed peer's socket with the ask-block
// refusal: DocumentTooLargeCloseCode and DocumentAskBlockKeptCloseReason. A room that takes the
// update instead fails it at once rather than at the binary's deadline: one that leaves no ask
// block q-own in issue's spec, or one that parks a part of it, a struct or a delete range, in its
// pending, guarded or pending delete queue. Afterwards those queues are empty, so no part of the
// refused update can land later.
func requireAskBlockKeptClose(t *testing.T, issue *restoreIssue, peer *docstest.Peer) {
	t.Helper()
	room := issue.service.srv.GetDoc(issue.spec)
	if room == nil {
		t.Fatal("the room is not resident while its socket is open")
	}
	testwait.Until(t, "the room to close the socket whose update took an ask's block out", func() (struct{}, bool) {
		select {
		case <-peer.Ended:
			return struct{}{}, true
		default:
		}
		if askBlockIn(liveTree(t, issue.service, issue.spec), "q-own") == nil {
			t.Fatal("the room took the update that left no ask block q-own, and its socket is open")
		}
		if parked := room.PendingStats(); parked.Items > 0 || parked.Guarded > 0 || parked.DeleteRanges > 0 {
			t.Fatalf("the room parked a part of the socket's update (%+v), and its socket is open", parked)
		}
		return struct{}{}, false
	})
	_, readErr := peer.DroppedWithoutCloseFrame()
	var closed *gws.CloseError
	if !errors.As(readErr, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentAskBlockKeptCloseReason {
		t.Fatalf("the socket ended with %v, want the close %d %q", readErr, contracts.DocumentTooLargeCloseCode, contracts.DocumentAskBlockKeptCloseReason)
	}
	if parked := room.PendingStats(); parked.Items > 0 || parked.Guarded > 0 || parked.DeleteRanges > 0 {
		t.Fatalf("the room holds a part of the refused update in its queues (%+v), want none", parked)
	}
}

// requireAnswerKept fails unless issue's room still holds q-own as an ask block, the version a
// settlement then writes holds it, and ask holds no removal.
func requireAnswerKept(t *testing.T, issue *restoreIssue, ask string) {
	t.Helper()
	if askBlockIn(liveTree(t, issue.service, issue.spec), "q-own") == nil {
		t.Fatal("the room holds no ask block q-own after the refused update")
	}
	settleCurrentGeneration(t, issue.service, issue.spec)
	if latest := issue.latest(issue.spec); !strings.Contains(latest, "#q-own ") {
		t.Fatalf("the spec's newest version holds no q-own after the refused update:\n%s", latest)
	}
	if held := heldRemovalsOf(t, issue, ask); len(held) != 0 {
		t.Fatalf("the ask %s holds the removals %+v, want none: no update took its block out", ask, held)
	}
}

// A socket whose writes are not a person's own - a broker-issued token's whose credential does not
// hold the person scope (SocketCaller.PersonScoped false) - may not take an answered ask's block
// out of the document or retype it, as the edits route refuses the same token's write with 409
// ANSWERED_ASK_KEPT (refuseDroppedAnsweredAsks). Alice answers q-own; the socket's update removes
// its block, retypes it to a paragraph under the same id, removes the callout that holds it, or
// renames the block's id, which deletes nothing of its own, since ygo deletes the attribute key's
// previous value while it integrates the new one. Each is refused whole: the room closes the socket
// with DocumentTooLargeCloseCode and DocumentAskBlockKeptCloseReason, still holds the block,
// settles a version that holds it, and records no removal of the ask.
//
// Controls: an apply check that keeps no answer (keptAsksOf reading no answered ask) takes
// each update: the socket stays open and the version leaves q-own out. A check that asks only
// whether the block's id is still in the tree, whatever its type, takes the retype. A rule read
// off the update's top-level blocks alone takes the callout's removal. A check read for only when
// the update's delete set is not empty takes the rename, and the settled version holds the block
// under its new id, which no ask names.
func TestASocketWhoseWritesAreNotAPersonsOwnKeepsAnAnsweredAsksBlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		markdown string
		send     func(*testing.T, *restoreIssue, *docstest.Peer) func()
	}{
		{"removing the block", keptAnswersSpec, sendingTree(withoutBlockByID("q-own"))},
		{"retyping it to a paragraph", keptAnswersSpec, sendingTree(withBlockRetyped("q-own"))},
		{"removing the callout that holds it", keptAnswersHead + keptAnswersCallout + keptAnswersTail, sendingTree(withoutBlockByID("c1"))},
		{"renaming its block id, which deletes nothing", keptAnswersSpec, renamingBlockID("q-own", "q-renamed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue, ask, peer := answeredAskSocket(t, row.markdown, SocketCaller{Actor: agentTokenSession("session-keeps-the-answer"), MayWrite: true})
			defer row.send(t, issue, peer)()
			requireAskBlockKeptClose(t, issue, peer)
			requireAnswerKept(t, issue, ask)
		})
	}
}

// A move of an answered ask's block keeps it, so the room takes it from a socket whose writes are
// not a person's own: the update takes q-own's block from between the requirement and the two
// paragraphs to the end of the document, and its delete set is not empty - the editor moves a
// block by removing its element and inserting one under the same id - and the block stays an ask
// block under its id. The socket stays open, the settled version holds q-own after the last
// paragraph, and the ask holds no removal.
//
// Control: a check that refuses every update of such a socket that deletes anything while the
// room holds an answered ask's block, rather than one that leaves no block under its id, refuses
// the move and closes the socket.
func TestASocketWhoseWritesAreNotAPersonsOwnMovesAnAnsweredAsksBlock(t *testing.T) {
	t.Parallel()
	issue, ask, peer := answeredAskSocket(t, keptAnswersSpec, SocketCaller{Actor: agentTokenSession("session-moves-the-answer"), MayWrite: true})
	update, recorded, unsubscribe := sendTreeAs(t, issue.service, issue.spec, peer, withBlockLast("q-own"))
	defer unsubscribe()
	if ids, err := crdt.ContentIDsFromUpdateV1(update); err != nil || ids.Deletes == nil || ids.Deletes.IsEmpty() {
		t.Fatalf("the move's update deletes nothing (%v): the row would not reach the room's judgement of a deletion", err)
	}
	testwait.Until(t, "the room to take the move", func() (struct{}, bool) {
		requireOpen(t, peer, "the move")
		select {
		case <-recorded:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	settleCurrentGeneration(t, issue.service, issue.spec)
	latest := issue.latest(issue.spec)
	if at, last := strings.Index(latest, "#q-own "), strings.Index(latest, "The readers are agents."); at < 0 || last < 0 || at < last {
		t.Fatalf("the settled version holds q-own at %d and the last paragraph at %d, want q-own after it:\n%s", at, last, latest)
	}
	if held := heldRemovalsOf(t, issue, ask); len(held) != 0 {
		t.Fatalf("the ask %s holds the removals %+v, want none: the move kept its block", ask, held)
	}
	requireOpen(t, peer, "the move")
}

// requireOpen fails at once if the room has closed peer's socket, which an update the room should
// have taken (what) never survives, so a wait for that update fails by name rather than running to
// the binary's deadline.
func requireOpen(t *testing.T, peer *docstest.Peer, what string) {
	t.Helper()
	select {
	case <-peer.Ended:
		t.Fatalf("the room closed the socket that sent %s: %s", what, peer.Ending())
	default:
	}
}

// A socket whose writes are a person's own takes an answered ask's block out, as the edits route
// takes that person's write, and the settled version records the removal as that person's
// (holdRoomRemovals, versionPerson): a broker-issued token's socket whose credential holds the
// person scope (SocketCaller.PersonScoped), whose edits name its owner, and a person's sign-in.
//
// Controls: keptAsksOf reading the actor alone (personsOwnWrite with personScoped false)
// refuses the token's removal and closes its socket. A check that refuses every socket's removal
// refuses both.
func TestASocketWhoseWritesAreAPersonsOwnRemovesAnAnsweredAsksBlockAsThatPerson(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		caller SocketCaller
		person string
	}{
		{"a token whose credential holds the person scope", SocketCaller{Actor: tokenSession(), MayWrite: true, PersonScoped: true}, "alice@example.com"},
		{"a person's sign-in", PersonCaller("carol"), "carol"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue, ask, peer := answeredAskSocket(t, keptAnswersSpec, row.caller)
			// A removal inserts nothing, so its update carries no clock of the socket's client
			// and observeBrowserUpdate never fires for it: the room's tree is read instead.
			_, _, unsubscribe := sendTreeAs(t, issue.service, issue.spec, peer, withoutBlockByID("q-own"))
			defer unsubscribe()
			testwait.Until(t, "the room to take the removal", func() (string, bool) {
				requireOpen(t, peer, "the removal")
				tree := liveTree(t, issue.service, issue.spec)
				return "the room still holds q-own", askBlockIn(tree, "q-own") == nil
			})
			settleCurrentGeneration(t, issue.service, issue.spec)
			if latest := issue.latest(issue.spec); strings.Contains(latest, "#q-own ") {
				t.Fatalf("the settled version still holds q-own, which the socket removed:\n%s", latest)
			}
			if held := heldRemovalsOf(t, issue, ask); len(held) != 1 || !held[0].Asserted || held[0].ToID != row.person {
				t.Fatalf("the ask %s holds the removals %+v, want one asserted to %s", ask, held, row.person)
			}
		})
	}
}

// A person's browser connected beside a refused socket is recorded as no remover: carol's browser
// adds a paragraph to the spec, and a socket whose writes are not a person's own then sends an
// update that takes q-own's block out. The room refuses it, and the version the settlement writes,
// which holds carol's paragraph and so names her among its authors, holds q-own and records no
// removal of the ask, neither as carol's nor as anyone's.
//
// Control: an apply check that keeps no answer takes the socket's removal, and the settlement
// records it as carol's (versionPerson), the one person the version's authors name.
func TestAPersonsBrowserBesideARefusedSocketIsRecordedAsNoRemover(t *testing.T) {
	t.Parallel()
	issue, ask, carol := answeredAskSocket(t, keptAnswersSpec, PersonCaller("carol"))
	agent := socketOn(t, issue, SocketCaller{Actor: agentTokenSession("session-beside-a-browser"), MayWrite: true})
	const note = "Carol's note on the corpus."
	_, typed, unsubscribe := sendTreeAs(t, issue.service, issue.spec, carol, withBlockAppended(parsedBlock(t, note+"\n")))
	defer unsubscribe()
	testwait.Receive(t, "the room to take carol's paragraph", typed)
	if err := agent.AwaitText(t, peerMarkdown, roomRendered(t, issue.service, issue.spec)); err != nil {
		t.Fatalf("the agent's socket: %v", err)
	}
	_, _, unsubscribeAgent := sendTreeAs(t, issue.service, issue.spec, agent, withoutBlockByID("q-own"))
	defer unsubscribeAgent()
	requireAskBlockKeptClose(t, issue, agent)
	requireAnswerKept(t, issue, ask)
	if latest := issue.latest(issue.spec); !strings.Contains(latest, note) {
		t.Fatalf("the settled version holds no paragraph of carol's, so the row proves nothing of her authorship:\n%s", latest)
	}
}

// requireDeletesNothing fails unless update's own delete set is empty, for a row that proves an
// update the delete set does not describe: a rename of a block id, whose previous value ygo deletes
// while it integrates the new one (crdt's Item.integrate).
func requireDeletesNothing(t *testing.T, update []byte) {
	t.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatalf("read the update's content ids: %v", err)
	}
	if ids.Deletes != nil && !ids.Deletes.IsEmpty() {
		t.Fatal("the rename's update deletes something: the row proves nothing of an update whose delete set is empty")
	}
}

// parkedRename writes the block id of q-own twice on writer, a copy of the room under a client the
// room has not received, and answers the second write's update, which the room parks: its keyed
// item waits for the first, which is never sent. Its own delete set is empty.
func parkedRename(t *testing.T, writer *crdt.Doc) []byte {
	t.Helper()
	element := askElementIn(writer.GetXmlFragment(fragmentName), "q-own")
	if element == nil {
		t.Fatal("the writer's copy holds no block q-own to rename")
	}
	if docspeer.Transact(writer, func(txn *crdt.Transaction) {
		element.SetAttribute(txn, pmdoc.BlockIDAttr, "q-waiting")
	}) == nil {
		t.Fatal("the unsent rename made no update")
	}
	update := docspeer.Transact(writer, func(txn *crdt.Transaction) {
		element.SetAttribute(txn, pmdoc.BlockIDAttr, "q-landed")
	})
	if update == nil {
		t.Fatal("the rename made no update")
	}
	requireDeletesNothing(t, update)
	return update
}

// sendParked sends peer's room update, raw, as the editor's provider sends an update.
func sendParked(t *testing.T, peer *docstest.Peer, update []byte) {
	t.Helper()
	if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
		t.Fatalf("send the parking update: %v", err)
	}
}

// No update of a broker token's socket may park, whatever it carries and whatever asks the room
// keeps: ygo keeps a parked struct or delete range and lands it in a later apply's retry or drain,
// which the room's check judges neither of, and the room relays the update to other pods, which
// apply it as a relay. Each row's update is refused whole with the ask-block close, and the room's
// pending, guarded and pending delete queues hold nothing of it afterwards
// (requireAskBlockKeptClose).
//
//   - A deletion of q-own behind a paragraph the room never received, and a rename of q-own's block
//     id behind a rename the room never received, which deletes nothing of its own. Alice answered
//     q-own, and the answer is kept.
//   - A deletion of a paragraph the room has never received, which deletes only clocks beyond the
//     room's state vector and inserts nothing. When that paragraph does arrive, it stays.
//   - A rename of q-own's block id behind a rename the room never received, in a room whose only ask
//     block is one carol has just typed, which no ask names yet, so the room keeps no ask: the rename
//     would otherwise wait, and land once the ask is indexed or answered.
//
// Controls: an apply check that passes an update one of whose structs parks takes the first two,
// and the version leaves q-own out. One that reads the update's inserts alone takes the deletion of
// clocks the room never received, which parks in its pending delete set, and the paragraph is
// deleted when it arrives. One that runs the parked refusal only where the room keeps an ask takes
// the rename in the room that keeps none. Each fails at the room's parking, at once.
func TestAParkingUpdateThatTakesAnAnsweredAsksBlockOutIsRefusedWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		session string
		parked  func(*testing.T, *crdt.Doc) []byte
	}{
		{"a deletion behind a paragraph the room never received", "session-parks-a-removal", func(t *testing.T, writer *crdt.Doc) []byte {
			t.Helper()
			fragment := writer.GetXmlFragment(fragmentName)
			if docspeer.Transact(writer, rewrite(t, fragment, withBlockAppended(parsedBlock(t, "A paragraph the room never receives.\n")))) == nil {
				t.Fatal("the unsent paragraph made no update")
			}
			removed := withoutBlockByID("q-own")
			return docspeer.Transact(writer, rewrite(t, fragment, func(tree *pmdoc.Node) *pmdoc.Node {
				return withBlockAppended(parsedBlock(t, "A paragraph after it.\n"))(removed(tree))
			}))
		}},
		{"a block-id rename behind a rename the room never received", "session-parks-a-rename", parkedRename},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue, ask, peer := answeredAskSocket(t, keptAnswersSpec, SocketCaller{Actor: agentTokenSession(row.session), MayWrite: true})
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(issue.service.srv.GetDoc(issue.spec), nil), 841)
			parked := row.parked(t, writer)
			if parked == nil {
				t.Fatal("the parking change made no update")
			}
			sendParked(t, peer, parked)
			requireAskBlockKeptClose(t, issue, peer)
			requireAnswerKept(t, issue, ask)
		})
	}

	t.Run("a deletion of clocks the room never received", func(t *testing.T) {
		t.Parallel()
		issue, ask, peer := answeredAskSocket(t, keptAnswersSpec, SocketCaller{Actor: agentTokenSession("session-parks-a-delete-range"), MayWrite: true})
		// Carol's socket keeps the room resident after the token's socket closes.
		socketOn(t, issue, PersonCaller("carol"))
		room := issue.service.srv.GetDoc(issue.spec)
		writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(room, nil), 842)
		fragment := writer.GetXmlFragment(fragmentName)
		const later = "A paragraph the room receives later."
		arrives := docspeer.Transact(writer, rewrite(t, fragment, withBlockAppended(parsedBlock(t, later+"\n"))))
		if arrives == nil {
			t.Fatal("the paragraph made no update")
		}
		deletion := docspeer.Transact(writer, rewrite(t, fragment, func(tree *pmdoc.Node) *pmdoc.Node {
			out := *tree
			out.Children = tree.Children[:len(tree.Children)-1]
			return &out
		}))
		if deletion == nil {
			t.Fatal("the deletion made no update")
		}
		if ids, err := crdt.ContentIDsFromUpdateV1(deletion); err != nil || ids.Deletes == nil || ids.Deletes.IsEmpty() || (ids.Inserts != nil && !ids.Inserts.IsEmpty()) {
			t.Fatalf("the deletion's update (%v) is not one that only deletes: the row would not prove a parked delete range", err)
		}
		sendParked(t, peer, deletion)
		requireAskBlockKeptClose(t, issue, peer)
		if err := crdt.ApplyUpdateV1(room, arrives, "peer"); err != nil {
			t.Fatalf("apply the paragraph's arrival: %v", err)
		}
		if rendered := roomRendered(t, issue.service, issue.spec); !strings.Contains(rendered, later) {
			t.Fatalf("the paragraph a refused deletion named was deleted when it arrived:\n%s", rendered)
		}
		requireAnswerKept(t, issue, ask)
	})

	t.Run("a block-id rename in a room that keeps no ask", func(t *testing.T) {
		t.Parallel()
		issue := newRestoreIssue(t, keptAnswersHead+keptAnswersTail)
		carol := socketOn(t, issue, PersonCaller("carol"))
		_, _, unsubscribe := sendTreeAs(t, issue.service, issue.spec, carol,
			withBlockAppended(parsedBlock(t, removedRestoreAsk("q-own", "Which store holds the corpus?"))))
		defer unsubscribe()
		testwait.Until(t, "the room to take carol's ask block", func() (string, bool) {
			return "the room holds no ask block q-own", askBlockIn(liveTree(t, issue.service, issue.spec), "q-own") != nil
		})
		var named int
		if err := issue.service.store.Pool.QueryRow(t.Context(),
			`select count(*) from asks where block_artifact_id = $1 and block_id = 'q-own'`, issue.spec).Scan(&named); err != nil || named != 0 {
			t.Fatalf("an ask names q-own already (%d, %v): the room would keep it, and the row would not prove a room that keeps none", named, err)
		}
		agent := socketOn(t, issue, SocketCaller{Actor: agentTokenSession("session-parks-before-the-ask"), MayWrite: true})
		writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(issue.service.srv.GetDoc(issue.spec), nil), 843)
		sendParked(t, agent, parkedRename(t, writer))
		requireAskBlockKeptClose(t, issue, agent)
	})
}

// No socket a broker-issued token opened may take an open ask's block out of the document, as the
// edits route refuses every token's write that drops it (400 INVALID_ASK_BLOCK,
// refuseBatchDroppedAskBlocks), a token whose credential holds the person scope among them: only a
// person's own editor removes an open ask's block, and settlement then retracts its ask. q-own is
// open; a token's socket whose credential holds the person scope, and one whose credential does
// not, each send an update that removes its block, and the person-scoped one also sends a rename
// of the block's id, whose own delete set is empty. Each is refused whole with the ask-block
// close, the room still holds the block, and the ask is still open after the settlement.
//
// Control: keptAsksOf reading answered asks alone takes every one of them, and the settlement
// retracts q-own's ask. A check read for only when the update's delete set is not empty takes the
// rename.
func TestNoTokenSocketTakesAnOpenAsksBlockOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		caller SocketCaller
		send   func(*testing.T, *restoreIssue, *docstest.Peer) func()
	}{
		{"a token whose credential holds the person scope", SocketCaller{Actor: tokenSession(), MayWrite: true, PersonScoped: true}, sendingTree(withoutBlockByID("q-own"))},
		{"a token whose credential does not", SocketCaller{Actor: agentTokenSession("session-opens-no-ask"), MayWrite: true}, sendingTree(withoutBlockByID("q-own"))},
		{"a token renaming its block id, which deletes nothing", SocketCaller{Actor: tokenSession(), MayWrite: true, PersonScoped: true}, renamingBlockID("q-own", "q-renamed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issue := newRestoreIssue(t, keptAnswersSpec)
			peer := socketOn(t, issue, row.caller)
			defer row.send(t, issue, peer)()
			requireAskBlockKeptClose(t, issue, peer)
			if askBlockIn(liveTree(t, issue.service, issue.spec), "q-own") == nil {
				t.Fatal("the room holds no ask block q-own after the refused update")
			}
			settleCurrentGeneration(t, issue.service, issue.spec)
			if state := blockAskOn(t, issue.service, issue.spec, "q-own").State; state != "open" {
				t.Fatalf("q-own's ask is %q after the refused update and its settlement, want open", state)
			}
		})
	}
}
