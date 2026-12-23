//go:build !race

package docs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heapTestTrials    = 3
	heapBrowserOld    = "Section 0"
	heapBrowserNew    = "Chapter 0"
	heapAgentOld      = "Paragraph 0 holds"
	heapAgentNew      = "Paragraph 0 keeps"
	heapTreeCommitEnv = "ROOM_HEAP_TREE"
)

func heapFixtureMarkdown(t *testing.T) string {
	t.Helper()
	return proseFixture1MiB(t)
}

func heapAskFixtureMarkdown(t *testing.T, prose string) string {
	t.Helper()
	askBytes, err := os.ReadFile(filepath.Join("..", "pmdoc", "testdata", "corpus", "ask.md"))
	if err != nil {
		t.Fatalf("read ask corpus fixture: %v", err)
	}
	askBlock := strings.TrimSpace(string(askBytes)) + "\n"
	if !strings.HasSuffix(prose, "\n\n") {
		return prose + "\n\n" + askBlock
	}
	return prose + askBlock
}

// heapTaskFixtureMarkdown is the first 64 KiB of prose, cut at a block's end, followed by task
// lists whose items each end in an HTML comment: every such list is a block the writer rule marks
// (pmdoc.VerbatimTextCause), so a room that kept the written tree of each marked block in its
// layout would hold this document's tasks twice. The whole 1 MiB of prose beside the tasks would
// pass the 65,536 elements a stored document may hold; the prose kept holds the text the edit
// arms change, which opens the fixture.
func heapTaskFixtureMarkdown(prose string) string {
	head := prose[:min(len(prose), 64<<10)]
	if end := strings.LastIndex(head, "\n\n"); end > 0 {
		head = head[:end]
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(head, "\n"))
	for task := range 1500 {
		fmt.Fprintf(&b, "\n\n- [ ] task %d <!-- note -->", task)
	}
	b.WriteString("\n")
	return b.String()
}

// heapAsksChecksFixtureMarkdown is the first 64 KiB of prose, cut at a block's end, followed by
// asks and checks, one after the other: the blocks whose carry units the render records of every
// room's layout (the census pmdoc.RenderWithLayout records), which held many times the bytes of
// their own text where a layout kept a measure of such a document. The prose kept holds the text
// the edit arms change, which opens the fixture.
func heapAsksChecksFixtureMarkdown(prose string) string {
	head := prose[:min(len(prose), 64<<10)]
	if end := strings.LastIndex(head, "\n\n"); end > 0 {
		head = head[:end]
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(head, "\n"))
	for block := range heapAsksChecksBlocks {
		fmt.Fprintf(&b, "\n\n:::ask{#q%d urgency=\"low\"}\nShip part %d now?\n\n- Yes: Now.\n- No: Later.\n:::", block, block)
		fmt.Fprintf(&b, "\n\n:::check{#k%d subject=\"code\" program=\"worker\"}\nPart %d passes its check.\n:::", block, block)
	}
	b.WriteString("\n")
	return b.String()
}

// heapAsksChecksBlocks is how many asks, and how many checks, heapAsksChecksFixtureMarkdown holds.
const heapAsksChecksBlocks = 400

type preparedHeapFixture struct {
	state     []byte
	canonical string
	sha256    string
}

