package docs

// The helpers the read-point tests of this package share (dispatch://INFRA-7453, section 9,
// read_point_test.go): the fixtures those tests edit, the write of several operations they make,
// and the replay every row holds a committed write to - the state the room stood at when the write
// read it, with the write's own updates applied, built by the test out of the document the row's
// write met, so no row takes its expectation from the path it measures.
//
// Nothing here names a symbol only the head has: a row that reaches a head-only hook goes through
// callServiceHookForTest (edit_cost_helpers_test.go), and the hooks the read-point tests ask of
// the head are listed in read_point_test.go's own doc comment.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// readPointAgent is who every measured write is made by, as the edits route's caller is, and
// readPointAlice the person whose browser commits the rows make.
var (
	readPointAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	readPointAlice = model.Actor{Kind: "user", ID: "alice"}
)

// readPointProse is the document the read-point rows edit: paragraphs far enough apart that an
// agent operation, a second operation and a browser's commit can each take one of their own, so a
// row that releases a write releases it for the block it names and not for the text beside it.
const readPointProse = `# Read point

Alpha paragraph holds enough words to edit without touching its neighbours.

Bravo paragraph holds enough words to edit without touching its neighbours.

Charlie paragraph holds enough words to edit without touching its neighbours.

Delta paragraph holds enough words to edit without touching its neighbours.
`

// readPointService is a service holding markdown as its document, settling only where a row asks
// (stagedAhead), so no settlement writes a version between a row's write and its reading, and
// holding its rooms resident, so no idle sweep takes the room a row's read point stands in.
func readPointService(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, markdown)
	return service, artifactID
}

// readPointWarmService is readPointService with the document's room loaded, as a browser holding
// the document leaves it: a write to it forks the room (warmFork) rather than the store.
func readPointWarmService(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, artifactID := readPointService(t, markdown)
	readPointLoadRoom(t, service, artifactID)
	return service, artifactID
}

// readPointLoadRoom loads the document's room and answers it.
func readPointLoadRoom(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident once it was loaded")
	}
	return room
}

// readPointRoomState is the room's whole state, encoded as the test's own record of where a warm
// write's read point stands: the state a row replays its write's updates onto
// (readPointReplayOf). It is read before the write opens, so what it holds is what the write's
// read of the room finds.
func readPointRoomState(t *testing.T, service *Service, artifactID string) []byte {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so it holds no read point")
	}
	return crdt.EncodeStateAsUpdateV1(room, nil)
}

// readPointStoredState is the stored history, the state a cold write's read point stands at.
func readPointStoredState(t *testing.T, service *Service, artifactID string) []byte {
	t.Helper()
	loaded, err := service.persistence.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	return loaded.Update
}

// readPointReplayDocument is the document the read point's state, with updates applied in order,
// leaves: a document of the test's own, built as a copy of a room is (newDocumentCopy). It is
// what a row's version is held to, made without the write that is measured.
func readPointReplayDocument(t *testing.T, state []byte, updates [][]byte) *crdt.Doc {
	t.Helper()
	replay := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(replay, state, nil); err != nil {
		t.Fatalf("replay the read point's state: %v", err)
	}
	for index, update := range updates {
		if err := crdt.ApplyUpdateV1(replay, update, nil); err != nil {
			t.Fatalf("replay the write's update %d: %v", index, err)
		}
	}
	return replay
}

// readPointReplayOf is the tree readPointReplayDocument holds.
func readPointReplayOf(t *testing.T, state []byte, updates [][]byte) *pmdoc.Node {
	t.Helper()
	tree, err := treeOf(readPointReplayDocument(t, state, updates))
	if err != nil {
		t.Fatalf("read the replayed document: %v", err)
	}
	return tree
}

// readPointRendering is tree's markdown and its document token, the two a version records.
func readPointRendering(t *testing.T, tree *pmdoc.Node) (markdown, token string) {
	t.Helper()
	markdown, err := documentMarkdown(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	token, err = nodeToken(tree)
	if err != nil {
		t.Fatalf("take the document's token: %v", err)
	}
	return markdown, token
}

// readPointVersion is the markdown and the document token the document's version number holds.
func readPointVersion(t *testing.T, service *Service, artifactID string, number int) (markdown, token string) {
	t.Helper()
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(markdown, ''), coalesce(document_token, '')
		from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&markdown, &token); err != nil {
		t.Fatalf("read version %d: %v", number, err)
	}
	return markdown, token
}

