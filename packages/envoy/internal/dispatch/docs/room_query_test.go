package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newQueryProcesses(t *testing.T) processPair {
	t.Helper()
	pair := newSeededProcessPair(t, lostEditDocument)
	pair.runRoomSync(t)
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

func (pair processPair) shareOfB(t *testing.T) roombus.Answer {
	t.Helper()
	answers, err := pair.taskA.askRoomOwner(testwait.Context(t), roomowner.Standing{Room: pair.artifactID, Owner: pair.taskB.processID}, roombus.QueryShare)
	if err != nil || len(answers) != 1 || answers[0].Process != pair.taskB.processID || !answers[0].Holds {
		t.Fatalf("task B answered task A's share query with %+v, %v, want one answer from its room", answers, err)
	}
	return answers[0]
}

func storedDocumentWith(t *testing.T, database *store.Store, artifactID string, updates ...[]byte) string {
	t.Helper()
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	doc := newDocumentCopy()
	for _, update := range append([][]byte{loaded.Update}, updates...) {
		if len(update) > 0 {
			if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	return markdown
}

func TestALiveWriteDoesNotWaitForTheOtherProcessesHeldAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's held paragraph.\n"))
	defer pair.gateB.release()
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Agent's paragraph."}}, lostEditAgent, nil); err != nil {
		t.Fatal(err)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(text, "Agent's paragraph.") || strings.Contains(text, "Bob's held paragraph.") {
		t.Fatalf("write did not finish while B's append stayed held: %q", text)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	for _, paragraph := range []string{"Agent's paragraph.", "Bob's held paragraph."} {
		if count := strings.Count(storedMarkdown(t, pair.database, pair.artifactID), paragraph); count != 1 {
			t.Fatalf("stored %q %d times", paragraph, count)
		}
	}
}

func TestAPublishedWritesLossIsJudgedWithoutWaitingForAnotherProcess(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.taskA.afterLiveCommit = func(string) {
		pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, withoutFirstTopLevelBlock)
	}
	defer pair.gateB.release()
	lost, verdict := committedEdit(t, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, extended."})
	if !verdict || len(lost) != 0 {
		t.Fatalf("published lost ops = %v, verdict %t; want stored text judged before B's held delete", lost, verdict)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if text := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(text, "Alpha") {
		t.Fatalf("B's delete was not stored after release: %q", text)
	}
}

func committedEdit(t *testing.T, service *Service, artifactID string, op model.EditOp) (lost []int, verdict bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{op}, lostEditAgent, nil); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ledger.LostOps(artifactID)
}

func withoutFirstTopLevelBlock(tree *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs, Children: slices.Clone(tree.Children[1:])}
}

func TestAColdWritesVersionIsNotRacedByTheOtherProcessesAppend(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seedServiceText(t, taskA, artifactID, lostEditDocument)
	if err := taskB.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, taskB, artifactID)
	edit := startEditInFlight(t, taskA, artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, by the agent."})
	taskB.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	if err := browserStyleWrite(taskB, artifactID, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."), make(chan struct{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roomWait(t), "bob's append to queue on the document lock", func() bool { return waitingAdvisoryLocks(t, database) > 0 })
	if _, err := taskA.NamedVersion(edit.ctx, artifactID, "both", lostEditAgent); err != nil {
		t.Fatal(err)
	}
	if err := edit.ledger.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	markdown, _ := latestVersionOf(t, database, artifactID)
	if !strings.Contains(markdown, "by the agent") || strings.Contains(markdown, "by bob") {
		t.Fatalf("cold version includes B's waiting append: %q", markdown)
	}
	waitForLandedAppends(t, taskB, artifactID)
	text := storedMarkdown(t, database, artifactID)
	if !strings.Contains(text, "by bob") || !strings.Contains(text, "by the agent") {
		t.Fatalf("stored text lost one writer: %q", text)
	}
}
