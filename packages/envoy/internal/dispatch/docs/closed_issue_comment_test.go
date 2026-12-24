package docs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
			By:        ActorRef(actor),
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

func closeIssueAgo(t *testing.T, database *store.Store, issueKey string, ago time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update issues set closed_at = now() - make_interval(secs => $2) where key = $1`,
		issueKey, ago.Seconds()); err != nil {
		t.Fatalf("close issue %s %v ago: %v", issueKey, ago, err)
	}
}

<<<<<<< ours
// A comment's anchor written while a room of this process holds the document, on a process whose
// listener has not heard the close (its redial outlasts closeMargin), meets a room still taking
// its browsers' keystrokes. A warm fork is made on them, so the write must store them ahead of
// its own append (recordLiveOperation), and the gate refuses an update the room took that long
// after the close (gateAppend, appendBrowser) - which turned the comment a closed issue takes
// into a 409 ISSUE_CLOSED. The write forks cold instead (readFork): the mark goes on the text the
// store holds, the room's own update is left for the append that closes the room for its issue
// (refuseClosedIssueAppend), and the comment is written.
||||||| base
// A comment's anchor written while no room of this process holds the document is a cold write,
// and its publish arms the settlement the room's update observer would have armed for a
// published update (publishLiveWrite). That settlement runs on the closed issue as on an open
// one: its warm-up load carries the owner-verified mark, which allowInject admits on a closed
// issue, and it commits, taking the document's pending-settlement row (clearSettlementPending).
// When the warm-up load was refused (ErrIssueClosed) and the refusal counted as a failure, each
// refusal was retried and the third failed the room (retrySettleLocked): three ERROR lines
// behind the comment's 201, and then every write to the document answered 503 until the room
// recovered. The settlement is held as it starts until the test has read the row the comment's
// write left, so the row's going is the settlement's doing.
func TestAnAnchoredCommentOnAClosedIssueWithNoRoomFailsNoRoom(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	settle := 50 * time.Millisecond
	service.settle = settle
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	var hold atomic.Bool
	started := make(chan struct{})
	proceed := make(chan struct{})
	var release sync.Once
	letSettle := func() { release.Do(func() { close(proceed) }) }
	testcleanup.Add(t, letSettle)
	service.beforeSettleStart = func(string) {
		if hold.CompareAndSwap(true, false) {
			close(started)
			<-proceed
		}
	}
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)
	ctx := context.Background()
	owesNothing := func() bool {
		owed, err := settlementPending(ctx, service.store.Pool, artifactID)
		return err == nil && !owed
	}
	settleCurrentGeneration(t, service, artifactID)
	if !owesNothing() {
		t.Fatal("the document still owes a settlement after the seed's settlement")
	}
	closeDocumentRoom(t, service, artifactID)
	writeIssueClosed(t, service.store, "DOC-1", true)
	hold.Store(true)

	alice := model.Actor{Kind: "user", ID: "alice"}
	anchored, err := commentAnchor(service, artifactID, "c1", "before", alice)
	if err != nil {
		t.Fatalf("a comment's anchor on the closed issue, with no room of the document: %v", err)
	}
	if anchored.Quote != "before" {
		t.Fatalf("the comment's mark anchored = %#v, want the quote it marked", anchored)
	}
	if service.roomHeld(artifactID) {
		t.Fatal("the cold comment write loaded a room of the document")
	}
	select {
	case <-started:
	case <-time.After(roomWait(t)):
		t.Fatal("the cold write armed no settlement, so this test no longer covers the settlement its publish arms")
	}
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement after the comment = %t (%v), want the pending-settlement row its write left", owed, err)
	}
	letSettle()
	waitFor(t, roomWait(t), "the closed issue's settlement to commit, taking the document's pending-settlement row", owesNothing)
	deadline := time.Now().Add(10 * settle)
	for time.Now().Before(deadline) && !failed.Load() {
		time.Sleep(settle / 5)
	}
	state := service.lockState(artifactID)
	failures := state.settleFailures
	service.unlockState(artifactID, state)
	if failed.Load() || failures != 0 {
		t.Fatalf("the closed issue's settlement was counted %d failure(s), room failed=%t; it logged: %s",
			failures, failed.Load(), logs.Lines("settle"))
	}
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the document's room = %v, want no failed room", err)
	}
	if lines := logs.Lines("dispatch: settle document"); lines != "" {
		t.Fatalf("the closed issue's settlement logged an error: %s", lines)
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the closed issue's document after its comment: %v", err)
	}
	if !strings.Contains(text, "before the close") {
		t.Fatalf("the closed issue's document reads %q, want the text the comment was anchored in", text)
	}
	if _, err := commentAnchor(service, artifactID, "c2", "close", alice); err != nil {
		t.Fatalf("a second comment's anchor on the closed issue: %v", err)
	}
}

// A comment's anchor written while a room of this process holds the document, on a process whose
// listener has not heard the close (its redial outlasts closeMargin), meets a room still taking
// its browsers' keystrokes. A warm fork is made on them, so the write must store them ahead of
// its own append (recordLiveOperation), and the gate refuses an update the room took that long
// after the close (gateAppend, appendBrowser) - which turned the comment a closed issue takes
// into a 409 ISSUE_CLOSED. The write forks cold instead (readFork): the mark goes on the text the
// store holds, the room's own update is left for the append that closes the room for its issue
// (refuseClosedIssueAppend), and the comment is written.
=======
func TestAnAnchoredCommentOnAClosedIssueWithNoRoomFailsNoRoom(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	settle := 50 * time.Millisecond
	service.settle = settle
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	var hold atomic.Bool
	started := make(chan struct{})
	proceed := make(chan struct{})
	var release sync.Once
	letSettle := func() { release.Do(func() { close(proceed) }) }
	testcleanup.Add(t, letSettle)
	service.beforeSettleStart = func(string) {
		if hold.CompareAndSwap(true, false) {
			close(started)
			<-proceed
		}
	}
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)
	ctx := context.Background()
	owesNothing := func() bool {
		owed, err := settlementPending(ctx, service.store.Pool, artifactID)
		return err == nil && !owed
	}
	settleCurrentGeneration(t, service, artifactID)
	if !owesNothing() {
		t.Fatal("the document still owes a settlement after the seed's settlement")
	}
	closeDocumentRoom(t, service, artifactID)
	writeIssueClosed(t, service.store, "DOC-1", true)
	hold.Store(true)

	alice := model.Actor{Kind: "user", ID: "alice"}
	anchored, err := commentAnchor(service, artifactID, "c1", "before", alice)
	if err != nil {
		t.Fatalf("a comment's anchor on the closed issue, with no room of the document: %v", err)
	}
	if anchored.Quote != "before" {
		t.Fatalf("the comment's mark anchored = %#v, want the quote it marked", anchored)
	}
	if service.roomHeld(artifactID) {
		t.Fatal("the cold comment write loaded a room of the document")
	}
	select {
	case <-started:
	case <-time.After(roomWait(t)):
		t.Fatal("the cold write armed no settlement, so this test no longer covers the settlement its publish arms")
	}
	if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement after the comment = %t (%v), want the pending-settlement row its write left", owed, err)
	}
	letSettle()
	waitFor(t, roomWait(t), "the closed issue's settlement to commit, taking the document's pending-settlement row", owesNothing)
	waitFor(t, roomWait(t), "the closed issue's settlement to end", func() bool { return !settlementUnderway(service, artifactID) })
	state := service.lockState(artifactID)
	failures := state.settleFailures
	service.unlockState(artifactID, state)
	if failed.Load() || failures != 0 {
		t.Fatalf("the closed issue's settlement was counted %d failure(s), room failed=%t; it logged: %s",
			failures, failed.Load(), logs.Lines("settle"))
	}
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the document's room = %v, want no failed room", err)
	}
	if lines := logs.Lines("dispatch: settle document"); lines != "" {
		t.Fatalf("the closed issue's settlement logged an error: %s", lines)
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the closed issue's document after its comment: %v", err)
	}
	if !strings.Contains(text, "before the close") {
		t.Fatalf("the closed issue's document reads %q, want the text the comment was anchored in", text)
	}
	if _, err := commentAnchor(service, artifactID, "c2", "close", alice); err != nil {
		t.Fatalf("a second comment's anchor on the closed issue: %v", err)
	}
}

>>>>>>> theirs
func TestAnAnchoredCommentOnAClosedIssueIsWrittenWhileItsRoomHoldsAnUnstoredUpdate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before the close")
	service, held := closedIssueRoomService(t, database, artifactID)
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)

	alice := model.Actor{Kind: "user", ID: "alice"}
	holdOneRoomUpdate(t, held, func() {
		browserReplaceText(t, service, artifactID, "before the close\n\ntyped in the room\n", alice)
	})
	closeIssueAgo(t, database, "DOC-1", closeMargin+30*time.Second)

	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	anchored, err := commentAnchor(service, artifactID, "c1", "before", alice)
	if err != nil {
		t.Fatalf("a comment's anchor on the closed issue, with a room holding an unstored update: %v", err)
	}
	if anchored.Quote != "before" {
		t.Fatalf("the comment's mark anchored = %#v, want the quote it marked", anchored)
	}
	if stored := storedDocumentWith(t, database, artifactID); strings.Contains(stored, "typed in the room") {
		t.Fatalf("the stored document = %q, want the comment's write to have stored none of the room's updates on the closed issue", stored)
	}
	if failed.Load() {
		t.Fatal("the comment's write failed the document's room")
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the closed issue's document after its comment: %v", err)
	}
	if !strings.Contains(text, "before the close") {
		t.Fatalf("the closed issue's document reads %q, want the text the comment was anchored in", text)
	}
	if _, err := commentAnchor(service, artifactID, "c2", "close", alice); err != nil {
		t.Fatalf("a second comment's anchor on the closed issue: %v", err)
	}
}

func TestAnAnchoredCommentOnAClosedIssuePinsAStoredVersionWhileItsRoomHoldsAnUnstoredUpdate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before the close")
	service, held := closedIssueRoomService(t, database, artifactID)
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)

	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := commentAnchor(service, artifactID, "c1", "before", alice); err != nil {
		t.Fatalf("the comment's anchor while the issue is open: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	holdOneRoomUpdate(t, held, func() {
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children = append(tree.Children, &pmdoc.Node{
				Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "typed in the room"}},
			})
			return tree
		})
	})
	closeIssueAgo(t, database, "DOC-1", closeMargin+30*time.Second)

	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	var anchored Anchored
	var snapshot VersionResult
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		ctx = WithCommentMarks(ctx)
		if anchored, err = service.VerifyMark(ctx, artifactID, MarkComment, "c1"); err != nil {
			return err
		}
		snapshot, err = service.SnapshotVersion(ctx, artifactID, alice)
		return err
	}); err != nil {
		t.Fatalf("a comment anchored to a mark already in the closed issue's document: %v", err)
	}
	if anchored.Quote != "before" {
		t.Fatalf("the verified mark anchored = %#v, want the quote it marks", anchored)
	}
	if snapshot.Version.Number == 0 {
		t.Fatalf("the anchor pinned version %#v, want the version holding its mark", snapshot.Version)
	}
	if stored := storedDocumentWith(t, database, artifactID); strings.Contains(stored, "typed in the room") {
		t.Fatalf("the stored document = %q, want the version to have stored none of the room's updates on the closed issue", stored)
	}
	if failed.Load() {
		t.Fatal("the anchor's version failed the document's room")
	}
	markdown := versionMarkdown(t, database, artifactID, snapshot.Version.Number)
	if !strings.Contains(markdown, "before the close") || strings.Contains(markdown, "typed in the room") {
		t.Fatalf("the pinned version reads %q, want the stored document the mark is in", markdown)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.VerifyMark(WithCommentMarks(ctx), artifactID, MarkComment, "c1")
		return err
	}); err != nil {
		t.Fatalf("the mark the pinned version names, read again: %v", err)
	}

	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the closed issue's document after its comment: %v", err)
	}
	if !strings.Contains(text, "before the close") {
		t.Fatalf("the closed issue's document reads %q, want the text the comment was anchored in", text)
	}
	if _, err := commentAnchor(service, artifactID, "c2", "close", alice); err != nil {
		t.Fatalf("a second comment's anchor on the closed issue: %v", err)
	}
}

func browserCommentMark(t *testing.T, service *Service, artifactID, markID, text string) func() {
	return func() {
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			paragraph := tree.Children[0]
			paragraph.Children = append(paragraph.Children, &pmdoc.Node{
				Type: "text", Text: text,
				Marks: []pmdoc.Mark{{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(markID), By: pmdoc.Some("user:alice")}}}},
			})
			return tree
		})
	}
}

func verifyAndPin(service *Service, artifactID, markID string, actor model.Actor) (Anchored, VersionResult, error) {
	var anchored Anchored
	var snapshot VersionResult
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		ctx = WithCommentMarks(ctx)
		if anchored, err = service.VerifyMark(ctx, artifactID, MarkComment, markID); err != nil {
			return err
		}
		snapshot, err = service.SnapshotVersion(ctx, artifactID, actor)
		return err
	})
	return anchored, snapshot, err
}

func storedVersions(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var versions int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count the document's versions: %v", err)
	}
	return versions
}

func TestAMarkOnlyAClosedIssuesRoomHoldsIsNoAnchor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before the close")
	service, held := closedIssueRoomService(t, database, artifactID)
	seedServiceText(t, service, artifactID, "before the close")
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "before the close", With: "before the close, edited"},
	}, alice, nil); err != nil {
		t.Fatalf("edit the document while its issue is open: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	versions := storedVersions(t, database, artifactID)

	holdOneRoomUpdate(t, held, browserCommentMark(t, service, artifactID, "b1", "typed"))
	closeIssueAgo(t, database, "DOC-1", closeMargin+30*time.Second)

	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	_, _, err := verifyAndPin(service, artifactID, "b1", alice)
	if !errors.Is(err, ErrAnchorMissing) {
		t.Fatalf("a comment anchored to a mark only the closed issue's room holds = %v, want ErrAnchorMissing", err)
	}
	if wrote := storedVersions(t, database, artifactID) - versions; wrote != 0 {
		t.Fatalf("the refused anchor wrote %d version(s), want none pinned to a tree without its mark", wrote)
	}
	if failed.Load() {
		t.Fatal("the refused anchor failed the document's room")
	}

	if _, err := commentAnchor(service, artifactID, "c1", "before", alice); err != nil {
		t.Fatalf("the comment sent again by quote on the closed issue: %v", err)
	}
	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the closed issue's document after its comment: %v", err)
	}
	if !strings.Contains(text, "before the close") {
		t.Fatalf("the closed issue's document reads %q, want the text the comment was anchored in", text)
	}
	if _, err := commentAnchor(service, artifactID, "c2", "edited", alice); err != nil {
		t.Fatalf("a second comment's anchor on the closed issue: %v", err)
	}
}

func TestAMarkAClosedIssuesRoomTookInsideTheMarginStillAnchors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before the close")
	service, held := closedIssueRoomService(t, database, artifactID)
	seedServiceText(t, service, artifactID, "before the close")
	waitForLandedAppends(t, service, artifactID)

	alice := model.Actor{Kind: "user", ID: "alice"}
	holdOneRoomUpdate(t, held, browserCommentMark(t, service, artifactID, "b1", "typed"))
	writeIssueClosed(t, database, "DOC-1", true)
	held.let()
	waitForLandedAppends(t, service, artifactID)
	if stored := storedDocumentWith(t, database, artifactID); !strings.Contains(stored, "typed") {
		t.Fatalf("the stored document = %q, want the mark the gate admitted inside the margin", stored)
	}

	anchored, snapshot, err := verifyAndPin(service, artifactID, "b1", alice)
	if err != nil {
		t.Fatalf("a comment anchored to a mark the closed issue's store holds: %v", err)
	}
	if anchored.Quote != "typed" {
		t.Fatalf("the verified mark anchored = %#v, want the text it marks", anchored)
	}
	if snapshot.Version.Number == 0 {
		t.Fatalf("the anchor pinned version %#v, want the version holding its mark", snapshot.Version)
	}
	if markdown := versionMarkdown(t, database, artifactID, snapshot.Version.Number); !strings.Contains(markdown, "typed") {
		t.Fatalf("the pinned version reads %q, want the text its mark is on", markdown)
	}
}

func closedIssueRoomService(t *testing.T, database *store.Store, artifactID string) (*Service, *heldStore) {
	t.Helper()
	held := &heldStore{
		VersionedStore: NewPgVersioned(database),
		room:           artifactID,
		entered:        make(chan struct{}),
		release:        make(chan struct{}),
	}
	service := New(Deps{
		Store: database, Persistence: held, Events: events.NewBroker(),
		Identity: identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)},
		Settle:   time.Hour,
	})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	testcleanup.Add(t, held.let)
	return service, held
}

func holdOneRoomUpdate(t *testing.T, held *heldStore, write func()) {
	t.Helper()
	held.armed.Store(true)
	write()
	testwait.Receive(t, "the room's own append of the browser's update to reach the store", held.entered)
}