// readPointVersions is how many versions the document has had, so a row holds a released write to
// writing none.
func readPointVersions(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	var number int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the document's latest version: %v", err)
	}
	return number
}

// readPointHoldsVersion fails the test unless the document's version number renders markdown and
// hashes token: the write's version is the read point's state plus the write's own updates, which
// the row replayed for itself (readPointReplayOf).
func readPointHoldsVersion(t *testing.T, service *Service, artifactID string, number int, markdown, token string) {
	t.Helper()
	storedMarkdown, storedToken := readPointVersion(t, service, artifactID, number)
	if storedMarkdown != markdown {
		t.Errorf("version %d renders\n%s\nwant the read point's state with the write's updates\n%s", number, storedMarkdown, markdown)
	}
	if storedToken != token {
		t.Errorf("version %d holds the document token %q, want the replay's %q", number, storedToken, token)
	}
}

// readPointLiveText is the document as the service holds it now: the room's, where one is
// resident, and the store's otherwise.
func readPointLiveText(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	return text
}

// readPointWriteUpdates is the updates the open write has recorded, copied out of it: what the
// row replays onto the read point's state. The field is the write's own record of what it
// appended (liveWrite.updates), which every tree keeps.
func readPointWriteUpdates(t *testing.T, ctx context.Context, artifactID string) [][]byte {
	t.Helper()
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write to the document")
	}
	updates := make([][]byte, 0, len(write.updates))
	for _, update := range write.updates {
		updates = append(updates, append([]byte(nil), update...))
	}
	return updates
}

// errTookTheOperation is what a row's write answers where the tree took the later operation the
// head releases. It rolls the transaction back, so a base run of a new-behaviour row leaves
// nothing of the write committed before it fails through the marker.
var errTookTheOperation = errors.New("the write's later operation was taken")

// readPointRequireReleased fails the test unless err is the release a later operation over a
// block changed since the read point answers: errForkReleased, which errors.Is
// ErrServiceUnavailable, the 503 the route serves. Where the tree took the operation instead -
// the base, which commits it on its fork - it fails through the marker, naming check and row.
func readPointRequireReleased(t *testing.T, check, row string, err error) {
	t.Helper()
	if errors.Is(err, errTookTheOperation) {
		failAsExpectedAtBase(t, check, row,
			"the later operation was taken and written on the write's fork; the head releases it with errForkReleased")
	}
	if !errors.Is(err, errForkReleased) {
		t.Fatalf("the later operation answered %v, want errForkReleased", err)
	}
	if !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("the release answered %v, want an error that errors.Is ErrServiceUnavailable, which the route serves as 503", err)
	}
}

// readPointNotCredited fails the test unless the room's state credits no edit of the agent: a
// released write commits nothing, so nothing of it is owed a settlement.
func readPointNotCredited(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		return
	}
	last := state.lastActor
	service.unlockState(artifactID, state)
	if last != nil && last.Kind == readPointAgent.Kind && last.ID == readPointAgent.ID {
		t.Errorf("the room credits the released write's agent %s with an edit, want no credit of a write that committed nothing", last.ID)
	}
}

// readPointReplaceOp is one replace operation of an agent's edit.
func readPointReplaceOp(find, with string) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: find, With: with}}
}

// readPointApply makes ops as one operation of the open write.
func readPointApply(ctx context.Context, service *Service, artifactID string, ops ...model.EditOp) error {
	_, err := service.ApplyOps(ctx, artifactID, ops, readPointAgent, nil)
	return err
}

// readPointAnchorMark gives the first text run of the top-level block holding find a comment's
// anchor mark, markID's: a change of that block no markdown shows, which a browser makes by
// sending the room its own update (editAsPeer).
func readPointAnchorMark(markID, find string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		var visit func(*pmdoc.Node) bool
		visit = func(node *pmdoc.Node) bool {
			if node.Type == "text" && strings.Contains(node.Text, find) {
				node.Marks = append(node.Marks, pmdoc.Mark{
					Type:  string(MarkComment),
					Attrs: pmdoc.Attrs{"id": markID, "by": "user:alice"},
				})
				return true
			}
			for _, child := range node.Children {
				if visit(child) {
					return true
				}
			}
			return false
		}
		visit(tree)
		return tree
	}
}

