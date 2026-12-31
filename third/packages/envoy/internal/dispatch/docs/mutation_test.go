package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/poolguard"
)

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
		{"AcceptSuggestion", func() error { return service.AcceptSuggestion(unjoined, artifactID, "", "s1", "red", alice) }},
		{"RejectSuggestion", func() error { return service.RejectSuggestion(unjoined, artifactID, "", "s1", alice) }},
		{"KeepAskBlockInStep", func() error {
			block, answer := "ask-1", model.AskAnswer{User: "alice", Selected: []string{}, At: time.Now().UTC()}
			return service.KeepAskBlockInStep(unjoined, asks.Ask{ID: "ask", State: "answered", Answer: &answer, BlockID: &block, BlockArtifactID: &artifactID}, alice)
		}},
		{"SetAskBlockText", func() error {
			_, err := service.SetAskBlockText(unjoined, artifactID, "ask-1", AskBlockEdit{Question: new("Ship it now?")}, alice, nil)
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
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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
	if canonical.Markdown != "## Database\n\nUse SQLite\n" {
		t.Fatalf("canonical.Markdown = %q", canonical.Markdown)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != canonical.Markdown {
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
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})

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
	service, artifactID, fake := newFakeSettleService(t)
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
	if err := ledger.writes.Commit(ctx); err != nil {
		t.Fatalf("commit transactional edit: %v", err)
	}
	service.ScheduleSettlement(artifactID)
	ledger.publish()
	fake.AwaitArmedAt(t, "the settlement scheduled after the commit", fake.Now().Add(service.settle))
	fake.Advance(service.settle)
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
	if err := ledger.writes.Commit(context.Background()); err != nil {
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
		record := MarkRecord{Kind: "comment", By: MarkAuthorOf(actor), CreatedAt: time.Now().UTC().Format(time.RFC3339), Text: "About this."}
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
	if _, err := service.store.Pool.Exec(ctx, `update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2`, artifactID, latest.Version.Number, `snake\_case here`+"\n"); err != nil {
		t.Fatalf("store an older renderer's markdown: %v", err)
	}

	if again := snapshot(); again.Wrote || again.Version.Number != latest.Version.Number {
		t.Fatalf("snapshot = version %d wrote=%t, want version %d without a write", again.Version.Number, again.Wrote, latest.Version.Number)
	}
}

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

func TestSnapshotCreditsAnEditMadeBetweenItsCreditBoundAndReadOnce(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")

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

func TestColdSnapshotCapturesFirstEditAfterWarm(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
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

func TestAJoinedWriteWhoseTransactionChangesNothingAppendsNoUpdateAndKeepsItsSettlementMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context\n\n"+regionBlock)
	settleCurrentGeneration(t, service, artifactID)
	closer := model.Actor{Kind: "user", ID: "carol"}
	withdrawn := []asks.Ask{withdrawnAsk(blockAskOn(t, service, artifactID, "region"), closer)}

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
			return service.WriteIssueAskStates(ctx, "DOC-1", withdrawn, closer, true)
		}},
		{name: "a rewrite whose edit changes nothing", answers: ygws.ErrNoChanges, write: func(ctx context.Context) error {
			return service.applyLive(ctx, artifactID, closer, func(txn *crdt.Transaction, _ pmdoc.ValidDocument) error {
				return rewriteInTransaction(txn, func(*pmdoc.Node) bool { return false })
			})
		}},
	} {
		t.Run(unchanged.name, func(t *testing.T) {
			before := liveWritesOf(t, service, artifactID)
			var answered error
			if err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if err := store.LockOwner(ctx, tx, store.IssueOwner("DOC-1")); err != nil {
					return fmt.Errorf("lock the issue: %w", err)
				}
				if answered = unchanged.write(ctx); answered != nil && !errors.Is(answered, ygws.ErrNoChanges) {
					return answered
				}
				if write := joinedLiveWrite(ctx, artifactID); write == nil || !write.opened || write.finished || write.released {
					return errors.New("the write let the transaction's read point go")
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
	joined, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if err := service.refreshAnchors(joined, tx, artifactID, liveTree(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}, ""); err != nil {
		t.Fatalf("refresh anchors after closing rows: %v", err)
	}
	if err := ledger.writes.Send(joined); err != nil {
		t.Fatalf("send the refresh's writes: %v", err)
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
	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	_, markdown, _ := latestDocumentVersion(t, service.store, artifactID)
	size := len(markdown)
	version.Size = &size

	var payload []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select payload from events where issue_key = 'DOC-1' and type = 'artifact.version'
		order by seq desc limit 1
	`).Scan(&payload); err != nil {
		t.Fatalf("read settle event payload: %v", err)
	}
	requireStoredPayload(t, payload, map[string]any{
		"artifact_id": artifactID,
		"name":        "document.md",
		"version":     version,
		"references_changed": []map[string]any{
			{"kind": "ask", "id": askID, "issue_key": "DOC-1"},
			{"kind": "issue", "id": "DOC-1"},
		},
	})
}

func requireStoredPayload(t *testing.T, stored []byte, want map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encode the wanted payload: %v", err)
	}
	var got, wanted any
	if err := json.Unmarshal(stored, &got); err != nil {
		t.Fatalf("decode the stored payload %s: %v", stored, err)
	}
	if err := json.Unmarshal(encoded, &wanted); err != nil {
		t.Fatalf("decode the wanted payload %s: %v", encoded, err)
	}
	if !reflect.DeepEqual(got, wanted) {
		t.Fatalf("the stored payload = %s, want %s", stored, encoded)
	}
}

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
	want = []model.ChangedReference{
		{Kind: "ask", ID: askIDs[1], IssueKey: &issueKey},
		{Kind: "ask", ID: askIDs[0], IssueKey: &issueKey},
		{Kind: "issue", ID: issueKey},
	}
	if !reflect.DeepEqual(named.Changes.Targets, want) {
		t.Fatalf("named version changes = %#v, want %#v", named.Changes.Targets, want)
	}
}

func TestVersionOfBuildsTheVersionTheAccessorsMetadataDescribes(t *testing.T) {
	t.Parallel()
	summary, mime, sha, size := "checkpoint", "text/markdown", "ab12", 7
	createdAt := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	version, err := VersionOf(versions.Metadata{
		Number: 3, Named: true, Summary: &summary, Authors: json.RawMessage(`[{"id": "alice", "kind": "user"}]`),
		CreatedAt: createdAt, MIME: &mime, SHA256: &sha, Size: &size,
	})
	want := model.Version{
		Number: 3, Named: true, Summary: &summary, Authors: []model.Actor{{Kind: "user", ID: "alice"}},
		CreatedAt: createdAt, Size: &size, MIME: &mime, SHA256: &sha,
	}
	if err != nil || !reflect.DeepEqual(version, want) {
		t.Errorf("VersionOf = %#v, %v, want %#v", version, err, want)
	}

	version, err = VersionOf(versions.Metadata{Number: 4, Authors: json.RawMessage(`{"kind": "user"}`)})
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) || err.Error() != "decode version authors: "+typeErr.Error() || !reflect.DeepEqual(version, model.Version{}) {
		t.Errorf("VersionOf of authors that are no list = %#v, %v, want no version and the decode's error after %q", version, err, "decode version authors: ")
	}
}

func TestTwoVersionsOfOneWriteAfterAVersionWithNoTaskRunStartsStoreNone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const plan = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	artifactID := createDocument(t, database, plan)
	service := newTestServiceOn(t, database)
	tree, err := pmdoc.Parse(plan)
	if err != nil {
		t.Fatal(err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		ledger := ledgerFrom(ctx)
		for range 2 {
			if err := ledger.wroteWholeText(ctx, ledger.writes.Tx(), artifactID, wholeText{markdown: plan, schemaVersion: pmdoc.DocumentSince(tree), stamp: renderStampOf(service.logger, artifactID, tree, pmdoc.ServedSchema())}, tree); err != nil {
				return err
			}
			if _, err := ledger.QueueVersion(ctx, artifactID, Stored{Markdown: plan, Tree: tree}, []model.Actor{alice}, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write versions 2 and 3 in one write: %v", err)
	}
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select jsonb_object_agg(v.number, f.task_run_starts is null)::text
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number > 1`, artifactID).Scan(&stored); err != nil {
		t.Fatalf("read the stored task run starts: %v", err)
	}
	if want := `{"2": true, "3": true}`; stored != want {
		t.Errorf("task run starts by version = %s, want %s: a version after one with no stored starts stores none, also when the same write queued that version", stored, want)
	}
}

func TestPlanTaskMarkdownRefusalNamesConstructAndLine(t *testing.T) {
	t.Parallel()

	const qualified = "dispatch://EXAMPLE-1/spec#b-r-read"
	markdown := func(reference, command string) string {
		return "# Read the result\n\n:::plan_task{#read serves=\"" + reference + "\"}\nRead the result.\n\n" + command + "\n:::\n"
	}
	for _, test := range []struct {
		name     string
		markdown string
		want     []string
	}{
		{"bare reference", markdown("r-read", "    printf 'result'"), []string{"line 3:", `attribute "serves"`, `"r-read"`}},
		{"indented code", markdown(qualified, "    printf 'result'"), []string{"line 6:", "indented code block", `typed block "plan_task"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := SeedRendering(test.markdown)
			if !errors.Is(err, ErrInvalidMarkdown) {
				t.Fatalf("seed rendering error = %v, want invalid Markdown", err)
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("seed rendering error = %q, missing %q", err, want)
				}
			}
		})
	}
	t.Run("qualified reference and inline code", func(t *testing.T) {
		if _, err := SeedRendering(markdown(qualified, "Run `printf 'result'`.")); err != nil {
			t.Fatalf("seed rendering of the valid task: %v", err)
		}
	})
}
