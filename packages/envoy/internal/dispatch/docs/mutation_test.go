package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/poolguard"
)

// A write outside Join would reach no transaction to weigh it in and no ledger to record it, so
// every document write refuses to run, whichever entry point it comes through, and writes nothing:
// the document keeps its tree and its updates.
func TestEveryDocumentWriteRefusesAnUnjoinedContext(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox\n\n:::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"},
	}, "brown", nil); err != nil {
		t.Fatalf("mark a suggestion: %v", err)
	}
	before := liveTree(t, service, artifactID)
	countUpdates := func() int {
		var updates int
		if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&updates); err != nil {
			t.Fatalf("count updates: %v", err)
		}
		return updates
	}
	updates := countUpdates()
	alice := model.Actor{Kind: "user", ID: "alice"}
	unjoined := context.Background()
	token, err := service.currentToken(unjoined, artifactID)
	if err != nil {
		t.Fatalf("read the document's token: %v", err)
	}
	insert := []model.EditOp{{Op: "insert", After: "end", Markdown: "more"}}
	for _, write := range []struct {
		name string
		run  func() error
	}{
		{"SeedText", func() error { _, err := service.SeedText(unjoined, artifactID, "seeded", alice); return err }},
		{"SnapshotVersion", func() error { _, err := service.SnapshotVersion(unjoined, artifactID, alice); return err }},
		{"NamedVersion", func() error { _, err := service.NamedVersion(unjoined, artifactID, "named", alice); return err }},
		{"ReplaceText", func() error { _, err := service.ReplaceText(unjoined, artifactID, "replaced", alice, nil); return err }},
		{"ApplyOps", func() error { _, err := service.ApplyOps(unjoined, artifactID, insert, alice, nil); return err }},
		{"ApplyOps with a precondition", func() error {
			_, err := service.ApplyOps(unjoined, artifactID, insert, alice, &model.EditPrecondition{Document: token})
			return err
		}},
		{"MarkQuote", func() error {
			_, err := service.MarkQuote(unjoined, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: alice}, "quick", nil)
			return err
		}},
		{"ProjectMark", func() error {
			return service.ProjectMark(unjoined, artifactID, "c1", MarkRecord{Kind: "comment", By: "user:alice", Text: "note"}, alice)
		}},
		{"AcceptSuggestion", func() error { return service.AcceptSuggestion(unjoined, artifactID, "s1", "red", alice) }},
		{"RejectSuggestion", func() error { return service.RejectSuggestion(unjoined, artifactID, "s1", alice) }},
		{"KeepAskBlockInStep", func() error {
			block, answer := "ask-1", model.AskAnswer{User: "alice", Selected: []string{}, At: time.Now().UTC()}
			return service.KeepAskBlockInStep(unjoined, model.Ask{ID: "ask", State: "answered", Answer: &answer, BlockID: &block, BlockArtifactID: &artifactID}, alice)
		}},
		{"SetAskBlockText", func() error {
			_, err := service.SetAskBlockText(unjoined, artifactID, "ask-1", AskBlockEdit{Question: new("Ship it now?")}, alice)
			return err
		}},
	} {
		if err := write.run(); !errors.Is(err, errUnjoined) {
			t.Errorf("unjoined %s = %v, want errUnjoined", write.name, err)
		}
	}
	if after := liveTree(t, service, artifactID); !after.EqualWithBlockIDs(before) {
		t.Errorf("the document changed under unjoined writes")
	}
	if after := countUpdates(); after != updates {
		t.Errorf("doc_updates rows = %d after the unjoined writes, want the %d before them", after, updates)
	}
}

func TestSeedTextStoresTreeAndReturnsCanonicalMarkdown(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	seedCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	canonical, err := service.SeedText(seedCtx, artifactID, "## Database\nUse SQLite", model.Actor{Kind: "user", ID: "seed"})
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if canonical != "## Database\n\nUse SQLite\n" {
		t.Fatalf("canonical = %q", canonical)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != canonical {
		t.Fatalf("Text = %q (%v)", got, err)
	}
	loaded, err := service.persistence.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatal(err)
	}
	if doc.GetText("content").Len() != 0 {
		t.Fatal("legacy content text must stay empty")
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment(fragmentName))
	if err != nil || len(tree.Children) != 2 || tree.Children[0].Type != "heading" {
		t.Fatalf("tree = %#v (%v)", tree, err)
	}
}

func TestSeedTextRollsBackWithCreatingTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })

	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin seed transaction: %v", err)
	}
	seedCtx, ledger := service.Join(context.Background(), tx)
	if _, err := service.SeedText(seedCtx, artifactID, "# Rolled back", model.Actor{Kind: "user", ID: "seed"}); err != nil {
		t.Fatalf("seed text: %v", err)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatalf("rollback seed transaction: %v", err)
	}
	ledger.Discard()

	var updates int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&updates); err != nil {
		t.Fatalf("count document updates: %v", err)
	}
	if updates != 0 {
		t.Fatalf("rolled-back seed left %d document updates", updates)
	}
}

