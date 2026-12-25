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

// heapFixtureMarkdown is the prose the prose and ask fixtures hold: the check's 1 MiB, 57,600
// elements, or 128 KiB in CI, where every arm's ratio was measured within 0.03 of the 1 MiB's.
func heapFixtureMarkdown(t *testing.T) string {
	t.Helper()
	size := 128 << 10
	if checkFixtures() {
		size = 1 << 20
	}
	prose := proseMarkdown(t, size)
	t.Logf("room-heap: prose holds %d bytes (%s=%q)", len(prose), checkFixturesEnv, os.Getenv(checkFixturesEnv))
	return prose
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

// heapAsksChecksFixtureMarkdown is a head of prose and then heapAsksChecksBlocks asks and as many
// checks, the head 64 KiB for 400 of each and in that proportion for fewer, so the blocks' share
// of the document, which the Blocks read's ratio follows, is the same at either count.
func heapAsksChecksFixtureMarkdown(prose string) string {
	blocks := heapAsksChecksBlocks()
	head := prose[:min(len(prose), (64<<10)*blocks/400)]
	if end := strings.LastIndex(head, "\n\n"); end > 0 {
		head = head[:end]
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(head, "\n"))
	for block := range blocks {
		fmt.Fprintf(&b, "\n\n:::ask{#q%d urgency=\"low\"}\nShip part %d now?\n\n- Yes: Now.\n- No: Later.\n:::", block, block)
		fmt.Fprintf(&b, "\n\n:::check{#k%d subject=\"code\" program=\"worker\"}\nPart %d passes its check.\n:::", block, block)
	}
	b.WriteString("\n")
	return b.String()
}

// heapAsksChecksBlocks is how many asks, and as many checks, the asks-and-checks fixture holds:
// 400 for the check's run, 100 in CI, where every ratio was measured within 0.01 of the 400's.
func heapAsksChecksBlocks() int {
	if checkFixtures() {
		return 400
	}
	return 100
}

type preparedHeapFixture struct {
	state     []byte
	canonical string
	sha256    string
}

// heapFixture is one document the room heap test measures: its name in the figures, its markdown
// built from the prose (heapFixtureMarkdown), the asks its reads answer, whether it measures the
// decoded document alone (arm 1), and the number its trials' issues count up from.
type heapFixture struct {
	name     string
	markdown func(t *testing.T, prose string) string
	asks     int
	decoded  bool
	issues   int
}

// Each fixture is a subtest with a harness of its own, so a test part can run some of them; run
// by name, the test runs all four. A -test.run that selects none of them fails rather than
// passing on no measurement.
//
//nolint:paralleltest // measures heap statistics (runtime.GC, runtime.ReadMemStats).
func TestAnEditedRoomHoldsOneCopyOfItsDocument(t *testing.T) {
	treeCommit := os.Getenv(heapTreeCommitEnv)
	if treeCommit == "" {
		treeCommit = "unknown"
	}
	ran := 0
	for _, fixture := range []heapFixture{
		{name: "prose", markdown: func(_ *testing.T, prose string) string { return prose }, decoded: true, issues: 1},
		{name: "ask", markdown: heapAskFixtureMarkdown, asks: 1, issues: 100},
		{name: "task", markdown: func(_ *testing.T, prose string) string { return heapTaskFixtureMarkdown(prose) }, issues: 200},
		{name: "asks-checks", markdown: func(_ *testing.T, prose string) string { return heapAsksChecksFixtureMarkdown(prose) }, asks: heapAsksChecksBlocks(), issues: 300},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			ran++
			measureHeapFixture(t, treeCommit, fixture)
		})
	}
	if ran == 0 {
		t.Fatal("room-heap: -test.run selected no fixture: name prose, ask, task or asks-checks")
	}
}

// measureHeapFixture takes each arm's figure for fixture, the least of heapTestTrials deltas
// against its own warmed harness, and holds each arm to the 1.25 bound over the arm before it.
func measureHeapFixture(t *testing.T, treeCommit string, fixture heapFixture) {
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	holdRoomsResident(t, service)
	httpServer := newTestServer(t, service)

	prepared, templateID, lastDoc := prepareHeapFixture(t, service, 1, fixture.markdown(t, heapFixtureMarkdown(t)))
	allDocs := []string{templateID}
	lastDoc = warmHeapService(t, service, httpServer.URL, "DOC-1", templateID, prepared.sha256, allDocs, lastDoc)

	arms := []int{2, 3, 4}
	if fixture.decoded {
		arms = []int{1, 2, 3, 4}
	}
	deltas := map[int][]int64{}
	record := func(arm, trial int, delta int64) {
		logHeapDelta(t, treeCommit, fixture.name, arm, trial, delta)
		deltas[arm] = append(deltas[arm], delta)
	}
	for trial := 1; trial <= heapTestTrials; trial++ {
		issueNum := fixture.issues + trial
		issueKey := fmt.Sprintf("DOC-%d", issueNum)
		docID := seedHeapTrialDocument(t, service, issueNum, prepared.canonical, prepared.state)
		allDocs = append(allDocs, docID)

		if fixture.decoded {
			var decoded int64
			decoded, lastDoc = measureDecodedDocumentArm(t, service, allDocs, lastDoc, prepared.state)
			record(1, trial, decoded)
		}
		var read, blocks, edited int64
		read, blocks, lastDoc = measureReadAndBlocksArms(t, service, httpServer.URL, issueKey, docID, prepared.sha256, fixture.asks, allDocs, lastDoc)
		record(2, trial, read)
		record(3, trial, blocks)
		edited, lastDoc = measureEditedArm(t, service, httpServer.URL, issueKey, docID, prepared.sha256, fixture.asks, allDocs, lastDoc)
		record(4, trial, edited)
	}

	figures := map[int]int64{}
	for _, arm := range arms {
		figures[arm] = slices.Min(deltas[arm])
		t.Logf("room-heap: figure tree=%s fixture=%s arm=%d bytes=%d", treeCommit, fixture.name, arm, figures[arm])
	}
	for _, arm := range arms {
		t.Logf("room-heap: spread tree=%s fixture=%s arm=%d min=%d max=%d", treeCommit, fixture.name, arm, slices.Min(deltas[arm]), slices.Max(deltas[arm]))
	}
	if fixture.decoded {
		assertHeapRatio(t, treeCommit, fixture.name, 2, figures[2], 1, figures[1])
	}
	assertHeapRatio(t, treeCommit, fixture.name, 3, figures[3], 2, figures[2])
	assertHeapRatio(t, treeCommit, fixture.name, 4, figures[4], 2, figures[2])
}

func prepareHeapFixture(t *testing.T, service *Service, issueNumber int, markdown string) (preparedHeapFixture, string, weak.Pointer[crdt.Doc]) {
	t.Helper()
	ctx := context.Background()
	rendered, _, _, err := seedRendering(markdown)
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
	defer func() { _ = tx.Rollback(ctx) }()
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

	peer.leave(t)
	if err := service.Evict(ctx, docID); err != nil {
		t.Fatalf("evict room %s after arm 4: %v", docID, err)
	}
	waitForNoLiveDocument(t, service, docID)
	return delta, nextWeak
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
	// A build without TestMain must refuse recursive copies of its test process.
	if os.Getenv(heapPeerChildEnv) == "1" {
		t.Fatalf("this process has %s=1 and runs the test: this build of the tests has no TestMain that runs the peer", heapPeerChildEnv)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(),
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