// readPointTree is the document as the service holds it now, read without loading a room: the
// resident room's, where one is resident, and the stored document's otherwise.
func readPointTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	if service.srv.GetDoc(artifactID) != nil {
		return liveTree(t, service, artifactID)
	}
	return persistedProofTree(t, service.store, artifactID)
}

// readPointBlockHolding is the id of the top-level block whose text holds phrase.
func readPointBlockHolding(t *testing.T, service *Service, artifactID, phrase string) string {
	t.Helper()
	tree := readPointTree(t, service, artifactID)
	for _, block := range tree.Children {
		if strings.Contains(readPointTextOf(block), phrase) {
			id, _ := block.Attrs[pmdoc.BlockIDAttr].(string)
			if id == "" {
				t.Fatalf("the block holding %q carries no block id", phrase)
			}
			return id
		}
	}
	t.Fatalf("no top-level block of the document holds %q", phrase)
	return ""
}

// readPointBlockOfType is the id of the first top-level block of type.
func readPointBlockOfType(t *testing.T, service *Service, artifactID, blockType string) string {
	t.Helper()
	tree := readPointTree(t, service, artifactID)
	for _, block := range tree.Children {
		if block.Type == blockType {
			id, _ := block.Attrs[pmdoc.BlockIDAttr].(string)
			if id == "" {
				t.Fatalf("the document's %s block carries no block id", blockType)
			}
			return id
		}
	}
	t.Fatalf("the document holds no %s block", blockType)
	return ""
}

// readPointTextOf is every text run of node, in order.
func readPointTextOf(node *pmdoc.Node) string {
	var text strings.Builder
	var visit func(*pmdoc.Node)
	visit = func(node *pmdoc.Node) {
		if node.Type == "text" {
			text.WriteString(node.Text)
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(node)
	return text.String()
}

// readPointCommitOfOneParagraph is a browser's commit of find to with, answered only where find
// stands in exactly one top-level block of the document the service holds now (readPointTree,
// which is the document the browser's peer copies) and that block is the one whose text holds
// paragraph, the words naming the paragraph the row is about. Every paragraph of readPointProse
// ends in the same words, so a commit named by a phrase more than one of them holds changes the
// first of them, a block the row never names (replaceRun takes the first run holding its find);
// a fixture change that spreads find over another paragraph is caught here, before the commit,
// rather than leaving the row to prove something else.
func readPointCommitOfOneParagraph(t *testing.T, service *Service, artifactID, paragraph, find, with string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	var holders []string
	for _, block := range readPointTree(t, service, artifactID).Children {
		if text := readPointTextOf(block); strings.Contains(text, find) {
			holders = append(holders, text)
		}
	}
	if len(holders) != 1 {
		t.Fatalf("%d top-level blocks hold %q: %q; want the one block holding %q alone, which the row's commit changes",
			len(holders), find, holders, paragraph)
	}
	if !strings.Contains(holders[0], paragraph) {
		t.Fatalf("the one top-level block holding %q is %q, want the block holding %q, which the row's commit changes",
			find, holders[0], paragraph)
	}
	return replaceRun(find, with)
}

// readPointAnswer is what this tree's own operations make of markdown: the whole render of the
// tree they leave, or the refusal they give. It is the answer a parity row that names no replay
// is held to, made by the test out of the document the row's write met.
func readPointAnswer(t *testing.T, markdown string, ops ...model.EditOp) (string, error) {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse the document the row edits: %v", err)
	}
	for index, op := range ops {
		out, err := applyAlone(tree, op)
		if err != nil {
			return "", fmt.Errorf("operation %d: %w", index, err)
		}
		tree = out
	}
	return documentMarkdown(tree)
}

// readPointAnswerToken is the document token of the markdown this tree's own operations leave.
func readPointAnswerToken(t *testing.T, markdown string) string {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse the document the row's answer holds: %v", err)
	}
	token, err := nodeToken(tree)
	if err != nil {
		t.Fatalf("take that document's token: %v", err)
	}
	return token
}

// readPointStoredToken is the document token of the document as it stands, which a conditional
// edit passes as its precondition without loading a room of its own.
func readPointStoredToken(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	token, err := nodeToken(readPointTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("take the document's token: %v", err)
	}
	return token
}

// readPointCollidingText is what the commit that lands just before a write's first operation
// types (readPointCollidingCommit).
const readPointCollidingText = "The browser's words just before the write's first operation. "