func TestReplaceTextUpdatesLiveDocumentAndSettlesVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "# First")
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := joinedReplaceText(service, artifactID, "# Replaced", actor); err != nil {
		t.Fatalf("replace text: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "# Replaced\n")
	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	if version.Named || len(version.Authors) != 1 || version.Authors[0] != actor {
		t.Fatalf("settled version = %#v, want unnamed version authored by %v", version, actor)
	}
	var eventType string
	var notify bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select type, notify from events where issue_key = 'DOC-1' order by seq desc limit 1
	`).Scan(&eventType, &notify); err != nil {
		t.Fatalf("read settle event: %v", err)
	}
	if eventType != "artifact.version" || notify {
		t.Fatalf("settle event = %q notify=%t, want non-notifying artifact.version", eventType, notify)
	}
}

// A replacement that names no token is taken unchecked, as every replacement was before #3000,
// since no deployed `dispatch` client can name one on `dispatch artifact` (INFRA-4980); the
// refusal of a missing token comes back once every deployed client sends one. A replacement that
// names a token is still checked, on the tree the write has already read and under its own lock:
// one naming a token the document has moved past is refused and leaves the document as it was,
// and one naming the live token is taken. A replacement of a document whose live tree is outside
// the Proof schema names no token either, since such a tree has none for any caller to name
// (TestRepairingUploadNeedsNoToken in api).
func TestReplaceTextTakesAReplacementNamingNoTokenAndChecksANamedOne(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before\n")
	alice := model.Actor{Kind: "user", ID: "alice"}
	replace := func(markdown string, precondition *model.EditPrecondition) error {
		return joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ReplaceText(ctx, artifactID, markdown, alice, precondition)
			return err
		})
	}

	stale := liveDocumentToken(t, service, artifactID)
	if err := replace("after\n", nil); err != nil {
		t.Fatalf("a replacement naming no token: %v, want it taken", err)
	}
	if text := documentText(t, service, artifactID); text != "after\n" {
		t.Fatalf("the document reads %q after the replacement naming no token, want the replacement", text)
	}
	var failed *ErrPreconditionFailed
	if err := replace("again\n", stale); !errors.As(err, &failed) {
		t.Fatalf("a replacement naming a token the document moved past = %v, want ErrPreconditionFailed", err)
	}
	if text := documentText(t, service, artifactID); text != "after\n" {
		t.Fatalf("the refused replacement left %q, want the text standing before it", text)
	}
	if err := replace("again\n", liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("a replacement naming the live token: %v", err)
	}
	if text := documentText(t, service, artifactID); text != "again\n" {
		t.Fatalf("the document reads %q after the replacement that named its token, want the replacement", text)
	}
}

func TestReplaceTextWithTransactionRollsBackUpdate(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "# First")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin replace transaction: %v", err)
	}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	joined, ledger := service.Join(ctx, tx)
	if _, err := service.ReplaceText(joined, artifactID, "# Rolled back", actor, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("replace text: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback replace transaction: %v", err)
	}
	ledger.Discard()
	// The durable document is what is read once no room holds it.
	if service.srv.GetDoc(artifactID) != nil {
		if err := service.srv.CloseRoom(artifactID, true); err != nil {
			t.Fatalf("close live document: %v", err)
		}
		waitForNoLiveDocument(t, service, artifactID)
	}

	got, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatalf("read durable text: %v", err)
	}
	if got != "# First\n" {
		t.Fatalf("durable text = %q, want %q", got, "# First")
	}
	var updates int
	if err := service.store.Pool.QueryRow(ctx, "select count(*) from doc_updates where artifact_id = $1", artifactID).Scan(&updates); err != nil {
		t.Fatalf("count document updates: %v", err)
	}
	if updates != 1 {
		t.Fatalf("rolled-back replace left %d document updates, want 1", updates)
	}
}
func TestTransactionalApplySchedulesSettlementAfterCommit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 20 * time.Millisecond
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		t.Fatalf("apply transactional edit: %v", err)
	}
	if err := ledger.commit(ctx); err != nil {
		t.Fatalf("commit transactional edit: %v", err)
	}
	service.ScheduleSettlement(artifactID)
	ledger.publish()
	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	if len(version.Authors) != 1 || version.Authors[0].ID != "session-0123456789abcdef" {
		t.Fatalf("settled transactional version authors = %#v", version.Authors)
	}
}

func TestTransactionalApplyRefreshesAnchoredComment(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "target")
	const commentID = "00000000-0000-4000-8000-000000000003"
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment,
		ID:   commentID,
		By:   model.Actor{Kind: "user", ID: "alice"},
	}, "target", nil); err != nil {
		t.Fatalf("mark anchored comment: %v", err)
	}
	anchorJSON, err := json.Marshal(model.Anchor{
		ArtifactID: artifactID,
		MarkID:     commentID,
		Version:    1,
		Quote:      "target",
	})
	if err != nil {
		t.Fatalf("encode comment anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
	`, commentID, anchorJSON); err != nil {
		t.Fatalf("create anchored comment: %v", err)
	}

	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(context.Background(), tx)
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "before ", Before: "target"},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		t.Fatalf("apply transactional edit: %v", err)
	}
	if err := ledger.commit(context.Background()); err != nil {
		t.Fatalf("commit transactional edit: %v", err)
	}
	ledger.publish()

	var stored []byte
	if err := service.store.Pool.QueryRow(context.Background(), `select anchor from comments where id = $1`, commentID).Scan(&stored); err != nil {
		t.Fatalf("load refreshed comment anchor: %v", err)
	}
	var anchor model.Anchor
	if err := json.Unmarshal(stored, &anchor); err != nil {
		t.Fatalf("decode refreshed comment anchor: %v", err)
	}
	if anchor.MarkID != commentID || anchor.Quote != "target" || anchor.Orphaned {
		t.Fatalf("transactional edit anchor = %#v, want live target mark", anchor)
	}
	var versions int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count document versions: %v", err)
	}
	if versions != 1 {
		t.Fatalf("transactional edit wrote %d versions, want no live-client settle", versions)
	}
}
func TestClosedIssueRejectsLiveEditsAndNamedVersions(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, actor, nil)
	if !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("edit closed document error = %v, want ErrIssueClosed", err)
	}
	if _, err := namedVersion(t, service, artifactID, "checkpoint", actor); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("version closed document error = %v, want ErrIssueClosed", err)
	}
	waitForDocumentText(t, service, artifactID, "before\n")
}

// A live write's fork read takes the issue's state from the read beside the document owner's
// lock rather than reading it again (allowWriteInject), and still refuses what an injection into
// the room refuses: a room whose record reads its issue closed (roomClosed). Here a browser opens
// the document once its issue has closed, so the room's load records the issue closed, and the
// issue reopens without this process hearing it: the owner's read finds the issue open while the
// room's record still reads it closed, and the edit is refused for the closed issue. Once the
// room hears the reopen, the same edit is taken.
func TestALiveWriteIsRefusedWhileItsRoomsRecordReadsItsIssueClosedThoughTheOwnersReadFindsItOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room the seed loaded: %v", err)
	}
	writeIssueClosed(t, database, "DOC-1", true)
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
	requireRecordClosed(t, service, artifactID)
	writeIssueClosed(t, database, "DOC-1", false)

	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	edit := []model.EditOp{{Op: "replace", Find: "before", With: "after"}}
	if _, err := joinedApplyOps(service, artifactID, edit, actor, nil); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("edit of a document whose room's record reads its issue closed, the issue open again = %v, want ErrIssueClosed", err)
	}
	service.issueOpenChanged(poolguard.WithTransactionTracking(context.Background()), "DOC-1")
	if _, err := joinedApplyOps(service, artifactID, edit, actor, nil); err != nil {
		t.Fatalf("edit once the room heard the reopen: %v", err)
	}
	waitForDocumentText(t, service, artifactID, "after\n")
}

// A closed issue still takes a comment, so its document still takes the comment's anchor under
// WithCommentMarks - the comment mark, its margin record and the version the anchor is pinned
// to - and nothing else under it: a suggestion's mark and a content edit are refused as they are
// without it, and so is a comment mark made without it.
func TestClosedIssueTakesOnlyCommentMarksUnderWithCommentMarks(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	comment := MarkSpec{Kind: MarkComment, ID: "c1", By: actor}
	if _, err := joinedMarkQuote(service, artifactID, comment, "before", nil); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("comment mark without WithCommentMarks on a closed issue = %v, want ErrIssueClosed", err)
	}

	var anchored Anchored
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		ctx = WithCommentMarks(ctx)
		if anchored, err = service.MarkQuote(ctx, artifactID, comment, "before", nil); err != nil {
			return err
		}
		record := MarkRecord{Kind: "comment", By: ActorRef(actor), CreatedAt: time.Now().UTC().Format(time.RFC3339), Text: "About this."}
		if err := service.ProjectMark(ctx, artifactID, comment.ID, record, actor); err != nil {
			return err
		}
		_, err = service.SnapshotVersion(ctx, artifactID, actor)
		return err
	}); err != nil {
		t.Fatalf("comment anchor under WithCommentMarks on a closed issue: %v", err)
	}
	if anchored.Quote != "before" {
		t.Fatalf("comment mark anchored = %#v, want the quote it marked", anchored)
	}

	for name, write := range map[string]func(ctx context.Context) error{
		"a suggestion mark": func(ctx context.Context) error {
			_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: actor}, "before", nil)
			return err
		},
		"a content edit": func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, actor, nil)
			return err
		},
		"a text replacement": func(ctx context.Context) error {
			precondition, err := replacementPrecondition(ctx, service, artifactID)
			if err != nil {
				return err
			}
			_, err = service.ReplaceText(ctx, artifactID, "after", actor, precondition)
			return err
		},
	} {
		if err := joinedWrite(service, func(ctx context.Context) error {
			return write(WithCommentMarks(ctx))
		}); !errors.Is(err, ErrIssueClosed) {
			t.Fatalf("%s under WithCommentMarks on a closed issue = %v, want ErrIssueClosed", name, err)
		}
	}
	waitForDocumentText(t, service, artifactID, "before\n")
}