//nolint:paralleltest // measures heap statistics (runtime.GC, runtime.ReadMemStats).
func TestAnEditedRoomHoldsOneCopyOfItsDocument(t *testing.T) {
	treeCommit := os.Getenv(heapTreeCommitEnv)
	if treeCommit == "" {
		treeCommit = "unknown"
	}

	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	holdRoomsResident(t, service)
	httpServer := newTestServer(t, service)

	proseMD := heapFixtureMarkdown(t)
	askMD := heapAskFixtureMarkdown(t, proseMD)
	taskMD := heapTaskFixtureMarkdown(proseMD)
	asksChecksMD := heapAsksChecksFixtureMarkdown(proseMD)

	proseFixture, proseTemplateID, _ := prepareHeapFixture(t, service, 1, proseMD)
	askFixture, askTemplateID, _ := prepareHeapFixture(t, service, 1, askMD)
	taskFixture, taskTemplateID, _ := prepareHeapFixture(t, service, 1, taskMD)
	asksChecksFixture, asksChecksTemplateID, lastDoc := prepareHeapFixture(t, service, 1, asksChecksMD)

	allDocs := []string{proseTemplateID, askTemplateID, taskTemplateID, asksChecksTemplateID}
	// Warm the websocket, child-peer, and read paths once on a throwaway load and unload.
	lastDoc = warmHeapService(t, service, httpServer.URL, "DOC-1", proseTemplateID, proseFixture.sha256, allDocs, lastDoc)

	proseDeltas := map[int][]int64{
		1: make([]int64, 0, heapTestTrials),
		2: make([]int64, 0, heapTestTrials),
		3: make([]int64, 0, heapTestTrials),
		4: make([]int64, 0, heapTestTrials),
	}
	askDeltas := map[int][]int64{
		2: make([]int64, 0, heapTestTrials),
		3: make([]int64, 0, heapTestTrials),
		4: make([]int64, 0, heapTestTrials),
	}
	taskDeltas := map[int][]int64{
		2: make([]int64, 0, heapTestTrials),
		3: make([]int64, 0, heapTestTrials),
		4: make([]int64, 0, heapTestTrials),
	}
	asksChecksDeltas := map[int][]int64{
		2: make([]int64, 0, heapTestTrials),
		3: make([]int64, 0, heapTestTrials),
		4: make([]int64, 0, heapTestTrials),
	}

	for trial := 1; trial <= heapTestTrials; trial++ {
		issueNum := trial + 1
		issueKey := fmt.Sprintf("DOC-%d", issueNum)

		proseDocID := seedHeapTrialDocument(t, service, issueNum, proseFixture.canonical, proseFixture.state)
		allDocs = append(allDocs, proseDocID)

		var d1, d2, d3, d4 int64
		d1, lastDoc = measureDecodedDocumentArm(t, service, allDocs, lastDoc, proseFixture.state)
		logHeapDelta(t, treeCommit, "prose", 1, trial, d1)
		proseDeltas[1] = append(proseDeltas[1], d1)

		d2, d3, lastDoc = measureReadAndBlocksArms(t, service, httpServer.URL, issueKey, proseDocID, proseFixture.sha256, 0, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "prose", 2, trial, d2)
		logHeapDelta(t, treeCommit, "prose", 3, trial, d3)
		proseDeltas[2] = append(proseDeltas[2], d2)
		proseDeltas[3] = append(proseDeltas[3], d3)

		d4, lastDoc = measureEditedArm(t, service, httpServer.URL, issueKey, proseDocID, proseFixture.sha256, 0, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "prose", 4, trial, d4)
		proseDeltas[4] = append(proseDeltas[4], d4)

		askIssueNum := trial + 100
		askIssueKey := fmt.Sprintf("DOC-%d", askIssueNum)
		askDocID := seedHeapTrialDocument(t, service, askIssueNum, askFixture.canonical, askFixture.state)
		allDocs = append(allDocs, askDocID)

		var a2, a3, a4 int64
		a2, a3, lastDoc = measureReadAndBlocksArms(t, service, httpServer.URL, askIssueKey, askDocID, askFixture.sha256, 1, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "ask", 2, trial, a2)
		logHeapDelta(t, treeCommit, "ask", 3, trial, a3)
		askDeltas[2] = append(askDeltas[2], a2)
		askDeltas[3] = append(askDeltas[3], a3)

		a4, lastDoc = measureEditedArm(t, service, httpServer.URL, askIssueKey, askDocID, askFixture.sha256, 1, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "ask", 4, trial, a4)
		askDeltas[4] = append(askDeltas[4], a4)

		taskIssueNum := trial + 200
		taskIssueKey := fmt.Sprintf("DOC-%d", taskIssueNum)
		taskDocID := seedHeapTrialDocument(t, service, taskIssueNum, taskFixture.canonical, taskFixture.state)
		allDocs = append(allDocs, taskDocID)

		var k2, k3, k4 int64
		k2, k3, lastDoc = measureReadAndBlocksArms(t, service, httpServer.URL, taskIssueKey, taskDocID, taskFixture.sha256, 0, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "task", 2, trial, k2)
		logHeapDelta(t, treeCommit, "task", 3, trial, k3)
		taskDeltas[2] = append(taskDeltas[2], k2)
		taskDeltas[3] = append(taskDeltas[3], k3)

		k4, lastDoc = measureEditedArm(t, service, httpServer.URL, taskIssueKey, taskDocID, taskFixture.sha256, 0, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "task", 4, trial, k4)
		taskDeltas[4] = append(taskDeltas[4], k4)

		checksIssueNum := trial + 300
		checksIssueKey := fmt.Sprintf("DOC-%d", checksIssueNum)
		checksDocID := seedHeapTrialDocument(t, service, checksIssueNum, asksChecksFixture.canonical, asksChecksFixture.state)
		allDocs = append(allDocs, checksDocID)

		var c2, c3, c4 int64
		c2, c3, lastDoc = measureReadAndBlocksArms(t, service, httpServer.URL, checksIssueKey, checksDocID, asksChecksFixture.sha256, heapAsksChecksBlocks, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "asks-checks", 2, trial, c2)
		logHeapDelta(t, treeCommit, "asks-checks", 3, trial, c3)
		asksChecksDeltas[2] = append(asksChecksDeltas[2], c2)
		asksChecksDeltas[3] = append(asksChecksDeltas[3], c3)

		c4, lastDoc = measureEditedArm(t, service, httpServer.URL, checksIssueKey, checksDocID, asksChecksFixture.sha256, heapAsksChecksBlocks, allDocs, lastDoc)
		logHeapDelta(t, treeCommit, "asks-checks", 4, trial, c4)
		asksChecksDeltas[4] = append(asksChecksDeltas[4], c4)
	}

	proseFigures := map[int]int64{
		1: slices.Min(proseDeltas[1]),
		2: slices.Min(proseDeltas[2]),
		3: slices.Min(proseDeltas[3]),
		4: slices.Min(proseDeltas[4]),
	}
	for _, arm := range []int{1, 2, 3, 4} {
		t.Logf("room-heap: figure tree=%s fixture=prose arm=%d bytes=%d", treeCommit, arm, proseFigures[arm])
	}

	askFigures := map[int]int64{
		2: slices.Min(askDeltas[2]),
		3: slices.Min(askDeltas[3]),
		4: slices.Min(askDeltas[4]),
	}
	for _, arm := range []int{2, 3, 4} {
		t.Logf("room-heap: figure tree=%s fixture=ask arm=%d bytes=%d", treeCommit, arm, askFigures[arm])
	}
	taskFigures := map[int]int64{
		2: slices.Min(taskDeltas[2]),
		3: slices.Min(taskDeltas[3]),
		4: slices.Min(taskDeltas[4]),
	}
	for _, arm := range []int{2, 3, 4} {
		t.Logf("room-heap: figure tree=%s fixture=task arm=%d bytes=%d", treeCommit, arm, taskFigures[arm])
	}
	asksChecksFigures := map[int]int64{
		2: slices.Min(asksChecksDeltas[2]),
		3: slices.Min(asksChecksDeltas[3]),
		4: slices.Min(asksChecksDeltas[4]),
	}
	for _, arm := range []int{2, 3, 4} {
		t.Logf("room-heap: figure tree=%s fixture=asks-checks arm=%d bytes=%d", treeCommit, arm, asksChecksFigures[arm])
	}
	// Each figure is the least of its trials; its spread across them is logged beside it, so a
	// comparison of two trees can say whether their ranges overlap.
	for _, fixture := range []struct {
		name   string
		deltas map[int][]int64
	}{{"prose", proseDeltas}, {"ask", askDeltas}, {"task", taskDeltas}, {"asks-checks", asksChecksDeltas}} {
		for _, arm := range []int{1, 2, 3, 4} {
			if trials := fixture.deltas[arm]; len(trials) > 0 {
				t.Logf("room-heap: spread tree=%s fixture=%s arm=%d min=%d max=%d", treeCommit, fixture.name, arm, slices.Min(trials), slices.Max(trials))
			}
		}
	}

	assertHeapRatio(t, treeCommit, "prose", 2, proseFigures[2], 1, proseFigures[1])
	assertHeapRatio(t, treeCommit, "prose", 3, proseFigures[3], 2, proseFigures[2])
	assertHeapRatio(t, treeCommit, "prose", 4, proseFigures[4], 2, proseFigures[2])
	assertHeapRatio(t, treeCommit, "ask", 3, askFigures[3], 2, askFigures[2])
	assertHeapRatio(t, treeCommit, "ask", 4, askFigures[4], 2, askFigures[2])
	assertHeapRatio(t, treeCommit, "task", 3, taskFigures[3], 2, taskFigures[2])
	assertHeapRatio(t, treeCommit, "task", 4, taskFigures[4], 2, taskFigures[2])
	assertHeapRatio(t, treeCommit, "asks-checks", 3, asksChecksFigures[3], 2, asksChecksFigures[2])
	assertHeapRatio(t, treeCommit, "asks-checks", 4, asksChecksFigures[4], 2, asksChecksFigures[2])
}

