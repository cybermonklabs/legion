package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func currentLiveMarkdown(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	tree, err := service.liveTree(service.srv.GetDoc(artifactID))
	if err != nil {
		t.Fatalf("read live tree: %v", err)
	}
	markdown, err := documentMarkdown(tree)
	if err != nil {
		t.Fatalf("render live tree: %v", err)
	}
	return markdown
}

func appendBlockWithCraftedID(t *testing.T, markdown, id string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse appended block: %v", err)
	}
	pmdoc.EnsureBlockIDs(parsed)
	parsed.Children[len(parsed.Children)-1].Attrs.BlockID = pmdoc.Some(id)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

func askAuthorByQuestion(t *testing.T, service *Service, artifactID, question string) model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select author from asks where block_artifact_id = $1 and question = $2
	`, artifactID, question).Scan(&raw); err != nil {
		t.Fatalf("read ask %q author: %v", question, err)
	}
	var author model.Actor
	if err := json.Unmarshal(raw, &author); err != nil {
		t.Fatalf("decode ask author: %v", err)
	}
	return author
}

func commentAnchor(service *Service, artifactID, markID, quote string, actor model.Actor) (Anchored, error) {
	var anchored Anchored
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		ctx = WithCommentMarks(ctx)
		mark := MarkSpec{Kind: MarkComment, ID: markID, By: actor}
		if anchored, err = service.MarkQuote(ctx, artifactID, mark, quote, nil); err != nil {
			return err
		}
		record := MarkRecord{
			Kind:      "comment",
			By:        MarkAuthorOf(actor),
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
			Text:      "About this.",
		}
		if err := service.ProjectMark(ctx, artifactID, markID, record, actor); err != nil {
			return err
		}
		_, err = service.SnapshotVersion(ctx, artifactID, actor)
		return err
	})
	return anchored, err
}

// editSourceUpdate is the kind of the update under test.
type editSourceUpdate int

const (
	// emptyCredit is a content change the room takes with no connection at all, whose credit
	// names no author and no sender (connectedCreditLocked).
	emptyCredit editSourceUpdate = iota
	// credited is bob's content change with bob the room's only connection, so its credit pins
	// the edit on him (soleConnectedActor).
	credited
	// uncredited is bob's retype of a run as it was, which the room renders as no change, so it
	// carries no credit while no live write is open (unchangedCredit).
	uncredited
)

func (update editSourceUpdate) String() string {
	return [...]string{"empty credit", "credited", "uncredited"}[update]
}

// editSourceWho is an actor a row wants, named by its part in the fixture: alice, whose edit the
// row's pending row or kept editor names before the update under test, bob, the update's sole
// connected peer, and SettlementActor. noVersion is a closed issue's settlement that writes no
// version.
type editSourceWho int

const (
	whoAlice editSourceWho = iota
	whoBob
	whoSettlement
	noVersion
)

func (who editSourceWho) String() string {
	return [...]string{"alice", "bob", "SettlementActor", "no version"}[who]
}

func latestVersionAuthors(t *testing.T, service *Service, artifactID string) []model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select authors from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&raw); err != nil {
		t.Fatalf("read the latest document version's authors: %v", err)
	}
	var authors []model.Actor
	if err := json.Unmarshal(raw, &authors); err != nil {
		t.Fatalf("decode the latest document version's authors: %v", err)
	}
	return authors
}

func requireLatestVersionMarkdown(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the latest document version: %v", err)
	}
	if markdown != want {
		t.Fatalf("latest version markdown = %q, want %q", markdown, want)
	}
}

func latestVersionNumber(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	var latest int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&latest); err != nil {
		t.Fatalf("read the latest document version: %v", err)
	}
	return latest
}

func owedStamp(t *testing.T, service *Service, artifactID string) uint64 {
	t.Helper()
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to become durable: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.roomGeneration
}

func requireNextSettlementStamps(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	settleCurrentGeneration(t, service, artifactID)
	requireNoSuppressedSlots(t, service, artifactID, "after the next settlement")
	waitForPersistedProofText(t, service.store, artifactID, want)
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, service.store, artifactID)); repairs != 0 {
		t.Fatalf("the next settlement left %d unstamped blocks", repairs)
	}
}

func answerBlockAsk(t *testing.T, service *Service, artifactID string) model.AskAnswer {
	t.Helper()
	answer := model.AskAnswer{User: "alice", Selected: []string{}, At: time.Now().UTC()}
	change := asks.Answered(answer)
	change.Who, change.At = model.Actor{Kind: "user", ID: "alice"}, answer.At
	settleTheDocumentsAsk(t, service, artifactID, change)
	return answer
}

func reopenBlockAsk(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	change := asks.Reopened()
	change.Who, change.At = model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()
	settleTheDocumentsAsk(t, service, artifactID, change)
}

func settleTheDocumentsAsk(t *testing.T, service *Service, artifactID string, change asks.Change) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answer state's write: %v", err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select id::text from asks where block_artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the document's asks: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != 1 {
		t.Fatalf("the document holds asks %v (%v), want its one", ids, err)
	}
	if _, err := asks.SettleAtOnce(ctx, tx, ids[0], change); err != nil {
		t.Fatalf("write the answer state of ask %s: %v", ids[0], err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answer state's write: %v", err)
	}
}

func appendUnidentifiedBlocks(t *testing.T, markdown string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse appended blocks: %v", err)
	}
	removeBlockIDs(parsed)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

func requireNoSuppressedSlots(t *testing.T, service *Service, room, when string) {
	t.Helper()
	testcleanup.Add(t, func() {
		if t.Failed() {
			service.purgeSuppressedPersistence(room)
		}
	})
	testwait.Until(t, when+": the room's suppression slots to drain", func() (int, bool) {
		service.suppressMu.Lock()
		defer service.suppressMu.Unlock()
		queued := len(service.suppressed[room])
		return queued, queued == 0
	})
}

func editAsPeer(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) *crdt.Doc {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	peer, update := peerEdit(t, room, edit)
	defer docsFixtureElapsed(t, "peer_apply_to_live_room", time.Now())
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply the peer's edit to the room: %v", err)
	}
	return peer
}

func peerEdit(t *testing.T, room *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) (*crdt.Doc, []byte) {
	t.Helper()
	peer, update, err := peerEditUpdate(room, edit, func(label string, start time.Time) { docsFixtureElapsed(t, label, start) })
	if peer == nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Error(err)
	}
	return peer, update
}

func peerEditUpdate(room *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node, observers ...func(string, time.Time)) (*crdt.Doc, []byte, error) {
	phase := time.Now()
	observe := func(label string) {
		for _, observer := range observers {
			observer(label, phase)
		}
		phase = time.Now()
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		return nil, nil, fmt.Errorf("sync peer from the room: %w", err)
	}
	observe("peer_copy_room_state")
	synced := peer.StateVector()
	tree, err := treeOf(peer)
	if err != nil {
		return nil, nil, fmt.Errorf("read peer document: %w", err)
	}
	observe("peer_read_tree")
	fragment := peer.GetXmlFragment(fragmentName)
	peer.Transact(func(txn *crdt.Transaction) {
		err = pmdoc.Update(txn, fragment, edit(tree))
	})
	observe("peer_edit_transaction")
	update := crdt.EncodeStateAsUpdateV1(peer, synced)
	observe("peer_encode_delta")
	if err != nil {
		return peer, update, fmt.Errorf("edit peer document: %w", err)
	}
	return peer, update, nil
}

const limitedAsk = "\n:::ask{#malformed urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Release it\n- Hold: Wait\n:::\n"

func emptyMalformedOption(tree *pmdoc.Node) {
	for _, block := range tree.Children {
		if block.ID() == "malformed" {
			block.Children[1].Children[0].Children[0].Children = nil
		}
	}
}