func TestNamedVersionIncludesTrackedActorsAndResetsRoom(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	connected := model.Actor{Kind: "user", ID: "alice"}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service.recordActor(t, artifactID, connected)
	namedResult, err := namedVersion(t, service, artifactID, "checkpoint", actor)
	version := namedResult.Version
	if err != nil {
		t.Fatalf("name document version: %v", err)
	}
	if !version.Named || version.Summary == nil || *version.Summary != "checkpoint" {
		t.Fatalf("named version = %#v, want named checkpoint", version)
	}
	if len(version.Authors) != 2 || version.Authors[0] != actor || version.Authors[1] != connected {
		t.Fatalf("named version authors = %#v, want %v and %v", version.Authors, actor, connected)
	}
	if pending := pendingAuthors(t, service, artifactID); len(pending) != 0 {
		t.Fatalf("pending authors after named version = %#v, want empty", pending)
	}
}
func TestSnapshotVersionDoesNotAttributeUnchangedDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "# First")
	snapshotter := model.Actor{Kind: "user", ID: "alice"}
	editor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	snapshotCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	versionResult, err := service.SnapshotVersion(snapshotCtx, artifactID, snapshotter)
	version, wrote := versionResult.Version, versionResult.Wrote
	if err != nil {
		t.Fatalf("snapshot unchanged document: %v", err)
	}
	if wrote || version.Number != 1 {
		t.Fatalf("unchanged snapshot = %#v wrote=%t, want version 1 without a write", version, wrote)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit snapshot transaction: %v", err)
	}

	if _, err := joinedReplaceText(service, artifactID, "after", editor); err != nil {
		t.Fatalf("replace document: %v", err)
	}
	version = waitForDocumentVersion(t, service.store, artifactID, 2)
	if len(version.Authors) != 1 || version.Authors[0] != editor {
		t.Fatalf("settled version authors = %#v, want only %v", version.Authors, editor)
	}
}

// Another build may have written the latest version: during a release two builds serve one
// database, and an older renderer escapes some text differently. While no update since that
// version changed the content, a snapshot writes no version, even though this build renders the
// document differently, as settlement writes none.
func TestSnapshotVersionWritesNoVersionForAnotherRenderersMarkdownOfUnchangedContent(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	snapshot := func() VersionResult {
		t.Helper()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin snapshot transaction: %v", err)
		}
		defer tx.Rollback(ctx)
		snapshotCtx, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		result, err := service.SnapshotVersion(snapshotCtx, artifactID, alice)
		if err != nil {
			t.Fatalf("snapshot the document: %v", err)
		}
		if err := ledger.Commit(ctx); err != nil {
			t.Fatalf("commit the snapshot: %v", err)
		}
		return result
	}
	seedServiceText(t, service, artifactID, "snake_case here")
	latest := snapshot()
	if !latest.Wrote {
		t.Fatal("the snapshot after the seed wrote no version")
	}
	var stored string
	if err := service.store.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifactID, latest.Version.Number).Scan(&stored); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	if stored != "snake_case here\n" {
		t.Fatalf("latest version markdown = %q, want %q", stored, "snake_case here\n")
	}
	// An older renderer escaped every underscore.
	if _, err := service.store.Pool.Exec(ctx, `update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2`, artifactID, latest.Version.Number, `snake\_case here`+"\n"); err != nil {
		t.Fatalf("store an older renderer's markdown: %v", err)
	}

	if again := snapshot(); again.Wrote || again.Version.Number != latest.Version.Number {
		t.Fatalf("snapshot = version %d wrote=%t, want version %d without a write", again.Version.Number, again.Wrote, latest.Version.Number)
	}
}

// A version another renderer version wrote holds its renderer's spelling of the document, and an
// edit typed and undone since it changed the content and changed it back. An anchor's snapshot
// renders the same tree in this build's spelling, which the version holds in another: it writes no
// version, so an approval of that version still reads approved. An edit that stays is still
// versioned.
func TestSnapshotVersionWritesNoVersionForAnotherRendererVersionsSpellingOfTheSameTree(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	alice := model.Actor{Kind: "user", ID: "alice"}
	snapshot := func() VersionResult {
		t.Helper()
		var result VersionResult
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			result, err = service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}); err != nil {
			t.Fatalf("snapshot the document: %v", err)
		}
		return result
	}
	seedServiceText(t, service, artifactID, looseList)
	settleCurrentGeneration(t, service, artifactID)
	approved := respellLatestVersion(t, service.store, artifactID, respelledLooseList, pmdoc.RendererVersion-1)
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	typeAndUndo(t, service, artifactID)

	if again := snapshot(); again.Wrote || again.Version.Number != approved {
		t.Fatalf("snapshot = version %d wrote=%t, want version %d without a write: it holds the same tree in another renderer version's spelling", again.Version.Number, again.Wrote, approved)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); stored != respelledLooseList {
		t.Fatalf("the latest version holds %q, want %q as it was stored", stored, respelledLooseList)
	}
	requireApprovedAt(t, service, artifactID, approved)

	editLiveTree(t, service, artifactID, replaceRun("third", "third, edited"))
	if edited := snapshot(); !edited.Wrote || edited.Version.Number != approved+1 {
		t.Fatalf("snapshot of an edit that stays = version %d wrote=%t, want version %d written", edited.Version.Number, edited.Wrote, approved+1)
	}
}
func TestCommittedSnapshotAndNamedVersionsClearPendingAuthors(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	editor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	snapshotter := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "after", editor); err != nil {
		t.Fatalf("edit before snapshot: %v", err)
	}

	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	snapshotCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	versionResult, err := service.SnapshotVersion(snapshotCtx, artifactID, snapshotter)
	if err != nil {
		t.Fatalf("snapshot version: %v", err)
	}
	if !versionResult.Wrote {
		t.Fatal("snapshot did not write dirty document")
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit snapshot transaction: %v", err)
	}
	if pending := pendingAuthors(t, service, artifactID); len(pending) != 0 {
		t.Fatalf("pending authors after committed snapshot = %v, want none", pending)
	}

	tx, err = service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin named version transaction: %v", err)
	}
	namedCtx, namedLedger := service.Join(context.Background(), tx)
	defer namedLedger.Discard()
	if _, err := service.NamedVersion(namedCtx, artifactID, "checkpoint", snapshotter); err != nil {
		t.Fatalf("named version: %v", err)
	}
	if err := namedLedger.Commit(context.Background()); err != nil {
		t.Fatalf("commit named version transaction: %v", err)
	}
	if pending := pendingAuthors(t, service, artifactID); len(pending) != 0 {
		t.Fatalf("pending authors after committed named version = %v, want none", pending)
	}
}

func TestVersionCaptureDoesNotClearAuthorsFromLaterEdits(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	first := model.Actor{Kind: "user", ID: "alice"}
	second := model.Actor{Kind: "user", ID: "bob"}
	if _, err := joinedReplaceText(service, artifactID, "first", first); err != nil {
		t.Fatalf("first edit: %v", err)
	}
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	snapshotCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	versionResult, err := service.SnapshotVersion(snapshotCtx, artifactID, first)
	version, wrote := versionResult.Version, versionResult.Wrote
	if err != nil || !wrote {
		t.Fatalf("snapshot dirty document = %#v, wrote=%t, err=%v", version, wrote, err)
	}
	// A browser's edit is the one write that lands while the version's transaction holds the
	// document; a server write would wait for it.
	browserReplaceText(t, service, artifactID, "second", second)
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit snapshot transaction: %v", err)
	}
	if !slices.Contains(pendingAuthors(t, service, artifactID), second) {
		t.Fatal("committed snapshot cleared author from later edit")
	}

	tx, err = service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin named transaction: %v", err)
	}
	namedCtx, namedLedger := service.Join(context.Background(), tx)
	defer namedLedger.Discard()
	if _, err := service.NamedVersion(namedCtx, artifactID, "checkpoint", first); err != nil {
		t.Fatalf("name document version: %v", err)
	}
	browserReplaceText(t, service, artifactID, "third", second)
	if err := namedLedger.Commit(context.Background()); err != nil {
		t.Fatalf("commit named transaction: %v", err)
	}
	if !slices.Contains(pendingAuthors(t, service, artifactID), second) {
		t.Fatal("committed named version cleared author from later edit")
	}
}

