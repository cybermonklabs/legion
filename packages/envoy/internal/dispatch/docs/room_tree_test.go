//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func sameEncodedNode(a, b *pmdoc.Node) bool {
	first, firstErr := json.Marshal(a)
	second, secondErr := json.Marshal(b)
	return firstErr == nil && secondErr == nil && a.EqualWithBlockIDs(b) && bytes.Equal(first, second)
}

func checkKeptTree(fragment *crdt.YXmlFragment, kept keptBlocks, read pmdoc.ValidDocument) {
	whole, err := pmdoc.ReadUnshared(fragment)
	switch {
	case err != nil:
		addKeptTreeProblem(fmt.Sprintf("%s: the copy does not read: %v", buildingTest(), err))
	case !sameEncodedNode(read.Node(), whole.Node()):
		addKeptTreeProblem(fmt.Sprintf("%s: a tree of %d kept blocks is not the copy's", buildingTest(), len(kept.nodes)))
	}
}

func keptTreeProblem(view *crdt.ApplyView, rendering *roomRendering) string {
	children := rendering.fragment.Children()
	if len(children) != len(rendering.blocks) {
		return fmt.Sprintf("the room lists %d blocks and its document holds %d", len(rendering.blocks), len(children))
	}
	kept, weight := 0, int64(0)
	for index, block := range rendering.blocks {
		if block.node != children[index].(crdt.SharedType) {
			return fmt.Sprintf("the room's block %d is not the document's", index)
		}
		if block.tree == nil {
			continue
		}
		kept, weight = kept+1, weight+treeWeight(block.tree)
		read, err := pmdoc.ReadBlockForRenderingInView(view, block.node.(*crdt.YXmlElement))
		if err != nil {
			return fmt.Sprintf("the room keeps block %d, which does not read: %v", index, err)
		}
		if !sameEncodedNode(block.tree, read) {
			return fmt.Sprintf("the room keeps block %d of %d otherwise than its document holds it", index, len(children))
		}
	}
	if weight != rendering.tree.weight {
		return fmt.Sprintf("the room's tree weighs %d, and its %d kept blocks %d", rendering.tree.weight, kept, weight)
	}
	rendering.resident.mu.Lock()
	defer rendering.resident.mu.Unlock()
	if charged := rendering.resident.tree; charged != weight+rendering.tree.ids.HeapBytes() {
		return fmt.Sprintf("the room is charged %d for its tree, and its %d kept blocks weigh %d", charged, kept, weight)
	}
	return ""
}

func roomTreeProblem(live *crdt.Doc, rendering *roomRendering) (problem string) {
	live.View(func(view *crdt.ApplyView) { problem = keptTreeProblem(view, rendering) })
	return problem
}

func keptNodes(live *crdt.Doc, rendering *roomRendering) []*pmdoc.Node {
	var nodes []*pmdoc.Node
	live.View(func(*crdt.ApplyView) {
		for _, block := range rendering.blocks {
			nodes = append(nodes, block.tree)
		}
	})
	return nodes
}

func openRoomWithTree(t *testing.T, markdown string) (*Service, string, *crdt.Doc, *roomRendering) {
	t.Helper()
	return openRoomWithTreeTo(t, markdown, nil)
}

func openRoomWithTreeTo(t *testing.T, markdown string, logger *slog.Logger) (*Service, string, *crdt.Doc, *roomRendering) {
	t.Helper()
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, markdown)
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the document is not open")
	}
	rendering := service.renderingOf(live)
	keepTree(live, rendering)
	return service, artifactID, live, rendering
}

func keepTree(live *crdt.Doc, rendering *roomRendering) {
	live.View(func(*crdt.ApplyView) { rendering.keptTree() })
}