func prepareHeapFixture(t *testing.T, service *Service, issueNumber int, markdown string) (preparedHeapFixture, string, weak.Pointer[crdt.Doc]) {
	t.Helper()
	ctx := context.Background()
	// Templates supply only text and encoded state to the measured trials. Seed them unowed,
	// without an edit or settlement, and read their canonical text through a real room.
	rendered, _, err := seedRendering(markdown)
	if err != nil {
		t.Fatalf("render fixture template: %v", err)
	}
	state, err := encodeDocumentTree(rendered.tree)
	if err != nil {
		t.Fatalf("encode fixture template: %v", err)
	}
	docID := seedHeapTrialDocument(t, service, issueNumber, rendered.markdown, state)
	if err := service.warmLiveDocument(ctx, docID); err != nil {
		t.Fatalf("load fixture template room %s: %v", docID, err)
	}
	canonical, err := service.Text(ctx, docID)
	if err != nil {
		t.Fatalf("read canonical text of fixture template %s: %v", docID, err)
	}
	var weakDoc weak.Pointer[crdt.Doc]
	if live := service.srv.GetDoc(docID); live != nil {
		weakDoc = weak.Make(live)
	}
	if err := service.Evict(ctx, docID); err != nil {
		t.Fatalf("evict fixture template %s: %v", docID, err)
	}
	waitForNoLiveDocument(t, service, docID)
	return preparedHeapFixture{
		state:     state,
		canonical: canonical,
		sha256:    writeCorpusSha256(canonical),
	}, docID, weakDoc
}