// An author pending when a transaction's named version takes its authors who edits again in a
// browser before the transaction commits is credited on the named version, which holds the first
// edit, and on the version that holds the second. While the transaction holds the document's
// writer slot the second edit's observer arms no settlement, so the version's commit met the
// author's newer credit under the key it had taken (LEGION-503). The transaction's own write is
// credited on the named version alone.
func TestNamedVersionKeepsTheCreditOfAnEditItsAuthorMakesBeforeItCommits(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	editAsPeer(t, service, artifactID, replaceRun("First.", "First, bob."))
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Second, agent."}}, agent, nil); err != nil {
		t.Fatalf("apply the agent's edit: %v", err)
	}
	named, err := service.NamedVersion(joined, artifactID, "checkpoint", agent)
	if err != nil {
		t.Fatalf("name the version: %v", err)
	}
	if want := []model.Actor{agent, bob}; !reflect.DeepEqual(named.Version.Authors, want) {
		t.Fatalf("named version authors = %#v, want %#v", named.Version.Authors, want)
	}
	editAsPeer(t, service, artifactID, replaceRun("First, bob.", "First, bob again."))
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit edit transaction: %v", err)
	}

	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, bob again.\n\nSecond, agent.\n")
	latest := latestVersionNumber(t, service, artifactID)
	if latest != named.Version.Number+1 {
		t.Fatalf("latest version = %d, want %d, the one holding bob's second edit", latest, named.Version.Number+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{bob}) {
		t.Fatalf("version %d authors = %#v, want bob alone, whose second edit is all it adds", latest, authors)
	}
}

// An edit a browser makes after a transaction's named version has brought its fork up to date
// with the room is not in the version, so the version does not credit its author: the version
// takes its authors before that read. The version the edit's own settlement writes holds the edit
// and credits its author alone; the transaction's own write is credited on the named version
// (LEGION-503).
func TestNamedVersionCreditsNoAuthorOfAnEditMadeAfterItsForkRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Second, agent."}}, agent, nil); err != nil {
		t.Fatalf("apply the agent's edit: %v", err)
	}
	edited := false
	service.afterCaptureFork = func(room string) {
		if room == artifactID && !edited {
			edited = true
			editAsPeer(t, service, artifactID, replaceRun("First.", "First, bob."))
		}
	}
	named, err := service.NamedVersion(joined, artifactID, "checkpoint", agent)
	if err != nil {
		t.Fatalf("name the version: %v", err)
	}
	if !edited {
		t.Fatal("the named version never brought its fork up to date")
	}
	if !reflect.DeepEqual(named.Version.Authors, []model.Actor{agent}) {
		t.Fatalf("named version authors = %#v, want the agent alone: bob's edit is not in it", named.Version.Authors)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit edit transaction: %v", err)
	}

	service.afterCaptureFork = nil
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, "First, bob.\n\nSecond, agent.\n")
	latest := latestVersionNumber(t, service, artifactID)
	if latest != named.Version.Number+1 {
		t.Fatalf("latest version = %d, want %d, the one holding bob's edit", latest, named.Version.Number+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{bob}) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", latest, authors)
	}
}

// A room-backed snapshot bounds the in-flight credits it lists before it reads the room. A browser
// edit between those steps is in that snapshot, and the snapshot stores its update, with its
// credit, before it versions (Ledger.flushThrough), so the edit's append writes its author to the
// pending authors the snapshot then lists: the snapshot credits the author although the credit
// followed the bound, and no later version credits them again.
func TestSnapshotCreditsAnEditMadeBetweenItsCreditBoundAndReadOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	var release func()
	service.afterCaptureAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	snapshot, err := service.SnapshotVersion(joined, artifactID, alice)
	if err != nil {
		t.Fatalf("snapshot document: %v", err)
	}
	if !snapshot.Wrote || release == nil {
		t.Fatalf("snapshot = %#v, release=%t, want a version and the bound-to-read window", snapshot, release != nil)
	}
	if !reflect.DeepEqual(snapshot.Version.Authors, []model.Actor{alice, bob}) {
		t.Fatalf("snapshot authors = %#v, want alice and bob: the snapshot stored Bob's edit with his credit", snapshot.Version.Authors)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit snapshot: %v", err)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("snapshot %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", snapshot.Version.Number, notice.lastEditor, named)
	}

	service.afterCaptureAuthorsTake = nil
	release()
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != snapshot.Version.Number {
		t.Fatalf("latest version = %d, want %d, which already holds Bob's edit", latest, snapshot.Version.Number)
	}
	const both = "First, alice.\n\nSecond, bob.\n"
	carol := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedReplaceText(service, artifactID, both+"\nThird, carol.\n", carol); err != nil {
		t.Fatalf("carol's edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(authors, []model.Actor{carol}) {
		t.Fatalf("version %d authors = %#v, want Carol alone: the snapshot listed Bob", latestVersionNumber(t, service, artifactID), authors)
	}
}

// agentVersionActor is the session whose versions the tests below take.
var agentVersionActor = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

// agentVersionFixture is a settled document "First.\n\nSecond.\n" then edited by alice's committed
// write, which leaves the document's latest person sender alice, with bob's browser connected to
// its room. It answers bob.
func agentVersionFixture(t *testing.T) (*Service, string, model.Actor) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	return service, artifactID, bob
}

// agentSnapshot is agentVersionActor's snapshot of artifactID with no write of its own in its
// transaction (captureLiveTextAndAuthors), committed.
func agentSnapshot(t *testing.T, service *Service, artifactID string) VersionResult {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	snapshot, err := service.SnapshotVersion(joined, artifactID, agentVersionActor)
	if err != nil {
		t.Fatalf("snapshot document: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit snapshot: %v", err)
	}
	return snapshot
}

// agentWriteVersion is agentVersionActor's edit of "First, alice." and its named version of that
// write, in one transaction (captureWrite), committed.
func agentWriteVersion(t *testing.T, service *Service, artifactID string) model.Version {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "First, alice.", With: "First, alice and the agent."}}, agentVersionActor, nil); err != nil {
		t.Fatalf("apply the agent's edit: %v", err)
	}
	named, err := service.NamedVersion(joined, artifactID, "checkpoint", agentVersionActor)
	if err != nil {
		t.Fatalf("name the version: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit edit transaction: %v", err)
	}
	return named.Version
}

// An agent's snapshot with no write of its own reads the room at a read point whose drain credits
// bob's edit, held before its update observer ran (beforeObserveUpdate), above the credit bound
// the snapshot loaded before that read, and the snapshot stores the edit and lists bob. Its edit
// notice names bob as the last editor, as it does when the room stored his edit first, and not
// alice, whose write came before his edit.
func TestASnapshotsNoticeNamesTheEditorOfAnEditItsReadCredits(t *testing.T) {
	t.Parallel()
	service, artifactID, bob := agentVersionFixture(t)
	release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	snapshot := agentSnapshot(t, service, artifactID)
	if !snapshot.Wrote || !slices.Contains(snapshot.Version.Authors, bob) {
		t.Fatalf("snapshot = %#v, want a version listing bob, whose edit it stored", snapshot)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("snapshot %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", snapshot.Version.Number, notice.lastEditor, named)
	}
	release()
}