func TestThePanicOfACommitNoteForgetsTheRoomsTree(t *testing.T) {
	t.Parallel()
	service, artifactID, live, rendering := openRoomWithTree(t, "# First\n\nWords to type into.\n\nMore words.\n")
	bob := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	if slices.Contains(keptNodes(live, rendering), nil) {
		t.Fatal("the open document keeps no whole tree, so its loss shows nothing")
	}
	paths := rendering.paths
	live.View(func(*crdt.ApplyView) { rendering.paths = nil })
	typed := bob.text("Words")
	bob.send(func(txn *crdt.Transaction) { typed.Insert(txn, 0, "New ", nil) })
	live.View(func(*crdt.ApplyView) { rendering.paths = paths })
	for index, node := range keptNodes(live, rendering) {
		if node != nil {
			t.Errorf("block %d is still kept after the note of a commit failed", index)
		}
	}
	keepTree(live, rendering)
	if problem := roomTreeProblem(live, rendering); problem != "" {
		t.Error(problem)
	}
}

func TestAnEditReadsOnlyTheBlocksThatChangedSinceTheLast(t *testing.T) {
	t.Parallel()
	service, artifactID, live, rendering := openRoomWithTree(t, "# First\n\nWords to type into.\n\n- one\n- two\n\nLast words.\n")
	bob := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	blocksOfEdit := func() []*pmdoc.Node {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		loaded, err := loadEdit(ctx, service, artifactID)
		if err != nil {
			t.Fatalf("load an edit: %v", err)
		}
		return preloadedEditOf(loaded, artifactID).read.tree.Node().Children
	}
	typed := bob.text("Words")
	first := blocksOfEdit()
	if !slices.Equal(first, keptNodes(live, rendering)) {
		t.Fatal("the edit read blocks that its room keeps")
	}
	bob.send(func(txn *crdt.Transaction) { typed.Insert(txn, 0, "New ", nil) })
	second := blocksOfEdit()
	for index := range second {
		if same := second[index] == first[index]; same == (index == 1) {
			t.Errorf("block %d of the edit after a page typed in block 1 is the one before: %t", index, same)
		}
	}
	if read := pmdoc.TextContent(second[1]); read != "New Words to type into." {
		t.Errorf("the typed block reads %q", read)
	}
}

func editAndVersion(t *testing.T, service *Service, artifactID string, op model.EditOp) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	loaded, err := loadEdit(ctx, service, artifactID)
	if err != nil {
		t.Fatalf("load the edit: %v", err)
	}
	writeAndVersion(t, loaded, service, artifactID, op)
}

func writeAndVersion(t *testing.T, loaded context.Context, service *Service, artifactID string, op model.EditOp) {
	t.Helper()
	if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{op}, preloadedAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(joined, artifactID, preloadedAgent)
		return err
	}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
}

