package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A resident read whose build a commit overtakes answers its own reader the version it read and
// leaves the room no entry of it: the next read answers the commit's version. The test holds the
// build in its render, on the render recorder's lock, until the commit's note has run, so the
// build ends after the commit in every run.
func TestAResidentBuildACommitOvertakesLeavesTheRoomNoEntry(t *testing.T) {
	// Not parallel: holds documentRenders, as countRenders does.
	const lead = "# Café\n\nDelete this prefix from the target.\n\n"
	const target = "Delete this prefix from the target."
	const read = "The overtaken build reads this target."
	const overtaking = "The commit that overtakes the build wrote this target."
	prose := lead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	// The version the build reads: a browser edit, which offers a build no rendering with block
	// offsets (the room's update observer splices it), so the build renders.
	peer.editTree(replaceRun(target, read))
	readVersion := residentReadOracle(t, strings.Replace(prose, target, read, 1), blockID)
	overtakingVersion := residentReadOracle(t, strings.Replace(prose, target, overtaking, 1), blockID)

	builds := residentReadBuildCounter(t, service)
	record := &renderRecord{}
	if !documentRenders.CompareAndSwap(nil, record) {
		t.Fatal("another test is recording the document's renders already")
	}
	testcleanup.Add(t, func() { documentRenders.Store(nil) })
	record.mu.Lock()
	held := true
	unhold := func() {
		if held {
			held = false
			record.mu.Unlock()
		}
	}
	testcleanup.Add(t, unhold)

	before := builds()
	type answer struct {
		blocks []model.ArtifactBlock
		err    error
	}
	overtaken := make(chan answer, 1)
	go func() {
		blocks, err := service.Blocks(context.Background(), id)
		overtaken <- answer{blocks, err}
	}()
	// The build has taken its snapshot of the version once it counts itself (residentRead
	// counts inside the live document's read, before it reads the fragment).
	testwait.Until(t, "the resident build to start", func() (int64, bool) {
		n := builds()
		return n, n > before
	})
	release := holdPeerEdit(t, service, id, &service.beforeObserveUpdate, replaceRun(read, overtaking))
	defer release()
	// holdPeerEdit returned once the commit's update observer reached its hook: the commit's note
	// ran under the live document's write lock before that.
	unhold()
	got, ok := testwait.Received(t, overtaken)
	if !ok {
		t.Fatal("the overtaken read did not answer")
	}
	if rendered := len(record.rendered()); rendered == 0 {
		t.Fatal("the overtaken build rendered nothing: it took a rendering, so it ended before the commit and nothing overtook it")
	}
	if got.err != nil {
		t.Fatalf("the overtaken read: %v", got.err)
	}
	index := slices.IndexFunc(got.blocks, func(block model.ArtifactBlock) bool { return block.ID == blockID })
	if index < 0 {
		t.Fatalf("the overtaken read's %d blocks hold no target block", len(got.blocks))
	}
	if block := got.blocks[index]; block.From != readVersion.offset.From || block.To != readVersion.offset.To || block.Token != readVersion.blockToken {
		t.Errorf("the overtaken read answered the target as [%d:%d] %q, want the version it read: [%d:%d] %q",
			block.From, block.To, block.Token, readVersion.offset.From, readVersion.offset.To, readVersion.blockToken)
	}
	// Every later read answers the overtaking commit's version, though its observer is still held.
	overtakingVersion.check(t, service, id)
}

// A commit that changes the fragment drops the rendering the room kept for the version before
// it, with that version's entry: a read after a browser edit whose update observer has not
// drained answers the edit, not the agent edit before it whose rendering the room had kept.
func TestAResidentReadAfterACommitTakesNoRenderingOfTheVersionBefore(t *testing.T) {
	// Not parallel: countRenders installs documentRenders.
	const lead = "# Café\n\nDelete this prefix from the target.\n\n"
	const target = "Delete this prefix from the target."
	const agent = "The agent changed the target."
	const browser = "The browser then changed the agent's target."
	prose := lead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	// The agent's write hands the room a whole rendering with its block offsets, which the
	// room keeps for the version it wrote.
	if err := joinedWrite(service, applyOps(service, id, reuseAgent,
		model.EditOp{Op: "replace", Find: target, With: agent})); err != nil {
		t.Fatal(err)
	}
	renders := countRenders(t)
	residentReadOracle(t, strings.Replace(prose, target, agent, 1), blockID).check(t, service, id)
	if rendered := len(renders()); rendered != 0 {
		t.Fatalf("the reads of the agent's version rendered %d times, want 0: the room kept no rendering of that version, so nothing here could take a stale one", rendered)
	}
	release := holdPeerEdit(t, service, id, &service.beforeObserveUpdate, replaceRun(agent, browser))
	defer release()
	residentReadOracle(t, strings.Replace(prose, target, browser, 1), blockID).check(t, service, id)
}

// residentTargetBlockID is the block ID of the paragraph the resident read tests edit, the
// document's second top-level block.
func residentTargetBlockID(t *testing.T, peer *roomPeer) string {
	t.Helper()
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatal(err)
	}
	blockID, _ := tree.Children[1].Attrs[pmdoc.BlockIDAttr].(string)
	if blockID == "" {
		t.Fatal("the target paragraph has no block ID")
	}
	return blockID
}