func warmHeapService(t *testing.T, service *Service, serverURL, issueKey, docID, wantSHA256 string, allDocs []string, lastDoc weak.Pointer[crdt.Doc]) weak.Pointer[crdt.Doc] {
	t.Helper()
	_ = measureHeapBaseline(t, service, allDocs, lastDoc)
	writeIssueClosed(t, service.store, issueKey, true)
	peer := startHeapPeer(t, serverURL, docID, "alice")
	peer.connect(t, "readonly", wantSHA256)
	var weakDoc weak.Pointer[crdt.Doc]
	if live := service.srv.GetDoc(docID); live == nil {
		t.Fatalf("warmup document %s is not resident", docID)
	} else {
		weakDoc = weak.Make(live)
	}
	checkBlocksRead(t, service, docID)
	peer.leave(t)
	if err := service.Evict(context.Background(), docID); err != nil {
		t.Fatalf("evict warmup room %s: %v", docID, err)
	}
	waitForNoLiveDocument(t, service, docID)
	writeIssueClosed(t, service.store, issueKey, false)
	return weakDoc
}

func seedHeapTrialDocument(t *testing.T, service *Service, issueNumber int, canonical string, state []byte) string {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed trial document: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // After the commit the rollback does nothing; before it, it undoes the seed.
	if _, err := tx.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')
		on conflict (key) do nothing
	`); err != nil {
		t.Fatalf("ensure test project: %v", err)
	}
	issueKey := fmt.Sprintf("DOC-%d", issueNumber)
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'DOC', $2, 'Document', '{"kind":"user","id":"alice"}', 'U')
		on conflict (key) do nothing
	`, issueKey, issueNumber); err != nil {
		t.Fatalf("ensure test issue %s: %v", issueKey, err)
	}
	var artifactID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'DOC', $2, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issueKey, "heap-"+genRandomSuffix(t)).Scan(&artifactID); err != nil {
		t.Fatalf("insert trial artifact: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, canonical); err != nil {
		t.Fatalf("insert initial trial version: %v", err)
	}
	if _, err := service.persistence.AppendUpdateTx(withUnowedAppend(ctx), tx, artifactID, state, true); err != nil {
		t.Fatalf("store trial state update: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed trial document: %v", err)
	}
	return artifactID
}