func TestARoomKeepsItsTreeFiveMinutesAfterTheLastUse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, idle := newIdleClockService(t, database)
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, stormDocument())
	bob := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	check := func(when string, wantTree, wantAnswer bool) {
		t.Helper()
		kept := 0
		for _, node := range keptNodes(live, rendering) {
			if node != nil {
				kept++
			}
		}
		if wantTree != (kept > 0) {
			t.Errorf("%s, the room keeps %d blocks of its tree, want some: %t", when, kept, wantTree)
		}
		if answers := residentEntryHeld(t, service, live); answers != wantAnswer {
			t.Errorf("%s, the room keeps the answer of a read: %t, want %t", when, answers, wantAnswer)
		}
		if problem := roomTreeProblem(live, rendering); problem != "" {
			t.Errorf("%s, %s", when, problem)
		}
	}
	type answer struct {
		markdown string
		blocks   []model.ArtifactBlock
	}
	read := func() answer {
		t.Helper()
		markdown, blocks, err := service.TextWithBlocks(t.Context(), artifactID)
		if err != nil {
			t.Fatalf("read the blocks: %v", err)
		}
		return answer{markdown, blocks}
	}
	storedText := func() {
		t.Helper()
		builds := service.ResidentReadBuildsForTest()
		if _, _, err := service.TextWithToken(t.Context(), artifactID); err != nil {
			t.Fatalf("read the text: %v", err)
		}
		if service.ResidentReadBuildsForTest() != builds {
			t.Fatal("the stored version did not answer the read of the text")
		}
	}
	edit := func(from, to string) func() {
		return func() {
			t.Helper()
			editAndVersion(t, service, artifactID, model.EditOp{Op: "replace", Find: from, With: to})
		}
	}
	idle.Advance(keptTreeAfterUse)
	check("five minutes after it was written", false, false)
	edit("Paragraph 1 opens", "Paragraph 1 starts")()
	check("after an agent's edit", true, false)
	idle.Advance(keptTreeAfterUse)
	check("five minutes after the edit", false, false)
	storedText()
	check("after a text that the stored version answers", false, false)
	before := read()
	check("after a read of the blocks", true, true)
	for _, again := range []struct {
		name string
		use  func()
	}{
		{"a repeated read of the blocks", func() { read() }},
		{"a text that the stored version answers", storedText},
	} {
		read()
		idle.Advance(keptTreeAfterUse - time.Minute)
		again.use()
		idle.Advance(keptTreeAfterUse - time.Minute)
		check("four minutes after "+again.name, true, true)
	}
	if during := read(); !reflect.DeepEqual(during, before) {
		t.Error("a repeated read answers otherwise than the first")
	}
	typed := bob.text("Paragraph 2 opens")
	bob.send(func(txn *crdt.Transaction) { typed.Insert(txn, 0, "New ", nil) })
	check("after a page typed", true, false)
	beside := read()
	check("after a read that follows the typing", true, true)
	idle.Advance(keptTreeAfterUse)
	check("five minutes after that read", false, false)
	if anew := read(); !reflect.DeepEqual(anew, beside) || !strings.Contains(anew.markdown, "New Paragraph 2 opens") {
		t.Error("a read that took the kept blocks answers otherwise than one that read them all")
	}
	idle.Advance(keptTreeAfterUse - time.Minute)
	edit("Paragraph 3 opens", "Paragraph 3 starts")()
	idle.Advance(keptTreeAfterUse - time.Minute)
	check("four minutes after an edit that follows a read", true, false)
}

func TestAReadAnswersABlockThatTheRoomCannotKeep(t *testing.T) {
	t.Parallel()
	service, artifactID, live, rendering := openRoomWithTree(t, "# First\n\nWords to type into.\n\nMore words.\n")
	bob := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	paragraph := bob.fragment.Children()[1].(*crdt.YXmlElement)
	bob.send(func(txn *crdt.Transaction) {
		beside := crdt.NewYXmlText()
		paragraph.InsertText(txn, 1, beside)
		beside.Insert(txn, 0, " And words beside them.", nil)
	})
	markdown, _, err := service.TextWithBlocks(t.Context(), artifactID)
	if err != nil {
		t.Fatalf("read the blocks: %v", err)
	}
	if want := "Words to type into. And words beside them."; !strings.Contains(markdown, want) {
		t.Errorf("the read answers %q, want it to hold %q", markdown, want)
	}
	if kept := keptNodes(live, rendering); kept[0] == nil || kept[1] != nil || kept[2] == nil {
		t.Errorf("the room keeps the blocks %v, want all but the one with two texts side by side", kept)
	}
	if problem := roomTreeProblem(live, rendering); problem != "" {
		t.Error(problem)
	}
}