// An agent's named version of its own write lists bob when the write's fork read credits bob's
// edit, held before its update observer ran (beforeObserveUpdate), above the credit bound the
// write loaded before that read, and the transaction stores the edit ahead of the write. The
// version's edit notice names bob as the last editor: the agent, whose write is newer, is no
// person, and alice's write came before his edit.
func TestAWritesVersionNoticeNamesTheEditorOfAnEditItsForkReadCredits(t *testing.T) {
	t.Parallel()
	service, artifactID, bob := agentVersionFixture(t)
	release := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	version := agentWriteVersion(t, service, artifactID)
	if !slices.Contains(version.Authors, bob) {
		t.Fatalf("named version authors = %#v, want bob among them, whose edit the transaction stored", version.Authors)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("version %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", version.Number, notice.lastEditor, named)
	}
	release()
}

// As above, with bob's edit made once the write has loaded its credit bound and before its fork
// read (afterForkAuthorsTake), its update observer held once it has credited the edit
// (afterCreditUpdate): the credit is numbered above the bound, the fork read holds the edit, and
// the version's edit notice names bob as the last editor.
func TestAWritesVersionNoticeNamesTheEditorOfAnEditMadeBetweenItsCreditBoundAndForkRead(t *testing.T) {
	t.Parallel()
	service, artifactID, bob := agentVersionFixture(t)
	var release func()
	service.afterForkAuthorsTake = func(room string) {
		if room == artifactID && release == nil {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	}
	version := agentWriteVersion(t, service, artifactID)
	service.afterForkAuthorsTake = nil
	if release == nil {
		t.Fatal("the write never reached the window between its credit bound and its fork read")
	}
	if !slices.Contains(version.Authors, bob) {
		t.Fatalf("named version authors = %#v, want bob among them, whose edit the transaction stored", version.Authors)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
		t.Errorf("version %d's edit notice names %+v as its last editor (named %t), want bob, whose edit it stored last", version.Number, notice.lastEditor, named)
	}
	release()
}

// landOnReadDrain arms service to commit edit, a browser's, into artifactID's room at the next read
// point of that room, after the read and before its drain (OnReadPointDrainForTest), and answers
// whether it has.
func landOnReadDrain(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) (landed func() bool) {
	t.Helper()
	var armed atomic.Bool
	armed.Store(true)
	service.OnReadPointDrainForTest(func(room string) {
		if room == artifactID && armed.CompareAndSwap(true, false) {
			editAsPeer(t, service, artifactID, edit)
		}
	})
	testcleanup.Add(t, func() { service.OnReadPointDrainForTest(nil) })
	return func() bool { return !armed.Load() }
}

// requireNoneOfBob requires the latest version to read want, without bob's edit, which landed past
// the read that version holds, and to name bob neither among its authors, nor on its
// artifact.version event, nor on its edit notice.
func requireNoneOfBob(t *testing.T, service *Service, artifactID string, bob model.Actor, want string) {
	t.Helper()
	requireLatestVersionMarkdown(t, service, artifactID, want)
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Errorf("the version lists %+v, want no bob: his edit is not in it", authors)
	}
	if actor := latestVersionEventActor(t, service.store, artifactID); actor == bob {
		t.Errorf("the version names bob on its artifact.version event, whose edit is not in it")
	}
	if notice, named := readEditNotice(t, service, artifactID); named && (notice.lastEditor == bob || slices.Contains(notice.editors, bob.ID)) {
		t.Errorf("the edit notice names %v with %+v last, want no bob: his edit is not in the version", notice.editors, notice.lastEditor)
	}
}

// An edit a browser commits after a write's fork read, before that read's drain delivers what the
// room committed (OnReadPointDrainForTest), is past the read's commit position: the write's named
// version holds none of it and names its author neither among its authors, nor as its editor, nor
// on its edit notice, although the edit's update observer credits it before the version takes the
// authors it lists.
func TestAnEditCommittedAfterAWritesForkReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, bob := agentVersionFixture(t)
	landed := landOnReadDrain(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	agentWriteVersion(t, service, artifactID)
	if !landed() {
		t.Fatal("the write's fork read never reached its drain")
	}
	requireNoneOfBob(t, service, artifactID, bob, "First, alice and the agent.\n\nSecond.\n")
}

// As above, for an agent's snapshot with no write of its own: an edit a browser commits after the
// snapshot's read and before that read's drain is in none of the snapshot.
func TestAnEditCommittedAfterASnapshotsReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, bob := agentVersionFixture(t)
	landed := landOnReadDrain(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	snapshot := agentSnapshot(t, service, artifactID)
	if !landed() || !snapshot.Wrote {
		t.Fatalf("the snapshot's read reached its drain = %t, snapshot = %#v, want both", landed(), snapshot)
	}
	requireNoneOfBob(t, service, artifactID, bob, "First, alice.\n\nSecond.\n")
}

// retypeRunAsPeer is the update a browser synced from room sends when it deletes the text run
// reading text and types the same text in its place: room renders no change, while a state that
// changed the run before the update holds the retyped text beside that change.
func retypeRunAsPeer(t *testing.T, room *crdt.Doc, text string) []byte {
	t.Helper()
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the peer from the room: %v", err)
	}
	synced := peer.StateVector()
	var run *crdt.YXmlText
	var find func(children []crdt.XMLNode)
	find = func(children []crdt.XMLNode) {
		for _, child := range children {
			switch node := child.(type) {
			case *crdt.YXmlText:
				if run == nil && node.ToString() == text {
					run = node
				}
			case *crdt.YXmlElement:
				find(node.Children())
			}
		}
	}
	find(peer.GetXmlFragment(fragmentName).Children())
	if run == nil {
		t.Fatalf("the peer's document holds no text run reading %q", text)
	}
	peer.Transact(func(txn *crdt.Transaction) {
		run.Delete(txn, 0, run.Len())
		run.Insert(txn, 0, text, nil)
	})
	return crdt.EncodeStateAsUpdateV1(peer, synced)
}

// retypedUnderAnAgentWrite is a document whose pending row names alice, whose committed write
// came last before the agent's: the agent replaces "Second." with "Second, agent." while bob,
// alone connected, deletes the run "Second." and types it again after the write's fork read
// (afterForkRead). The room renders bob's update as no change, so it records the peers connected
// for the write's shadow (unchangedCredit); stored after the write, the update leaves bob's text
// beside the agent's, which the shadow measures as a change, so whoever stores it stores it with
// bob's credit (storedClasses). The room's own append of it is held (gatedAppends), so it is still
// unstored once the write has published and finished. It answers bob.
func retypedUnderAnAgentWrite(t *testing.T) (*Service, string, model.Actor) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, gated := newGatedServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	room := service.srv.GetDoc(artifactID)
	retyped := retypeRunAsPeer(t, room, "Second.")
	gated.hold()
	service.afterForkRead = onFirst(artifactID, func() {
		if err := crdt.ApplyUpdateV1(room, retyped, "peer"); err != nil {
			t.Errorf("apply bob's update to the room: %v", err)
		}
	})
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Second, agent."}}, agentVersionActor, nil); err != nil {
		t.Fatalf("the agent's edit: %v", err)
	}
	service.afterForkRead = nil
	return service, artifactID, bob
}

