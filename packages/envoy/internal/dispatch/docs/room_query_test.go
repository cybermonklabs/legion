package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func newQueryProcesses(t *testing.T) processPair {
	t.Helper()
	return newQueryProcessesOnClock(t, nil)
}

func newQueryProcessesOnClock(t *testing.T, serviceClock clock.Clock) processPair {
	t.Helper()
	return newQueryProcessesOf(t, lostEditDocument, serviceClock)
}

func newQueryProcessesOf(t *testing.T, markdown string, serviceClock clock.Clock) processPair {
	t.Helper()
	pair := newSeededProcessPairOnClock(t, markdown, nil, serviceClock)
	holdRoomsResident(t, pair.taskB)
	pair.runRoomSync(t)
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

func paragraphHolding(t *testing.T, fragment *crdt.YXmlFragment, text string) (*crdt.YXmlElement, *crdt.YXmlText) {
	t.Helper()
	for _, child := range fragment.Children() {
		block, isElement := child.(*crdt.YXmlElement)
		if !isElement {
			continue
		}
		for _, inner := range block.Children() {
			if held, isText := inner.(*crdt.YXmlText); isText && held.ToString() == text {
				return block, held
			}
		}
	}
	t.Fatalf("the document has no paragraph %.40q", text)
	return nil, nil
}

func theSameID(id string) string { return id }

type roomChange func(t *testing.T, fragment *crdt.YXmlFragment) func(txn *crdt.Transaction)

func withoutEverySecondCharacter(text string) roomChange {
	return func(t *testing.T, fragment *crdt.YXmlFragment) func(txn *crdt.Transaction) {
		_, held := paragraphHolding(t, fragment, text)
		deletions := slices.Repeat([]crdt.Delta{{Op: crdt.DeltaOpDelete, Delete: 1}, {Op: crdt.DeltaOpRetain, Retain: 1}}, len(text)/2)
		return func(txn *crdt.Transaction) { held.ApplyDelta(txn, deletions) }
	}
}

func settingTheBlockID(text string, next func(id string) string) roomChange {
	return func(t *testing.T, fragment *crdt.YXmlFragment) func(txn *crdt.Transaction) {
		block, _ := paragraphHolding(t, fragment, text)
		id, held := block.GetAttribute(pmdoc.BlockIDAttr)
		if !held {
			t.Fatalf("the paragraph %q has no block id to set", text)
		}
		return func(txn *crdt.Transaction) { block.SetAttribute(txn, pmdoc.BlockIDAttr, next(id)) }
	}
}

func changeAsPeer(t *testing.T, room *crdt.Doc, change roomChange) (update []byte) {
	t.Helper()
	peer := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync a peer from the room: %v", err)
	}
	synced := peer.StateVector()
	peer.Transact(change(t, peer.GetXmlFragment(fragmentName)))
	return crdt.EncodeStateAsUpdateV1(peer, synced)
}