func TestAnOperationWritesInNoBlockThatTheRoomKeeps(t *testing.T) {
	t.Parallel()
	service, artifactID, live, rendering := openRoomWithTree(t, stormDocument())
	index := func(at int) json.RawMessage { return json.RawMessage(fmt.Sprint(at)) }
	idOf := func(nodeType string, nth int) string {
		t.Helper()
		id := ""
		for _, block := range keptNodes(live, rendering) {
			pmdoc.Walk(block, func(node *pmdoc.Node) bool {
				if node.Type == nodeType {
					if nth == 0 {
						id = node.ID()
					}
					nth--
				}
				return true
			})
		}
		if id == "" {
			t.Fatalf("the document holds no such %s", nodeType)
		}
		return id
	}
	for _, edit := range []struct {
		name string
		op   func() model.EditOp
	}{
		{"replace words", func() model.EditOp {
			return model.EditOp{Op: "replace", Find: "Paragraph 1 opens", With: "Paragraph 1 starts"}
		}},
		{"replace by blocks", func() model.EditOp {
			return model.EditOp{Op: "replace", Find: "Paragraph 2 opens", With: "A start.\n\n- one\n\nAn end"}
		}},
		{"insert", func() model.EditOp {
			return model.EditOp{Op: "insert", Markdown: "- Bullet new\n", After: "block:" + idOf("list_item", 2)}
		}},
		{"insert into a callout", func() model.EditOp {
			return model.EditOp{Op: "insert", Markdown: "More words.", Into: "block:" + idOf("callout", 1)}
		}},
		{"delete a block", func() model.EditOp { return model.EditOp{Op: "delete", Block: idOf("blockquote", 1)} }},
		{"delete words", func() model.EditOp { return model.EditOp{Op: "delete", Find: "Callout 3 holds "} }},
		{"move", func() model.EditOp {
			return model.EditOp{Op: "move", Block: idOf("list_item", 4), After: "block:" + idOf("list_item", 2)}
		}},
		{"move a block", func() model.EditOp { return model.EditOp{Op: "move", Block: idOf("code_block", 2), Before: "start"} }},
		{"retype", func() model.EditOp {
			return model.EditOp{Op: "retype", Block: idOf("paragraph", 0), Type: "callout", Attributes: model.EditAttributes{"kind": json.RawMessage(`"note"`)}}
		}},
		{"delete a row", func() model.EditOp { return model.EditOp{Op: "delete_row", Block: idOf("table", 1), Index: index(1)} }},
		{"delete a column", func() model.EditOp {
			return model.EditOp{Op: "delete_column", Block: idOf("table", 2), Index: index(1)}
		}},
		{"a task", func() model.EditOp { return model.EditOp{Op: "replace", Find: "Task 5 open", With: "[x] Task 5 open"} }},
	} {
		t.Run(edit.name, func(t *testing.T) {
			keepTree(live, rendering)
			held := keptNodes(live, rendering)
			copied := make([]*pmdoc.Node, len(held))
			for at, node := range held {
				if node == nil {
					t.Fatalf("block %d is not kept", at)
				}
				copied[at] = node.Clone()
			}
			editAndVersion(t, service, artifactID, edit.op())
			for at, node := range held {
				if !sameEncodedNode(node, copied[at]) {
					t.Errorf("the edit wrote in block %d, which the room kept before it", at)
				}
			}
			kept := 0
			for _, node := range keptNodes(live, rendering) {
				if node != nil {
					kept++
				}
			}
			if kept == 0 {
				t.Error("the edit left the room no kept block")
			}
			if problem := roomTreeProblem(live, rendering); problem != "" {
				t.Error(problem)
			}
		})
	}
}

func TestASettlementDropsATreeThatIsNotItsDocuments(t *testing.T) {
	t.Parallel()
	told := &storetest.LockedLog{}
	service, artifactID, live, rendering := openRoomWithTreeTo(t, "# First\n\nWords to type into.\n\nMore words.\n", slog.New(slog.NewTextHandler(told, &slog.HandlerOptions{Level: slog.LevelError})))
	settle := func() {
		t.Helper()
		if _, _, _, err := service.treePoint(artifactID, live); err != nil {
			t.Fatalf("read the document as a settlement does: %v", err)
		}
	}
	settle()
	if held := keptNodes(live, rendering); slices.Contains(held, nil) || told.String() != "" {
		t.Fatalf("a settlement of a document that equals its tree left the blocks %v and told %q", held, told.String())
	}
	live.View(func(*crdt.ApplyView) { rendering.blocks[1].tree.Children[0].Text = "Other words." })
	settle()
	for index, node := range keptNodes(live, rendering) {
		if node != nil {
			t.Errorf("block %d is still kept beside one that its document does not hold", index)
		}
	}
	if !strings.Contains(told.String(), "level=ERROR") || strings.Contains(told.String(), "Other words.") {
		t.Errorf("the log tells %q, want one error that quotes no text", told.String())
	}
}