// A version that stores a browser's update itself, which the room measured as no change and a live
// write's shadow as a change, names the update's editor as the room's own append of it would: that
// append writes the credit the room recorded for the shadow (documentUpdateClass.roomCredit), whose
// edit source becomes the document's latest editor and latest person sender. Over
// retypedUnderAnAgentWrite, an agent's snapshot with no write of its own names bob as its edit
// notice's last editor, and a settlement names bob on its version and its notice.
func TestAVersionOfAnUpdateTheShadowMeasuresAsAChangeNamesItsEditor(t *testing.T) {
	t.Parallel()
	t.Run("a snapshot with no write of its own", func(t *testing.T) {
		t.Parallel()
		service, artifactID, bob := retypedUnderAnAgentWrite(t)
		snapshot := agentSnapshot(t, service, artifactID)
		if !snapshot.Wrote || !slices.Contains(snapshot.Version.Authors, bob) {
			t.Fatalf("snapshot = %#v, want a version listing bob: it stored his update as a change", snapshot)
		}
		if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
			t.Errorf("snapshot %d's edit notice names %+v as its last editor (named %t), want bob, whose update it stored last", snapshot.Version.Number, notice.lastEditor, named)
		}
	})
	t.Run("a settlement", func(t *testing.T) {
		t.Parallel()
		service, artifactID, bob := retypedUnderAnAgentWrite(t)
		before := latestVersionNumber(t, service, artifactID)
		settleNow(service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest != before+1 || !slices.Contains(latestVersionAuthors(t, service, artifactID), bob) {
			t.Fatalf("latest version = %d listing %+v, want the settlement's version %d listing bob: it stored his update as a change", latest, latestVersionAuthors(t, service, artifactID), before+1)
		}
		if actor := latestVersionEventActor(t, service.store, artifactID); actor != bob {
			t.Errorf("the settlement's version names %+v, want bob, whose update it stored last", actor)
		}
		if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob {
			t.Errorf("the settlement's edit notice names %+v as its last editor (named %t), want bob, whose update it stored last", notice.lastEditor, named)
		}
	})
}

// typedUnderAnAgentRemoval is a document whose pending row names alice, whose committed write came
// last before the agent's: the agent removes the paragraph "Second." while bob, alone connected,
// types into it after the write's fork read (afterForkRead). The room renders bob's update as a
// change, and its update observer credits him at once (an F credit), before any later version
// loads its credit bound; stored after the write, his typing lands inside the removed paragraph,
// which the shadow measures as no change, so whoever stores the update stores it with no credit
// (storedClasses). The room's own append of it is held (gatedAppends), so it is still unstored once
// the write has published and finished. It answers bob.
func typedUnderAnAgentRemoval(t *testing.T) (*Service, string, model.Actor) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, gated := newGatedServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)
	room := service.srv.GetDoc(artifactID)
	_, typed := peerEdit(t, room, replaceRun("Second.", "Second, bob."))
	gated.hold()
	service.afterForkRead = onFirst(artifactID, func() {
		if err := crdt.ApplyUpdateV1(room, typed, "peer"); err != nil {
			t.Errorf("apply bob's update to the room: %v", err)
		}
	})
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n", agentVersionActor); err != nil {
		t.Fatalf("the agent's edit: %v", err)
	}
	service.afterForkRead = nil
	return service, artifactID, bob
}

// A version that stores a browser's update itself, which the room measured as a change and a live
// write's shadow measures as no change, takes no credit for it, even the one its update observer
// gave within the version's credit bound: it takes the credit it stores the update with, none, as
// the room's own append of the update would, which writes no author and leaves the row's editor
// as it was, while the update's in-flight credit lands with it (storedClasses, markStored). Over
// typedUnderAnAgentRemoval, the version lists the agent and alice, the authors the committed
// writes left pending, and its edit notice names alice, the document's latest person sender, as
// its last editor; a settlement's artifact.version event names the agent, the editor the row
// names, whose write came last (a snapshot writes no artifact.version event). None of them names
// bob, whose typing the agent's write removed.
func TestAVersionTakesNoCreditWithinItsBoundForAnUpdateItStoresAsNoChange(t *testing.T) {
	t.Parallel()
	t.Run("a snapshot with no write of its own", func(t *testing.T) {
		t.Parallel()
		service, artifactID, _ := typedUnderAnAgentRemoval(t)
		if snapshot := agentSnapshot(t, service, artifactID); !snapshot.Wrote {
			t.Fatalf("snapshot = %#v, want a version", snapshot)
		}
		requireAVersionOfAnUpdateStoredAsNoChange(t, service, artifactID)
	})
	t.Run("a settlement", func(t *testing.T) {
		t.Parallel()
		service, artifactID, _ := typedUnderAnAgentRemoval(t)
		before := latestVersionNumber(t, service, artifactID)
		settleNow(service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
			t.Fatalf("latest version = %d, want the settlement's version %d", latest, before+1)
		}
		requireAVersionOfAnUpdateStoredAsNoChange(t, service, artifactID)
		if actor := latestVersionEventActor(t, service.store, artifactID); actor != agentVersionActor {
			t.Errorf("the settlement's version names %+v on its artifact.version event, want the agent: bob's stored update changes nothing", actor)
		}
	})
}