func (pair processPair) heldChangeOnB(t *testing.T, connection uint64, actor model.Actor, change roomChange) {
	t.Helper()
	pair.gateB.hold()
	pair.taskB.addConnection(pair.artifactID, connection, actor)
	room := pair.taskB.srv.GetDoc(pair.artifactID)
	if room == nil {
		t.Fatal("task B's room is not resident")
	}
	if err := crdt.ApplyUpdateV1(room, changeAsPeer(t, room, change), "peer"); err != nil {
		t.Fatalf("apply the peer's change to task B's room: %v", err)
	}
	waitFor(t, roomWait(t), "task B's append of the change to wait at the gate", func() bool { return pair.gateB.waiting.Load() == 1 })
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

type roomAnswerParts struct {
	parts map[int]roomAnswerPart
	last  int
}

func (p *roomAnswerParts) assemble() (roomAnswer, error) {
	answer := roomAnswer{}
	var updates strings.Builder
	for number := 0; number <= p.last; number++ {
		part, ok := p.parts[number]
		if !ok {
			return roomAnswer{}, fmt.Errorf("part %d of %d is missing", number, p.last+1)
		}
		answer.process = part.Process
		answer.holds = answer.holds || part.Holds
		answer.tooLarge = answer.tooLarge || part.TooLarge
		answer.actors = append(answer.actors, part.Actors...)
		updates.WriteString(part.Updates)
	}
	if updates.Len() > 0 {
		decoded, err := base64.StdEncoding.DecodeString(updates.String())
		if err != nil {
			return roomAnswer{}, err
		}
		answer.updates = decoded
	}
	return answer, nil
}

func askLegacyRoom(t *testing.T, pair processPair, kind string) []roomAnswer {
	t.Helper()
	answers, err := queryLegacyRoom(testwait.Context(t), pair, kind)
	if err != nil {
		t.Fatal(err)
	}
	return answers
}

func queryLegacyRoom(ctx context.Context, pair processPair, kind string) ([]roomAnswer, error) {
	observer, err := pair.database.Pool.Dedicated(ctx, "legacy room query observer")
	if err != nil {
		return nil, fmt.Errorf("connect the legacy room query observer: %w", err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(ctx, "listen "+documentAnswerChannel); err != nil {
		return nil, fmt.Errorf("listen for the legacy room answer: %w", err)
	}
	query := roomQuery{ID: uuid.NewString(), Sender: pair.taskA.processID, Room: pair.artifactID, Kind: kind}
	payload, err := json.Marshal(query)
	if err != nil {
		return nil, fmt.Errorf("encode the legacy room query: %w", err)
	}
	if _, err := pair.database.Pool.Exec(ctx, `select pg_notify($1, $2)`, documentQueryChannel, string(payload)); err != nil {
		return nil, fmt.Errorf("send the legacy room query: %w", err)
	}
	parts := &roomAnswerParts{parts: make(map[int]roomAnswerPart), last: -1}
	for {
		note, err := observer.WaitForNotification(ctx)
		if err != nil {
			return nil, fmt.Errorf("wait for the legacy room answer: %w", err)
		}
		var part roomAnswerPart
		if err := json.Unmarshal([]byte(note.Payload), &part); err != nil {
			return nil, fmt.Errorf("decode the legacy room answer: %w", err)
		}
		if part.ID != query.ID || part.Process != pair.taskB.processID {
			continue
		}
		parts.parts[part.Part] = part
		if part.Last {
			parts.last = part.Part
		}
		if parts.last >= 0 && len(parts.parts) == parts.last+1 {
			answer, err := parts.assemble()
			if err != nil {
				return nil, fmt.Errorf("assemble the legacy room answer: %w", err)
			}
			return []roomAnswer{answer}, nil
		}
	}
}

func TestAFlushWaitsForTheOtherProcessesHeldAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	defer pair.gateB.release()
	ctx := testwait.Context(t)
	returned := make(chan readOrError[[]roomAnswer], 1)
	go func() {
		answers, err := queryLegacyRoom(ctx, pair, roomQueryFlush)
		returned <- readOrError[[]roomAnswer]{Read: answers, Err: err}
	}()
	testwait.UntilBeforeAnswer(t, "B to wait on its held append for an older build's flush", "legacy flush", returned, func() (int, bool) {
		waiters := appendWaiters(pair.taskB, pair.artifactID)
		return waiters, waiters > 0
	})
	pair.gateB.release()
	got := testwait.Receive(t, "the older build's flush answer", returned)
	if got.Err != nil {
		t.Fatal(got.Err)
	}
	answers := got.Read
	if len(answers) != 1 || !answers[0].holds || len(answers[0].actors) != 0 {
		t.Fatalf("legacy flush answers = %+v", answers)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(text, "by bob") {
		t.Fatalf("legacy flush answered before bob's edit was stored: %q", text)
	}
}

func TestAShareReturnsTheOtherProcessesInFlightAppend(t *testing.T) {
	t.Parallel()
	stored := strings.Repeat("ab", 6000)
	pair := newQueryProcessesOf(t, lostEditDocument+"\n"+stored+"\n", nil)
	bob := model.Actor{Kind: "user", ID: "bob"}
	typed := "Bob's long paragraph " + strings.Repeat("with many words ", 6000) + "ends."
	pair.heldChangeOnB(t, 1, bob, withoutEverySecondCharacter(stored))
	defer pair.gateB.release()
	editAsPeer(t, pair.taskB, pair.artifactID, appendBlocks(t, typed+"\n"))
	answers := askLegacyRoom(t, pair, roomQueryShare)
	if len(answers) != 1 || !answers[0].holds || answers[0].tooLarge || len(answers[0].updates) <= roomSyncPayloadLimit || !reflect.DeepEqual(answers[0].actors, []model.Actor{bob}) {
		t.Fatalf("legacy share: %d answers, the first holds %t, too large %t, %d bytes, actors %+v; want bob's deletions in more than one notification, whatever he typed beside them",
			len(answers), answers[0].holds, answers[0].tooLarge, len(answers[0].updates), answers[0].actors)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(text, stored) {
		t.Fatal("the legacy share stored the held append")
	}
	shared := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates)
	if !strings.Contains(shared, strings.Repeat("b", len(stored)/2)) {
		t.Fatalf("the stored document with the legacy share still holds what bob deleted: %.200q", shared)
	}
	if strings.Contains(shared, "Bob's long paragraph") {
		t.Fatal("the legacy share holds the paragraph that bob typed; want his deletions alone")
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if count := strings.Count(storedMarkdown(t, pair.database, pair.artifactID), "Bob's long paragraph"); count != 1 {
		t.Fatalf("stored bob's paragraph %d times, want once", count)
	}
}

func deliverRoomQuery(t *testing.T, service *Service, sender, room, kind string) {
	t.Helper()
	payload, err := json.Marshal(roomQuery{ID: uuid.NewString(), Sender: sender, Room: room, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	service.roomQueries.query(context.Background(), string(payload))
}

// If this test fails because it is brittle, delete it.
func TestARoomQueryOfAnotherProcessEndsAPendingBatchesLinger(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pair := newQueryProcessesOnClock(t, fake)
	pair.taskB.roomQueries.wait = roomQueryWait
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	defer pair.gateB.release()
	state := pair.taskB.lockExistingState(pair.artifactID)
	if len(state.updateClasses) == 0 {
		pair.taskB.unlockState(pair.artifactID, state)
		t.Fatal("task B queued no class for bob's edit")
	}
	class := state.updateClasses[len(state.updateClasses)-1]
	lingering := state.appendLinger.wait()
	pair.taskB.unlockState(pair.artifactID, state)
	asked := time.Now()
	due := fake.Now().Add(roomQueryWait)
	deliverRoomQuery(t, pair.taskB, pair.taskA.processID, pair.artifactID, roomQueryFlush)
	testwait.Receive(t, "the legacy flush to wake B's lingering batch", lingering)
	state = pair.taskB.lockExistingState(pair.artifactID)
	flushed, waiters := state.appendsFlushed, state.appendWaiters
	pair.taskB.unlockState(pair.artifactID, state)
	if flushed.Before(asked) {
		t.Fatalf("task B recorded its appends flushed at %v, before the query at %v", flushed, asked)
	}
	if waiters == 0 {
		t.Fatal("task B counts no append waiter while its flush waits on persistence")
	}
	if _, wake, wait := pair.taskB.roomBatchThrough(pair.artifactID, class, true); wake != nil {
		t.Fatalf("the batch still lingers %v", wait)
	}
	requireDueAt(t, fake, "the legacy flush's wait for B's held append", due)
	if waiters := appendWaiters(pair.taskB, pair.artifactID); waiters == 0 {
		t.Fatal("the legacy flush stopped waiting before its deadline")
	}
	fake.Advance(time.Nanosecond)
	testwait.Until(t, "the legacy flush's append waiter to leave at its deadline", func() (int, bool) {
		waiters := appendWaiters(pair.taskB, pair.artifactID)
		return waiters, waiters == 0
	})
	if waiting := pair.gateB.waiting.Load(); waiting != 1 {
		t.Fatalf("task B has %d appends held at the flush deadline, want one", waiting)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(text, "by bob") {
		t.Fatalf("the flush deadline stored bob's held append: %q", text)
	}
}

func TestAShareHoldsEveryQueuedUpdateOfAPendingBatch(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	replacing := func(paragraph, typed string) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			return appendBlocks(t, typed+"\n")(withoutTopLevelBlock(paragraph)(tree))
		}
	}
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, replacing("Alpha paragraph.", "Bob's first paragraph."))
	defer pair.gateB.release()
	editAsPeer(t, pair.taskB, pair.artifactID, replacing("Bravo paragraph.", "Bob's second paragraph."))
	answers := askLegacyRoom(t, pair, roomQueryShare)
	shared := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates)
	for _, paragraph := range []string{"Alpha paragraph.", "Bravo paragraph."} {
		if strings.Contains(shared, paragraph) {
			t.Fatalf("the stored document with the legacy share still holds %q, which bob deleted: %s", paragraph, shared)
		}
	}
	bus, answered := pair.taskB.Queried(testwait.Context(t), roombus.Query{Room: pair.artifactID, Kind: roombus.QueryShare})
	if !answered {
		t.Fatal("task B holds the room and answered no share on the bus")
	}
	whole := storedDocumentWith(t, pair.database, pair.artifactID, bus.Updates)
	for paragraph, stands := range map[string]bool{
		"Alpha paragraph.": false, "Bravo paragraph.": false, "Bob's first paragraph.": true, "Bob's second paragraph.": true,
	} {
		if strings.Contains(whole, paragraph) != stands {
			t.Errorf("the stored document with the bus's share holds %q: %t, want %t as bob left it: %s", paragraph, !stands, stands, whole)
		}
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	instance := pair.taskB.instanceOf(pair.taskB.srv.GetDoc(pair.artifactID))
	if instance == nil || len(instance.unstoredUpdates()) != 0 {
		t.Fatal("the stored batch remains listed as unstored")
	}
	for _, paragraph := range []string{"Bob's first paragraph.", "Bob's second paragraph."} {
		if count := strings.Count(storedMarkdown(t, pair.database, pair.artifactID), paragraph); count != 1 {
			t.Fatalf("stored %q %d times, want once", paragraph, count)
		}
	}
}

func TestAShareTooLargeForOneQueryAnswersTooLarge(t *testing.T) {
	t.Parallel()
	stored := strings.Repeat("ab", 20000)
	pair := newQueryProcessesOf(t, stored+"\n", nil)
	pair.heldChangeOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, withoutEverySecondCharacter(stored))
	defer pair.gateB.release()
	answers := askLegacyRoom(t, pair, roomQueryShare)
	if len(answers) != 1 || !answers[0].holds || !answers[0].tooLarge || len(answers[0].updates) != 0 {
		t.Fatalf("legacy share answers = %+v, want too large without updates", answers)
	}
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

func TestARoomAnswerTooLargeForOneNotificationIsSplitIntoParts(t *testing.T) {
	t.Parallel()
	actors := make([]model.Actor, 0, 300)
	for index := range 300 {
		actors = append(actors, model.Actor{Kind: "user", ID: fmt.Sprintf("reader-with-a-long-login-%03d", index)})
	}
	updates := []byte(strings.Repeat("an update's bytes ", 2000))
	payloads, err := roomAnswerPayloads(nil, roomAnswerPart{ID: "query", Process: "member", Holds: true}, actors, base64.StdEncoding.EncodeToString(updates))
	if err != nil || len(payloads) < 3 {
		t.Fatalf("split answer: %d parts, %v", len(payloads), err)
	}
	parts := &roomAnswerParts{parts: make(map[int]roomAnswerPart), last: -1}
	for _, payload := range slices.Backward(payloads) {
		if len(payload) > roomSyncPayloadLimit {
			t.Fatalf("legacy answer exceeds the payload bound: %d", len(payload))
		}
		var part roomAnswerPart
		if err := json.Unmarshal([]byte(payload), &part); err != nil {
			t.Fatal(err)
		}
		parts.parts[part.Part] = part
		if part.Last {
			parts.last = part.Part
		}
	}
	answer, err := parts.assemble()
	if err != nil || !answer.holds || answer.process != "member" || !reflect.DeepEqual(answer.actors, actors) || string(answer.updates) != string(updates) {
		t.Fatalf("legacy answer did not round trip: %+v, %v", answer, err)
	}
}

var notifiedChannel = regexp.MustCompile(`pg_notify\s*\(\s*(?:'([^']+)'|\$(\d+))?`)

func channelsTheDatabaseNotifies(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select pg_get_functiondef(oid) from pg_proc
		where pronamespace = 'public'::regnamespace and prokind in ('f', 'p')`)
	if err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	definitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	var channels []string
	for _, definition := range definitions {
		for _, named := range notifiedChannel.FindAllStringSubmatch(definition, -1) {
			if named[1] == "" {
				t.Fatalf("a function of the database notifies a channel that its text does not name, so no test can listen on it:\n%s", definition)
			}
			channels = append(channels, named[1])
		}
	}
	return channels
}

func channelsTheRoomsHear(service *Service) []string {
	var channels []string
	for _, handler := range newRoomSync(service).handlers() {
		for _, channel := range handler.channels {
			channels = append(channels, channel.name)
		}
	}
	return channels
}

func channelsNotifiedBy(t *testing.T, recorder *roundTripRecorder) []string {
	t.Helper()
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	var channels []string
	for _, trip := range recorder.trips {
		if trip.prepare {
			continue
		}
		for _, sql := range trip.sql {
			for _, named := range notifiedChannel.FindAllStringSubmatch(sql, -1) {
				channel := named[1]
				if at, err := strconv.Atoi(named[2]); err == nil && !trip.batch && at <= len(trip.args) {
					channel, _ = trip.args[at-1].(string)
				}
				if channel == "" {
					t.Fatalf("a process notified a channel that this test cannot read off its statement:\n%s", sql)
				}
				channels = append(channels, channel)
			}
		}
	}
	return channels
}

type listeningLogin struct {
	conn  *pgx.Conn
	heard []*pgconn.Notification
}

func listenWithNoRights(t *testing.T, database *store.Store, channels []string) *listeningLogin {
	t.Helper()
	ctx := testwait.Context(t)
	role, password := "listener_"+strings.ReplaceAll(uuid.NewString(), "-", ""), uuid.NewString()
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create the listening login (this test needs a role that may create roles): %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the listening login: %v", err)
		}
	})
	reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
	conn, err := reopened.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("connect the listening login: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	for _, channel := range channels {
		if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return &listeningLogin{conn: conn}
}

func (l *listeningLogin) hearUntil(t *testing.T, what string, last func(*pgconn.Notification) bool) {
	t.Helper()
	for {
		notification, err := l.conn.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("listen until %s: %v", what, err)
		}
		l.heard = append(l.heard, notification)
		if last(notification) {
			return
		}
	}
}

var base64Run = regexp.MustCompile(`[A-Za-z0-9+/]{4,}`)

func readableIn(payload string) string {
	readable := payload
	for _, run := range base64Run.FindAllString(payload, -1) {
		if decoded, err := base64.StdEncoding.DecodeString(run[:len(run)-len(run)%4]); err == nil {
			readable += "\n" + string(decoded)
		}
	}
	return readable
}

func TestALoginHearsNoTypedTextAndNoSessionTitle(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	statements := new(roundTripRecorder)
	service, gate := newGatedServiceInstanceOnClock(t, storetest.TracedStore(t, database, statements), nil, nil)
	service.roomQueries.wait = roomWait(t)
	server := newTestServer(t, service)
	channels := append(channelsTheRoomsHear(service), documentAnswerChannel)
	login := listenWithNoRights(t, database, append(channelsTheDatabaseNotifies(t, database), append(channels, documentTestMarkerChannel)...))
	seedServiceText(t, service, artifactID, lostEditDocument)
	runRoomSync(t, newRoomSync(service))

	const title = "Moonlit ledger of Wexcombe"
	session := tokenSession()
	session.Origin = &model.ActorOrigin{Host: "devbox", SessionTitle: title}
	connectWithScope(t, handedCallerServer(t, service, SocketCaller{Actor: session}).URL, artifactID, session.ID, "readonly", lostEditDocument)
	page := connectWithScope(t, server.URL, artifactID, "carol", "read-write", lostEditDocument)
	gate.hold()
	defer gate.release()
	typeOver(t, page, "Alpha paragraph.", "Alpha Quillfeather marmalade.")
	waitFor(t, roomWait(t), "the append of carol's typing to wait at the gate", func() bool { return gate.waiting.Load() == 1 })
	asked, err := pmdoc.Parse(":::ask{#thistledown-gooseberry urgency=\"med\" multiple=\"false\"}\nWhich juniper goes first?\n:::\n")
	if err != nil {
		t.Fatalf("parse the question: %v", err)
	}
	editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, asked.Children...)
		return tree
	})

	query, err := json.Marshal(roomQuery{ID: uuid.NewString(), Sender: uuid.NewString(), Room: artifactID, Kind: roomQueryShare})
	if err != nil {
		t.Fatalf("encode the query: %v", err)
	}
	if _, err := login.conn.Exec(ctx, `select pg_notify($1, $2)`, documentQueryChannel, string(query)); err != nil {
		t.Fatalf("send the query: %v", err)
	}
	var answer roomAnswerPart
	login.hearUntil(t, "the server's answer", func(notification *pgconn.Notification) bool {
		return notification.Channel == documentAnswerChannel && json.Unmarshal([]byte(notification.Payload), &answer) == nil && answer.Last
	})
	gate.release()
	settleCurrentGeneration(t, service, artifactID)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "Quillfeather marmalade") || !strings.Contains(stored, "thistledown-gooseberry") {
		t.Fatalf("the store reads %q, want carol's text and question in it", stored)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, documentTestMarkerChannel); err != nil {
		t.Fatalf("send the marker behind every other notification: %v", err)
	}
	login.hearUntil(t, "the marker", func(notification *pgconn.Notification) bool { return notification.Channel == documentTestMarkerChannel })

	if want := []model.Actor{{Kind: "session", ID: session.ID}, {Kind: "user", ID: "carol"}}; !answer.Holds || answer.Updates == "" || !reflect.DeepEqual(answer.Actors, want) {
		t.Errorf("the answer holds the document %t, %d characters of updates and the actors %+v; want the deletions of carol's typing and the kind and the id of each actor, %+v",
			answer.Holds, len(answer.Updates), answer.Actors, want)
	}
	for _, notification := range login.heard {
		readable := readableIn(notification.Payload)
		for _, text := range []string{"Quillfeather", "marmalade", "Alpha", "juniper", "thistledown", "gooseberry", title, "Moonlit", "Wexcombe"} {
			if strings.Contains(readable, text) {
				t.Errorf("a login with no right in the database hears %q on %s: %.700q", text, notification.Channel, readable)
			}
		}
	}
	for _, channel := range channelsNotifiedBy(t, statements) {
		if !slices.Contains(channels, channel) {
			t.Errorf("a process notified %s, which the login does not listen on: register the channel with the room sync, or add it here", channel)
		}
	}
}

func TestTheDeletionsOfAnUpdateHoldNoStruct(t *testing.T) {
	t.Parallel()
	const seed = "Alpha paragraph."
	stored := crdt.New(crdt.WithClientID(1))
	text := stored.GetText("text")
	stored.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, seed, nil) })
	state := crdt.EncodeStateAsUpdateV1(stored, nil)
	typing := func(client crdt.ClientID, changes ...func(*crdt.Transaction, *crdt.YText)) (updates [][]byte) {
		doc := crdt.New(crdt.WithClientID(client))
		if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
			t.Fatalf("read the stored text: %v", err)
		}
		typed := doc.GetText("text")
		for _, change := range changes {
			before := doc.StateVector()
			doc.Transact(func(txn *crdt.Transaction) { change(txn, typed) })
			updates = append(updates, crdt.EncodeStateAsUpdateV1(doc, before))
		}
		return updates
	}
	insert := func(at int, words string) func(*crdt.Transaction, *crdt.YText) {
		return func(txn *crdt.Transaction, text *crdt.YText) { text.Insert(txn, at, words, nil) }
	}
	remove := func(at, length int) func(*crdt.Transaction, *crdt.YText) {
		return func(txn *crdt.Transaction, text *crdt.YText) { text.Delete(txn, at, length) }
	}
	bob := typing(2, insert(0, "one "), insert(0, "two "), insert(0, "three "), remove(14, 5))
	carol := typing(3, insert(0, "four "), remove(5, 6))
	for _, row := range []struct {
		name    string
		updates [][]byte
		want    string
	}{
		{"typing alone", bob[:1], seed},
		{"typing and a deletion", bob, " paragraph."},
		{"a gap behind the first struct", [][]byte{bob[0], bob[2], bob[3]}, " paragraph."},
		{"a gap before the first struct", [][]byte{bob[2], bob[3]}, " paragraph."},
		{"two writers", append(slices.Clone(bob), carol...), "paragraph."},
		{"a deletion alone", carol[1:], "paragraph."},
	} {
		t.Run(row.name, func(t *testing.T) {
			whole, err := mergeUpdates(row.updates)
			if err != nil {
				t.Fatalf("merge the updates: %v", err)
			}
			deletions, err := deletionsOf(whole)
			if err != nil {
				t.Fatalf("cut the update to its deletions: %v", err)
			}
			from, to, err := crdt.ParseUpdateMeta(deletions)
			if err != nil {
				t.Fatalf("read the cut update: %v", err)
			}
			if len(to) != 0 {
				t.Errorf("the cut update still holds structs of %d writers, from %v to %v, want none", len(to), from, to)
			}
			reader := crdt.New(crdt.WithClientID(9))
			for _, update := range [][]byte{state, deletions} {
				if err := crdt.ApplyUpdateV1(reader, update, nil); err != nil {
					t.Fatalf("apply an update: %v", err)
				}
			}
			if got := reader.GetText("text").ToString(); got != row.want {
				t.Errorf("the stored text reads %q after the cut update, want %q", got, row.want)
			}
		})
	}
}

func TestTheDeletionsOfAnUpdateGiveItsVerdict(t *testing.T) {
	t.Parallel()
	seed := crdt.New(crdt.WithClientID(1))
	tree, err := pmdoc.Parse(lostEditDocument)
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	fragment := seed.GetXmlFragment(fragmentName)
	seed.Transact(func(txn *crdt.Transaction) { err = pmdoc.Update(txn, fragment, tree) })
	if err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	agent, _ := peerEdit(t, seed, replaceRun("Alpha paragraph.", "Alpha paragraph, by the agent."))
	inserted, err := pmdoc.AuthoredTextRuns(agent.GetXmlFragment(fragmentName), agent.ClientID(), 0, nil)
	if err != nil || len(inserted) != 1 {
		t.Fatalf("the agent's text stands in %d blocks, %v; want one", len(inserted), err)
	}
	written := make(map[string]struct{}, len(inserted))
	for block := range inserted {
		written[block] = struct{}{}
	}
	check := newLossCheck(agent.ClientID(), 0, []map[string]struct{}{written}, inserted)
	edited := func(edit func(*pmdoc.Node) *pmdoc.Node) []byte {
		_, update := peerEdit(t, seed, edit)
		return update
	}
	merged := func(updates ...[]byte) []byte {
		update, err := mergeUpdates(updates)
		if err != nil {
			t.Fatalf("merge the updates: %v", err)
		}
		return update
	}
	typist, typed := peerEdit(t, seed, appendBlocks(t, "Charlie paragraph.\n"))
	_, typedAway := peerEdit(t, typist, withoutTopLevelBlock("Charlie paragraph."))
	mover, moved := peerEdit(t, seed, movingTopLevelBlockLast("Alpha paragraph."))
	_, movedBack := peerEdit(t, mover, movingTopLevelBlockLast("Bravo paragraph."))
	deleted := edited(withoutTopLevelBlock("Alpha paragraph."))
	idSetAgain := changeAsPeer(t, seed, settingTheBlockID("Alpha paragraph.", theSameID))
	idChanged := changeAsPeer(t, seed, settingTheBlockID("Alpha paragraph.", func(id string) string { return id + "-other" }))
	for _, row := range []struct {
		name                  string
		update                []byte
		byUpdate, byDeletions []int
	}{
		{"the block is deleted", deleted, []int{0}, []int{0}},
		{"the block is moved", moved, []int{0}, []int{0}},
		{"the block gets another id", idChanged, []int{0}, []int{0}},
		{"the block's id is set again and the block deleted", merged(idSetAgain, deleted), []int{0}, []int{0}},
		{"the text around the agent's is typed over", edited(replaceRun("Alpha paragraph.", "Omega.")), nil, nil},
		{"another block is deleted", edited(withoutTopLevelBlock("Bravo paragraph.")), nil, nil},
		{"a block is added", typed, nil, nil},
		{"a block is added and deleted before it is stored", merged(typed, typedAway), nil, nil},
		{"the block is moved and moved back", merged(moved, movedBack), nil, []int{0}},
		{"the block's id is set again", idSetAgain, nil, []int{0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			deletions, err := deletionsOf(row.update)
			if err != nil {
				t.Fatalf("cut the update to its deletions: %v", err)
			}
			for _, answer := range []struct {
				form    string
				updates []byte
				lost    []int
			}{{"the whole update, as the release before sends it", row.update, row.byUpdate}, {"its deletions", deletions, row.byDeletions}} {
				lost, err := lostWithSharedUpdates(nil, "room", check, agent, []roomAnswer{{holds: true, updates: answer.updates}})
				if err != nil {
					t.Fatalf("judge %s: %v", answer.form, err)
				}
				if !slices.Equal(lost, answer.lost) {
					t.Errorf("with %s the lost operations are %v, want %v", answer.form, lost, answer.lost)
				}
			}
		})
	}
}