func readHeapAlloc() uint64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

func measureHeapBaseline(t *testing.T, service *Service, allDocs []string, lastDoc weak.Pointer[crdt.Doc]) uint64 {
	t.Helper()
	for _, id := range allDocs {
		if service.srv.GetDoc(id) != nil {
			t.Fatalf("document %s is still resident at baseline", id)
		}
	}
	testwait.Until(t, "the last arm's document to be collected", func() (string, bool) {
		runtime.GC()
		alive := lastDoc.Value() != nil
		return fmt.Sprintf("last arm document alive = %t", alive), !alive
	})
	return readHeapAlloc()
}

func measureDecodedDocumentArm(t *testing.T, service *Service, allDocs []string, lastDoc weak.Pointer[crdt.Doc], state []byte) (int64, weak.Pointer[crdt.Doc]) {
	t.Helper()
	base := measureHeapBaseline(t, service, allDocs, lastDoc)
	decoded := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(decoded, state, nil); err != nil {
		t.Fatalf("decode fixture state into newDocumentCopy: %v", err)
	}
	nextWeak := weak.Make(decoded)
	after := readHeapAlloc()
	runtime.KeepAlive(decoded)
	return int64(after) - int64(base), nextWeak
}

func measureReadAndBlocksArms(t *testing.T, service *Service, serverURL, issueKey, docID, wantSHA256 string, asks int, allDocs []string, lastDoc weak.Pointer[crdt.Doc]) (deltaRead, deltaBlocks int64, nextWeak weak.Pointer[crdt.Doc]) {
	t.Helper()
	base := measureHeapBaseline(t, service, allDocs, lastDoc)
	writeIssueClosed(t, service.store, issueKey, true)

	peer := startHeapPeer(t, serverURL, docID, "alice")
	peer.connect(t, "readonly", wantSHA256)
	if live := service.srv.GetDoc(docID); live == nil {
		t.Fatalf("document %s is not resident after readonly peer connected", docID)
	} else {
		nextWeak = weak.Make(live)
	}
	afterRead := readHeapAlloc()
	deltaRead = int64(afterRead) - int64(base)

	checkBlocksRead(t, service, docID)
	if asks > 0 {
		checkTextWithAsksRead(t, service, docID, asks, false)
	}
	if service.srv.GetDoc(docID) == nil {
		t.Fatalf("document %s is no longer resident after arm 3 reads", docID)
	}
	afterBlocks := readHeapAlloc()
	deltaBlocks = int64(afterBlocks) - int64(base)
	heapProfileForScratch(t, docID, asks, "arm3")

	peer.leave(t)
	if err := service.Evict(context.Background(), docID); err != nil {
		t.Fatalf("evict room %s after arm 3: %v", docID, err)
	}
	waitForNoLiveDocument(t, service, docID)
	return deltaRead, deltaBlocks, nextWeak
}