// readPointCollidingCommit lands, just before the open write's first operation, a commit authored
// by the write's own client: in the room for a warm write, and in the store for a cold one. The
// write's read point then stands on a state whose history already holds its client, which its
// read rotates (warmFork, buildFork), as docs/fork_client_id_test.go holds for a fork.
func readPointCollidingCommit(t *testing.T, service *Service, artifactID string, client crdt.ClientID, cold bool) {
	t.Helper()
	state := readPointRoomState
	if cold {
		state = readPointStoredState
	}
	peer, err := buildFork(client, state(t, service, artifactID))
	if err != nil {
		t.Fatalf("decode the document as the write's client: %v", err)
	}
	if peer.ClientID() != client {
		t.Fatalf("the document decoded as the write's client %d authors as %d, so no commit of that client could collide with it",
			client, peer.ClientID())
	}
	synced := peer.StateVector()
	run, err := textOfBlock(peer.GetXmlFragment(fragmentName), readPointBlockHolding(t, service, artifactID, "Charlie paragraph holds"))
	if err != nil {
		t.Fatalf("the text of the block the commit types into: %v", err)
	}
	peer.Transact(func(txn *crdt.Transaction) { run.Insert(txn, 0, readPointCollidingText, nil) })
	update := crdt.EncodeStateAsUpdateV1(peer, synced)
	if cold {
		if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, update); err != nil {
			t.Fatalf("append the commit to the stored history: %v", err)
		}
		return
	}
	if err := crdt.ApplyUpdateV1(service.srv.GetDoc(artifactID), update, "peer"); err != nil {
		t.Fatalf("send the room the commit: %v", err)
	}
}

// readPointTableDoc is the document the conditional table rows edit: a table of three rows beside
// a paragraph no operation of theirs touches, so a row deleted twice still leaves a body row.
const readPointTableDoc = "| Key | Value |\n| --- | --- |\n| first | row |\n| second | row |\n| third | row |\n\n" +
	"Charlie paragraph holds enough words to edit without touching its neighbours.\n"