// requireAVersionOfAnUpdateStoredAsNoChange requires the latest version, over
// typedUnderAnAgentRemoval, to hold the agent's removal with bob's update stored last as no
// change, to list the agent and alice, and to name alice as its edit notice's last editor.
func requireAVersionOfAnUpdateStoredAsNoChange(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	requireLatestVersionMarkdown(t, service, artifactID, "First, alice.\n")
	if changes := storedContentChanges(t, service.store, artifactID); changes[len(changes)-1] {
		t.Fatalf("bob's update is stored as a content change (stored classes %v): this test is for an update the shadow measures as no change", changes)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if authors, want := latestVersionAuthors(t, service, artifactID), []model.Actor{agentVersionActor, alice}; !slices.Equal(authors, want) {
		t.Errorf("the version lists %+v, want %+v: bob's stored update changes nothing", authors, want)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != alice {
		t.Errorf("the edit notice names %+v as its last editor (named %t), want alice: bob's stored update changes nothing", notice.lastEditor, named)
	}
}

// A browser's update the room commits while a version's capture has let go of the room's state
// lock to measure the updates its transaction stores itself (whileCaptureMeasures) is past the
// version's read, as an edit committed after the read and before the capture is
// (TestAnEditCommittedAfterASettlementsReadIsInNoneOfItsVersion). The read's commit position and
// credit sequence were fixed before the read (creditBound), and the capture took the updates its
// transaction stores before it let the lock go, so the new update is none of them, its credit,
// observed after the bound, is not taken (takenCreditsLocked), and the transaction does not store
// it (Ledger.flushThrough stores through the read's position). Over retypedUnderAnAgentWrite,
// carol's update, committed in that window of the settlement's first capture, is in none of the
// version: it lists the agent, alice and bob - the authors the committed writes left pending and
// the credit bob's stored update is stored with - and names bob, whose update it stores last, on
// its artifact.version event and as its edit notice's last editor; its text lacks carol's. Her
// update's observer is held once it has credited her (afterCreditUpdate), so it arms no
// settlement, which would leave the running one no version to write.
func TestAnUpdateCommittedWhileACaptureMeasuresIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, bob := retypedUnderAnAgentWrite(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	carol := model.Actor{Kind: "user", ID: "carol"}
	var landing atomic.Bool
	landing.Store(true)
	var release func()
	service.whileCaptureMeasures = func(room string) {
		if room != artifactID || !landing.CompareAndSwap(true, false) {
			return
		}
		service.addConnection(artifactID, 2, carol)
		service.removeConnection(artifactID, 1)
		release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("First, alice.", "First, alice and carol."))
	}
	before := latestVersionNumber(t, service, artifactID)
	settleNow(service, artifactID)
	if release == nil {
		t.Fatal("the settlement's capture never let go of the room's state lock to measure the update it stores")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", latest, before+1)
	}
	if _, markdown, _ := latestDocumentVersion(t, service.store, artifactID); strings.Contains(markdown, "carol") {
		t.Fatalf("the settlement's version reads %q, want it without carol's update, committed after its read", markdown)
	}
	if authors, want := latestVersionAuthors(t, service, artifactID), []model.Actor{agentVersionActor, alice, bob}; !slices.Equal(authors, want) {
		t.Errorf("the version lists %+v, want %+v: carol's update is past its read", authors, want)
	}
	if actor := latestVersionEventActor(t, service.store, artifactID); actor != bob {
		t.Errorf("the version names %+v on its artifact.version event, want bob, whose update it stored last", actor)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != bob || slices.Contains(notice.editors, carol.ID) {
		t.Errorf("the edit notice names %v with %+v last (named %t), want bob last and no carol: her update is past the version's read", notice.editors, notice.lastEditor, named)
	}
	release()
}

func TestColdSnapshotCapturesFirstEditAfterWarm(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	seedServiceText(t, service, artifactID, "before")
	if err := service.srv.Apply(context.Background(), artifactID, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {}); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		t.Fatalf("warm cold document: %v", err)
	}
	editor := model.Actor{Kind: "user", ID: "alice"}
	snapshotter := model.Actor{Kind: "user", ID: "bob"}
	editDone := make(chan error, 1)
	go func() {
		editDone <- func() error {
			_, err := joinedReplaceText(service, artifactID, "after", editor)
			return err
		}()
	}()
	if err := <-editDone; err != nil {
		t.Fatalf("first edit: %v", err)
	}
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	snapshotCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	versionResult, err := service.SnapshotVersion(snapshotCtx, artifactID, snapshotter)
	version, wrote := versionResult.Version, versionResult.Wrote
	if err != nil || !wrote {
		t.Fatalf("cold snapshot = %#v, wrote=%t, err=%v; want a version after first edit", version, wrote, err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit snapshot transaction: %v", err)
	}
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, version.Number).Scan(&markdown); err != nil {
		t.Fatalf("read snapshot markdown: %v", err)
	}
	if markdown != "after\n" {
		t.Fatalf("snapshot markdown = %q, want post-edit text", markdown)
	}
	if len(version.Authors) != 2 || version.Authors[0] != editor || version.Authors[1] != snapshotter {
		t.Fatalf("snapshot authors = %#v, want editor and snapshotter", version.Authors)
	}
}

func TestReplaceTextAcceptsUnchangedEmptyDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "")
	if _, err := joinedReplaceText(service, artifactID, "", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replace unchanged empty document: %v", err)
	}
}

// A joined write whose transaction changes nothing writes nothing, and ygo hands the fork's
// observers no update for that transaction: it appends no update, writes no version, leaves
// the document's owed settlement marked when it was and naming whom it named, and keeps the
// transaction's fork for the transaction's next write. That holds for an ask-state write naming
// the state the block already holds and for any rewrite whose edit changes nothing. The write
// that first resolved the block changed the document, and appended its update and marked the
// settlement owed. The ask-state writes are made while another build serves (serveTwoBuilds):
// on a fleet of one build an issue's close writes no ask's state into a document at all.
func TestAJoinedWriteWhoseTransactionChangesNothingAppendsNoUpdateAndKeepsItsSettlementMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	serveTwoBuilds(t, service.store)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, artifactID)
	closer := model.Actor{Kind: "user", ID: "carol"}
	withdrawn := []model.Ask{withdrawnAsk(blockAskOn(t, service, artifactID, "region"), closer)}

	settled := liveWritesOf(t, service, artifactID)
	writeIssueAskStates(t, service, withdrawn, closer, false)
	resolved := liveWritesOf(t, service, artifactID)
	if resolved.updates != settled.updates+1 || resolved.markedAt == "none" {
		t.Fatalf("the write resolving the block left %+v after %+v, want one more update and an owed settlement", resolved, settled)
	}

	for _, unchanged := range []struct {
		name    string
		write   func(ctx context.Context) error
		answers error
	}{
		{name: "an ask-state write naming the state the block holds", write: func(ctx context.Context) error {
			_, err := service.WriteIssueAskStates(ctx, "DOC-1", withdrawn, closer, true)
			return err
		}},
		{name: "a rewrite whose edit changes nothing", answers: ygws.ErrNoChanges, write: func(ctx context.Context) error {
			return service.applyLive(ctx, artifactID, closer, func(doc *crdt.Doc, _ pmdoc.ValidDocument, _ func(func(*crdt.Transaction))) error {
				_, err := rewriteLive(doc, nil, func(*pmdoc.Node) bool { return false })
				return err
			})
		}},
	} {
		t.Run(unchanged.name, func(t *testing.T) {
			before := liveWritesOf(t, service, artifactID)
			var answered error
			if err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				// The issue route holds the issue's owner lock before it writes any document.
				if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
					return fmt.Errorf("lock the issue: %w", err)
				}
				if answered = unchanged.write(ctx); answered != nil && !errors.Is(answered, ygws.ErrNoChanges) {
					return answered
				}
				if write := joinedLiveWrite(ctx, artifactID); write == nil || write.fork == nil {
					return errors.New("the write let the transaction's fork go")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if after := liveWritesOf(t, service, artifactID); after != before {
				t.Fatalf("the write left %+v, want %+v as before it", after, before)
			}
			if !errors.Is(answered, unchanged.answers) {
				t.Fatalf("the write answered %v, want %v", answered, unchanged.answers)
			}
		})
	}
}

// liveWrites is what a document's live writes have left in the store: its updates, its versions,
// and its owed settlement's mark and latest edit source, "none" when it owes none.
type liveWrites struct {
	updates, versions   int
	markedAt, lastActor string
}

func liveWritesOf(t *testing.T, service *Service, artifactID string) liveWrites {
	t.Helper()
	var writes liveWrites
	if err := service.store.Pool.QueryRow(context.Background(), `
		select
			(select count(*) from doc_updates where artifact_id = $1),
			(select count(*) from artifact_versions where artifact_id = $1),
			coalesce((select marked_at::text from doc_settlements_pending where artifact_id = $1), 'none'),
			coalesce((select coalesce(last_actor::text, 'null') from doc_settlements_pending where artifact_id = $1), 'none')
	`, artifactID).Scan(&writes.updates, &writes.versions, &writes.markedAt, &writes.lastActor); err != nil {
		t.Fatalf("read the document's live writes: %v", err)
	}
	return writes
}