func measureEditedArm(t *testing.T, service *Service, serverURL, issueKey, docID, wantSHA256 string, asks int, allDocs []string, lastDoc weak.Pointer[crdt.Doc]) (int64, weak.Pointer[crdt.Doc]) {
	t.Helper()
	base := measureHeapBaseline(t, service, allDocs, lastDoc)
	writeIssueClosed(t, service.store, issueKey, false)

	peer := startHeapPeer(t, serverURL, docID, "alice")
	peer.connect(t, "read-write", wantSHA256)
	var nextWeak weak.Pointer[crdt.Doc]
	if live := service.srv.GetDoc(docID); live == nil {
		t.Fatalf("document %s is not resident after read-write peer connected", docID)
	} else {
		nextWeak = weak.Make(live)
	}

	// Connecting writes nothing, so the browser is the only writer until the agent edit.
	// Wait for its keystroke to be durable before the agent reads and changes the document.
	headBeforeBrowserEdit := storedHead(t, service.store, docID)
	peer.typeOver(t, heapBrowserOld, heapBrowserNew)
	testwait.Until(t, fmt.Sprintf("browser edit on %s to become durable", docID), func() (int64, bool) {
		head := storedHead(t, service.store, docID)
		return head, head > headBeforeBrowserEdit
	})

	outcome, err := joinedApplyOps(service, docID, []model.EditOp{
		{Op: "replace", Find: heapAgentOld, With: heapAgentNew},
	}, model.Actor{Kind: "session", ID: "heap-agent"}, nil)
	if err != nil {
		t.Fatalf("agent edit on %s: %v", docID, err)
	}
	if outcome.Applied != 1 || !outcome.Changed {
		t.Fatalf("agent edit on %s applied=%d changed=%t, want 1 and true", docID, outcome.Applied, outcome.Changed)
	}

	waitForLandedAppends(t, service, docID)
	ctx := context.Background()
	testwait.Until(t, fmt.Sprintf("document %s to settle with no pending settlement or shadow", docID), func() (string, bool) {
		owed, pendingErr := settlementPending(ctx, service.store.Pool, docID)
		underway := settlementUnderway(service, docID)
		shadow := residentShadow(service, docID) != nil
		return fmt.Sprintf("owed=%t (%v), underway=%t, shadow=%t", owed, pendingErr, underway, shadow),
			pendingErr == nil && !owed && !underway && !shadow
	})

	checkEditedTextRead(t, service, docID)
	if asks > 0 {
		checkBlocksRead(t, service, docID)
		checkTextWithAsksRead(t, service, docID, asks, true)
	}
	if service.srv.GetDoc(docID) == nil {
		t.Fatalf("document %s is no longer resident after arm 4 edits and reads", docID)
	}

	afterEdited := readHeapAlloc()
	delta := int64(afterEdited) - int64(base)
	heapProfileForScratch(t, docID, asks, "arm4")

	peer.leave(t)
	if err := service.Evict(ctx, docID); err != nil {
		t.Fatalf("evict room %s after arm 4: %v", docID, err)
	}
	waitForNoLiveDocument(t, service, docID)
	return delta, nextWeak
}