// readPointAnchoredComment anchors comment markID on quote and writes the comment row its anchor
// is indexed by, resolved or open: an open one is what a table edit that would remove its row is
// refused for (checkTableAnchorRows), and a resolved one is not.
func readPointAnchoredComment(t *testing.T, service *Service, artifactID, markID, quote string, resolved bool) {
	t.Helper()
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: readPointAlice}, quote, nil)
	if err != nil {
		t.Fatalf("anchor the comment %s on %q: %v", markID, quote, err)
	}
	var blockID *string
	if anchored.BlockID != "" {
		blockID = &anchored.BlockID
	}
	anchor, err := json.Marshal(model.Anchor{
		ArtifactID: artifactID,
		MarkID:     markID,
		Version:    1,
		Quote:      anchored.Quote,
		BlockID:    blockID,
	})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor, resolved)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Table anchor', $2, $3)
	`, markID, anchor, resolved); err != nil {
		t.Fatalf("index the comment's anchor: %v", err)
	}
}

// afterFirstLoadStore runs during once, after the first stored-document read of room that
// succeeds (LoadDocument, which a conditional edit's table prevalidation makes where no room
// holds the document, prevalidationTree, storedWithUpdates) and before that read hands its result
// back. It is where the cold-to-warm row puts the browser that opens the room.
type afterFirstLoadStore struct {
	VersionedStore
	room   string
	armed  atomic.Bool
	during func()
}

func (s *afterFirstLoadStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	loaded, err := s.VersionedStore.LoadDocument(ctx, room)
	if err == nil && room == s.room && s.armed.CompareAndSwap(true, false) {
		s.during()
	}
	return loaded, err
}

// readPointServiceOnStore is readPointService with wrap's store in place of the plain one, for a
// row that must act inside one of the store's reads.
func readPointServiceOnStore(t *testing.T, markdown string, wrap func(VersionedStore) VersionedStore) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = wrap(NewPgVersioned(database)), stagedAhead
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, markdown)
	return service, artifactID
}

// readPointPredictedInsert is what a parked browser edit is built on top of: the text the write's
// first operation inserts, made in a scratch document of the write's own client
// (readPointParkedOnTheWrite), so the browser's structs wait on items of that client.
const readPointPredictedInsert = "now "

// readPointParkedOnTheWrite parks in the room a browser's update that waits on the items the open
// write's first operation is to author, as dispatch://INFRA-7452's
// TestAPublishThatReleasesAParkedEditIsClassifiedByItsState builds its parked edit: the room's
// state is decoded as the write's client (buildFork, the decode a fork is built by), the
// insertion the write's first operation is to make is made there, a browser copy takes that state
// and makes park on it, and the room is sent the browser's own structs alone. Every one of them
// waits on an item of the write's client, of which the room holds none, so the room parks the
// whole update until the write's first operation publishes items of that client.
//
// park is made on the browser's copy over the first text run of the block holding phrase, where
// the write's insertion stands at offset 0: an insert at offset 1 waits on the write's first
// item, and a delete of the first len(readPointPredictedInsert) characters is a delete-only
// update of the text the write's first operation inserts.
func readPointParkedOnTheWrite(t *testing.T, service *Service, artifactID, phrase string, write *liveWrite, park func(txn *crdt.Transaction, run *crdt.YXmlText)) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so nothing can park in it")
	}
	blockID := readPointBlockHolding(t, service, artifactID, phrase)
	scratch, err := buildFork(write.clientID, crdt.EncodeStateAsUpdateV1(room, nil))
	if err != nil {
		t.Fatalf("decode the room as the write's client: %v", err)
	}
	if scratch.ClientID() != write.clientID {
		t.Fatalf("the room decoded as the write's client %d authors as %d, so no park could wait on the write's items",
			write.clientID, scratch.ClientID())
	}
	scratchRun, err := textOfBlock(scratch.GetXmlFragment(fragmentName), blockID)
	if err != nil {
		t.Fatalf("the text of the block the write's first operation edits: %v", err)
	}
	scratch.Transact(func(txn *crdt.Transaction) { scratchRun.Insert(txn, 0, readPointPredictedInsert, nil) })

	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(scratch, nil), nil); err != nil {
		t.Fatalf("give the browser what the write's first operation is to make: %v", err)
	}
	predicted := browser.StateVector()
	browserRun, err := textOfBlock(browser.GetXmlFragment(fragmentName), blockID)
	if err != nil {
		t.Fatalf("the text of that block on the browser's copy: %v", err)
	}
	browser.Transact(func(txn *crdt.Transaction) { park(txn, browserRun) })

	before := room.PendingStats()
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(browser, predicted), "peer"); err != nil {
		t.Fatalf("send the room the browser's update: %v", err)
	}
	if after := room.PendingStats(); after.Items == before.Items && after.DeleteRanges == before.DeleteRanges {
		t.Fatalf("the room parked nothing of the browser's update (%+v), so the row's parked edit is not parked", after)
	}
}

// readPointQueuedUpdates is how many updates the room holds queued for its store, so a row that
// holds the room's appends back (HoldRoomPersistence) can say that the read point really stands
// on updates the committed rows lack.
func readPointQueuedUpdates(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		return 0
	}
	queued := len(state.updateClasses)
	service.unlockState(artifactID, state)
	return queued
}

// readPointMarkdown is the document as the service holds it now, rendered without loading a room
// of its own (readPointTree).
func readPointMarkdown(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	markdown, err := documentMarkdown(readPointTree(t, service, artifactID))
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	return markdown
}

// readPointMarginRecords is the JSON of the margin records the room's marks map holds, which a
// margin operation writes (applyMargin, ProjectMark).
func readPointMarginRecords(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so it holds no margin records")
	}
	records, err := room.GetMap(marksMapName).ToJSON()
	if err != nil {
		t.Fatalf("read the room's margin records: %v", err)
	}
	return string(records)
}

// readPointAnswerOf is what this tree's own operations make of the document the service holds
// now: the whole render of the tree they leave, or the refusal they give. It reads that document
// afresh (readPointTree), so an operation that names a block id meets the document's own ids,
// which a render and a parse of it would not carry.
func readPointAnswerOf(t *testing.T, service *Service, artifactID string, ops ...model.EditOp) (string, error) {
	t.Helper()
	tree := readPointTree(t, service, artifactID)
	for index, op := range ops {
		out, err := applyAlone(tree, op)
		if err != nil {
			return "", fmt.Errorf("operation %d: %w", index, err)
		}
		tree = out
	}
	return documentMarkdown(tree)
}

// readPointAppendHold is how long a row holds a room's appends back (HoldRoomPersistence) so
// that its read point stands on updates the committed rows lack: long enough for the write that
// follows it, and no longer, since an append already waiting it out waits the whole of it and the
// service's shutdown waits for that append.
const readPointAppendHold = 3 * time.Second