func TestRefreshAnchorsClosesRowsBeforeUpdating(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before after")
	const askID = "00000000-0000-4000-8000-000000000004"
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkAsk,
		ID:   askID,
		By:   model.Actor{Kind: "user", ID: "alice"},
	}, "after", nil); err != nil {
		t.Fatalf("mark ask: %v", err)
	}
	askAnchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: askID, Version: 1, Quote: "after"})
	if err != nil {
		t.Fatalf("encode ask anchor: %v", err)
	}
	commentAnchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: "missing", Version: 1, Quote: "before"})
	if err != nil {
		t.Fatalf("encode comment anchor: %v", err)
	}
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin anchor transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(context.Background(), `
		insert into asks (id, issue_key, author, question, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Marked ask', $2)
	`, askID, askAnchor); err != nil {
		t.Fatalf("create anchored ask: %v", err)
	}
	if _, err := service.events.Append(context.Background(), tx, model.Event{
		IssueKey: new("DOC-1"),
		Type:     "ask.opened",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload:  model.NewAskEventPayload(model.Ask{ID: askID}, model.ReferenceChanges{}, ""),
	}); err != nil {
		t.Fatalf("record opened ask event: %v", err)
	}
	if _, err := tx.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Missing mark comment', $2)
	`, "00000000-0000-4000-8000-000000000005", commentAnchor); err != nil {
		t.Fatalf("create anchored comment: %v", err)
	}
	if err := service.refreshAnchors(context.Background(), tx, artifactID, liveTree(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("refresh anchors after closing rows: %v", err)
	}

	var encoded []byte
	if err := tx.QueryRow(context.Background(), `select anchor from asks where id = $1`, askID).Scan(&encoded); err != nil {
		t.Fatalf("read refreshed ask: %v", err)
	}
	var marked model.Anchor
	if err := json.Unmarshal(encoded, &marked); err != nil {
		t.Fatalf("decode refreshed ask: %v", err)
	}
	if marked.Quote != "after" || marked.Orphaned {
		t.Fatalf("refreshed ask = %#v, want marked after", marked)
	}
	if err := tx.QueryRow(context.Background(), `select anchor from comments where body = 'Missing mark comment'`).Scan(&encoded); err != nil {
		t.Fatalf("read orphaned comment: %v", err)
	}
	var orphaned model.Anchor
	if err := json.Unmarshal(encoded, &orphaned); err != nil {
		t.Fatalf("decode orphaned comment: %v", err)
	}
	if !orphaned.Orphaned {
		t.Fatalf("refreshed comment = %#v, want orphaned", orphaned)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit refreshed anchors: %v", err)
	}
}
func TestNamedVersionIndexesDocumentReferences(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	if _, err := joinedReplaceText(service, artifactID, "See dispatch://DOC-1/artifact/spec.", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replace document text: %v", err)
	}
	if _, err := namedVersion(t, service, artifactID, "reference", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write named version: %v", err)
	}
	var references int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'artifact' and to_id = 'DOC-1/spec'
	`, artifactID).Scan(&references); err != nil {
		t.Fatalf("count document references: %v", err)
	}
	if references != 1 {
		t.Fatalf("document references = %d, want 1", references)
	}
}

func TestNamedVersionIndexesServerURLDocumentReferences(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	if _, err := joinedReplaceText(service, artifactID, "See https://dispatch.example/issues/DOC-1/spec.", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replace document text: %v", err)
	}
	if _, err := namedVersion(t, service, artifactID, "reference", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write named version: %v", err)
	}
	var references int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'artifact' and to_id = 'DOC-1/spec'
	`, artifactID).Scan(&references); err != nil {
		t.Fatalf("count browser-url document references: %v", err)
	}
	if references != 1 {
		t.Fatalf("browser-url document references = %d, want 1", references)
	}
}

// A live document edit is a reference write like any other: the settle event names the counted
// nodes its new markdown cites, so a reader holding those nodes' batched backlink counts — an
// Inbox row's ask — refreshes without reading the graph.
func TestSettledVersionNamesChangedReferenceTargets(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	askID := uuid.NewString()
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into asks (id, issue_key, author, question)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Cited by a document')
	`, askID); err != nil {
		t.Fatalf("create cited ask: %v", err)
	}
	seedServiceText(t, service, artifactID, "# First")
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service,
		artifactID, "# First\n\nWaiting on dispatch://DOC-1/ask/"+askID+".", actor); err != nil {
		t.Fatalf("replace text: %v", err)
	}
	waitForDocumentVersion(t, service.store, artifactID, 2)

	var payload []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select payload from events where issue_key = 'DOC-1' and type = 'artifact.version'
		order by seq desc limit 1
	`).Scan(&payload); err != nil {
		t.Fatalf("read settle event payload: %v", err)
	}
	var named struct {
		ReferencesChanged []model.ChangedReference `json:"references_changed"`
	}
	if err := json.Unmarshal(payload, &named); err != nil {
		t.Fatalf("decode settle event payload: %v", err)
	}
	issueKey := "DOC-1"
	want := []model.ChangedReference{{Kind: "ask", ID: askID, IssueKey: &issueKey}, {Kind: "issue", ID: issueKey}}
	if !reflect.DeepEqual(named.ReferencesChanged, want) {
		t.Fatalf("settle event references_changed = %#v, want %#v", named.ReferencesChanged, want)
	}
}

// SnapshotVersion and NamedVersion are the two version writers the API's document handlers call,
// and each reports what its markdown moved in the reference graph: the caller names those targets
// on the artifact event it appends, so a batched backlink count refreshes without a reload. Each
// edit also arms the room's settlement, which writes the same version itself once its delay
// passes, and then the writer under test reports no change: SnapshotVersion writes nothing, and
// NamedVersion writes a copy whose references settlement already indexed. So settlement waits an
// hour here, as in every test of a version writer's own write.
func TestVersionWritersReportChangedReferenceTargets(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# First\n\nPending.")
	actor := model.Actor{Kind: "user", ID: "alice"}
	issueKey := "DOC-1"
	askIDs := make([]string, 0, 2)
	for _, question := range []string{"Snapshot cites this?", "Named version cites this?"} {
		id := uuid.NewString()
		if _, err := service.store.Pool.Exec(context.Background(), `
			insert into asks (id, issue_key, author, question)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', $2)
		`, id, question); err != nil {
			t.Fatalf("create cited ask: %v", err)
		}
		askIDs = append(askIDs, id)
	}

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "Pending.", With: "Waiting on dispatch://DOC-1/ask/" + askIDs[0] + "."},
	}, actor, nil); err != nil {
		t.Fatalf("apply the citing edit: %v", err)
	}
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	snapshotCtx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	snapshot, err := service.SnapshotVersion(snapshotCtx, artifactID, actor)
	if err != nil {
		t.Fatalf("snapshot version: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit snapshot: %v", err)
	}
	want := []model.ChangedReference{{Kind: "ask", ID: askIDs[0], IssueKey: &issueKey}, {Kind: "issue", ID: issueKey}}
	if !snapshot.Wrote || !reflect.DeepEqual(snapshot.Changes.Targets, want) {
		t.Fatalf("snapshot changes = %#v (wrote=%t), want %#v", snapshot.Changes.Targets, snapshot.Wrote, want)
	}

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "Waiting on", With: "Also dispatch://DOC-1/ask/" + askIDs[1] + ", waiting on"},
	}, actor, nil); err != nil {
		t.Fatalf("apply the second citing edit: %v", err)
	}
	named, err := namedVersion(t, service, artifactID, "checkpoint", actor)
	if err != nil {
		t.Fatalf("name version: %v", err)
	}
	// The new mention lands in the paragraph that holds the first one, so the first ask's edge is
	// kept but the block its referenced-by panel shows moved: it is named too, after the new one.
	want = []model.ChangedReference{
		{Kind: "ask", ID: askIDs[1], IssueKey: &issueKey},
		{Kind: "ask", ID: askIDs[0], IssueKey: &issueKey},
		{Kind: "issue", ID: issueKey},
	}
	if !reflect.DeepEqual(named.Changes.Targets, want) {
		t.Fatalf("named version changes = %#v, want %#v", named.Changes.Targets, want)
	}
}