// SCRATCH: not for commit.
func heapProfileForScratch(t *testing.T, docID string, asks int, arm string) {
	dir := os.Getenv("ROOM_HEAP_PROFILE")
	if dir == "" || asks < 2 {
		return
	}
	runtime.GC()
	f, err := os.Create(filepath.Join(dir, docID+"-"+arm+".heap"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := pprof.Lookup("heap").WriteTo(f, 0); err != nil {
		t.Fatal(err)
	}
}

func checkBlocksRead(t *testing.T, service *Service, docID string) {
	t.Helper()
	blocks, err := service.Blocks(context.Background(), docID)
	if err != nil {
		t.Fatalf("Blocks read on %s: %v", docID, err)
	}
	if len(blocks) == 0 {
		t.Fatalf("Blocks read on %s returned no blocks", docID)
	}
}

func checkEditedTextRead(t *testing.T, service *Service, docID string) {
	t.Helper()
	text, err := service.Text(context.Background(), docID)
	if err != nil {
		t.Fatalf("Text read on edited room %s: %v", docID, err)
	}
	if !strings.Contains(text, "## "+heapBrowserNew) {
		t.Fatalf("edited room %s Text does not contain browser edit %q", docID, heapBrowserNew)
	}
	if !strings.Contains(text, heapAgentNew) {
		t.Fatalf("edited room %s Text does not contain agent edit %q", docID, heapAgentNew)
	}
}

// checkTextWithAsksRead holds TextWithAsks of docID to asks asks, and an edited room's markdown,
// where expectEdits says the arm edited it, to both edits.
func checkTextWithAsksRead(t *testing.T, service *Service, docID string, asks int, expectEdits bool) {
	t.Helper()
	asked, err := service.TextWithAsks(context.Background(), docID, false)
	if err != nil {
		t.Fatalf("TextWithAsks read on %s: %v", docID, err)
	}
	if len(asked.Asks) != asks {
		t.Fatalf("TextWithAsks read on %s returned %d asks, want %d", docID, len(asked.Asks), asks)
	}
	if expectEdits {
		if !strings.Contains(asked.Markdown, "## "+heapBrowserNew) || !strings.Contains(asked.Markdown, heapAgentNew) {
			t.Fatalf("edited ask room %s TextWithAsks markdown does not hold both edits", docID)
		}
	}
}

func logHeapDelta(t *testing.T, treeCommit, fixture string, arm, trial int, delta int64) {
	t.Helper()
	t.Logf("room-heap: tree=%s fixture=%s arm=%d trial=%d delta=%d", treeCommit, fixture, arm, trial, delta)
}

func assertHeapRatio(t *testing.T, treeCommit, fixture string, numArm int, num int64, denArm int, den int64) {
	t.Helper()
	if den <= 0 {
		t.Errorf("room-heap: tree=%s fixture=%s arm=%d baseline denominator arm=%d is %d bytes, want > 0", treeCommit, fixture, numArm, denArm, den)
		return
	}
	ratio := float64(num) / float64(den)
	t.Logf("room-heap: ratio tree=%s fixture=%s arm=%d over=%d ratio=%.3f limit=1.250", treeCommit, fixture, numArm, denArm, ratio)
	if num*4 > den*5 {
		t.Errorf("room-heap: tree=%s fixture=%s arm %d (%d bytes) is %.3fx arm %d (%d bytes), past 1.25x bound",
			treeCommit, fixture, numArm, num, ratio, denArm, den)
	}
}

type heapPeerProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *storetest.LockedLog
	done   bool
}

func startHeapPeer(t *testing.T, serverURL, artifactID, login string) *heapPeerProcess {
	t.Helper()
	cmd := exec.Command(heapPeerCopy(t))
	cmd.Env = append(
		withoutEnvKeys(os.Environ(), heapPeerChildEnv, heapPeerURLEnv, heapPeerRoomEnv, heapPeerUserEnv),
		heapPeerChildEnv+"=1",
		heapPeerURLEnv+"="+serverURL,
		heapPeerRoomEnv+"="+artifactID,
		heapPeerUserEnv+"="+login,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("open heap peer stdin: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("open heap peer stdout: %v", err)
	}
	stderr := &storetest.LockedLog{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start heap peer child: %v", err)
	}
	proc := &heapPeerProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReader(stdout),
		stderr: stderr,
	}
	testcleanup.Add(t, proc.cleanup)
	return proc
}

func (p *heapPeerProcess) cleanup() {
	if p.done || p.cmd == nil {
		return
	}
	p.done = true
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	_ = p.cmd.Wait()
	p.cmd, p.stdin, p.stdout, p.stderr = nil, nil, nil, nil
}

func (p *heapPeerProcess) send(t *testing.T, cmd heapPeerCommand) {
	t.Helper()
	encoded, err := json.Marshal(cmd)
	if err != nil {
		t.Fatalf("encode heap peer command %q: %v", cmd.Op, err)
	}
	if _, err := p.stdin.Write(append(encoded, '\n')); err != nil {
		t.Fatalf("write heap peer command %q: %v\nstderr: %s", cmd.Op, err, p.stderr.String())
	}
	type readResult struct {
		line []byte
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		line, readErr := p.stdout.ReadBytes('\n')
		ch <- readResult{line: line, err: readErr}
	}()
	res := testwait.Receive(t, fmt.Sprintf("heap peer reply to %q", cmd.Op), ch)
	if res.err != nil {
		t.Fatalf("read heap peer reply to %q: %v\nstderr: %s", cmd.Op, res.err, p.stderr.String())
	}
	var reply heapPeerReply
	if err := json.Unmarshal(bytes.TrimSpace(res.line), &reply); err != nil {
		t.Fatalf("decode heap peer reply %q: %v\nstderr: %s", string(res.line), err, p.stderr.String())
	}
	if !reply.OK {
		t.Fatalf("heap peer command %q failed: %s\nstderr: %s", cmd.Op, reply.Error, p.stderr.String())
	}
}

func (p *heapPeerProcess) connect(t *testing.T, scope, wantSHA256 string) {
	t.Helper()
	p.send(t, heapPeerCommand{Op: "connect", Scope: scope, WantSHA256: wantSHA256})
}

func (p *heapPeerProcess) typeOver(t *testing.T, old, replacement string) {
	t.Helper()
	p.send(t, heapPeerCommand{Op: "type_over", Old: old, Replacement: replacement})
}

func (p *heapPeerProcess) leave(t *testing.T) {
	t.Helper()
	p.send(t, heapPeerCommand{Op: "leave"})
	_ = p.stdin.Close()
	err := p.cmd.Wait()
	stderrText := p.stderr.String()
	p.done = true
	p.cmd, p.stdin, p.stdout, p.stderr = nil, nil, nil, nil
	if err != nil {
		t.Fatalf("heap peer child exited with error after leave: %v\nstderr: %s", err, stderrText)
	}
}
