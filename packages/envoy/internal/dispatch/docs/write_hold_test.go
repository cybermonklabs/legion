package docs

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestContentTheRoomGainsAfterAWritesReadIsVersionedAfterTheWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joinedCtx, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)

	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op: "replace", Find: "before", With: "after",
	}}, alice, nil); err != nil {
		t.Fatalf("joined edit: %v", err)
	}
	editLiveTree(t, service, artifactID, appendBlocks(t, "gained in the room"))

	captured, _, err := service.captureLiveTextAndAuthors(joinedCtx, artifactID, nil)
	markdown := captured.markdown
	if err != nil {
		t.Fatalf("capture live text: %v", err)
	}
	if strings.Contains(markdown, "gained in the room") || !strings.Contains(markdown, "after") {
		t.Fatalf("snapshot markdown = %q, want the transaction's own edit alone", markdown)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the joined edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionMarkdown(t, service, artifactID); !strings.Contains(latest, "gained in the room") || !strings.Contains(latest, "after") {
		t.Fatalf("the settlement's version = %q, want what the room gained with the transaction's edit", latest)
	}
}

type anchorQueryCounter struct{ open, closed, cleared, unplaced, unplacedRows atomic.Int64 }

func (c *anchorQueryCounter) counts(sql string) {
	switch sql {
	case openAnchoredMarksQuery(asksAnchorTarget), openAnchoredMarksQuery(commentsAnchorTarget):
		c.open.Add(1)
	case closedAnchoredRowsQuery:
		c.closed.Add(1)
	case clearedClosedRowsQuery:
		c.cleared.Add(1)
	case unplacedClosedRowsQuery:
		c.unplaced.Add(1)
	}
}

func (c *anchorQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.counts(data.SQL)
	return ctx
}

func (c *anchorQueryCounter) reads() (open, closed, cleared int64) {
	return c.open.Load(), c.closed.Load(), c.cleared.Load()
}

func (c *anchorQueryCounter) reset() {
	c.open.Store(0)
	c.closed.Store(0)
	c.cleared.Store(0)
	c.unplaced.Store(0)
	c.unplacedRows.Store(0)
}

func (c *anchorQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *anchorQueryCounter) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		c.counts(queued.SQL)
	}
	return ctx
}

func (c *anchorQueryCounter) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if data.SQL == unplacedClosedRowsQuery {
		c.unplacedRows.Add(data.CommandTag.RowsAffected())
	}
}

func (c *anchorQueryCounter) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func countedService(t *testing.T) (*Service, string, *anchorQueryCounter) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	config := database.Pool.Config().Copy()
	counter := &anchorQueryCounter{}
	config.ConnConfig.Tracer = counter
	counted, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open counted pool: %v", err)
	}
	testcleanup.Add(t, counted.Close)
	service := New(Deps{
		Store:  &store.Store{Pool: store.NewPool(counted)},
		Events: events.NewBroker(),
		Settle: time.Hour,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, artifactID, counter
}

func seedAnchoredAsk(t *testing.T, service *Service, artifactID, askID, quote, storedQuote string) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkAsk, ID: askID, By: alice,
	}, quote, nil)
	if err != nil {
		t.Fatalf("mark the ask's quote: %v", err)
	}
	anchor, err := json.Marshal(model.Anchor{
		ArtifactID: artifactID, MarkID: askID, Version: 1, Quote: storedQuote, BlockID: &anchored.BlockID,
	})
	if err != nil {
		t.Fatalf("encode ask anchor: %v", err)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin anchored ask: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into asks (id, issue_key, author, question, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored ask', $2)
	`, askID, anchor); err != nil {
		t.Fatalf("create anchored ask: %v", err)
	}
	if _, err := service.events.Append(ctx, tx, model.Event{
		IssueKey: new("DOC-1"),
		Type:     "ask.opened",
		Actor:    alice,
		Payload:  model.NewAskEventPayload(model.Ask{ID: askID}, model.ReferenceChanges{}, ""),
	}); err != nil {
		t.Fatalf("record opened ask event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit anchored ask: %v", err)
	}
}

const (
	openAnchorReadsPerRefresh   = 2
	closedAnchorReadsPerRefresh = 1
)

func TestAnEditRefreshesItsAnchorsOncePerTransaction(t *testing.T) {
	t.Parallel()
	service, artifactID, counter := countedService(t)
	seedServiceText(t, service, artifactID, "before the anchored quote and after")

	askID := "00000000-0000-4000-8000-0000000000a1"
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedAnchoredAsk(t, service, artifactID, askID, "anchored quote", "anchored quote")

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joinedCtx, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)

	counter.reset()
	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op: "replace", Find: "before", With: "BEFORE",
	}}, alice, nil); err != nil {
		t.Fatalf("joined edit: %v", err)
	}
	if _, err := service.SnapshotVersion(joinedCtx, artifactID, alice); err != nil {
		t.Fatalf("snapshot version: %v", err)
	}
	if open, closed, cleared := counter.reads(); open != openAnchorReadsPerRefresh || closed != closedAnchorReadsPerRefresh || cleared != 0 {
		t.Fatalf("anchor reads = %d open, %d closed and %d unplaced closed, want %d, %d and none: one refresh pass per edit",
			open, closed, cleared, openAnchorReadsPerRefresh, closedAnchorReadsPerRefresh)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}

	refreshes := 0
	for _, event := range ledger.events {
		if event.Type == "ask.anchor_refreshed" {
			refreshes++
		}
	}
	if refreshes != 0 {
		t.Fatalf("ask.anchor_refreshed events = %d, want none: the edit left the quote alone", refreshes)
	}
}

func TestAnEditAnnouncesEachChangedAnchorOnce(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := countedService(t)
	seedServiceText(t, service, artifactID, "before the anchored quote and after")

	askID := "00000000-0000-4000-8000-0000000000a2"
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedAnchoredAsk(t, service, artifactID, askID, "anchored quote", "stale quote")

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joinedCtx, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)

	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op: "replace", Find: "before", With: "BEFORE",
	}}, alice, nil); err != nil {
		t.Fatalf("joined edit: %v", err)
	}
	if _, err := service.SnapshotVersion(joinedCtx, artifactID, alice); err != nil {
		t.Fatalf("snapshot version: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}

	refreshes := 0
	for _, event := range ledger.events {
		if event.Type == "ask.anchor_refreshed" {
			refreshes++
		}
	}
	if refreshes != 1 {
		t.Fatalf("ask.anchor_refreshed events = %d, want exactly 1", refreshes)
	}
	var encoded []byte
	if err := service.store.Pool.QueryRow(ctx, `select anchor from asks where id = $1`, askID).Scan(&encoded); err != nil {
		t.Fatalf("read refreshed ask: %v", err)
	}
	var refreshed model.Anchor
	if err := json.Unmarshal(encoded, &refreshed); err != nil {
		t.Fatalf("decode refreshed ask: %v", err)
	}
	if refreshed.Quote != "anchored quote" || refreshed.Orphaned {
		t.Fatalf("refreshed anchor = %#v, want the current quote", refreshed)
	}
}

func TestANamedVersionRefreshesAnchorsWithNoLiveWriteOfItsOwn(t *testing.T) {
	t.Parallel()
	service, artifactID, counter := countedService(t)
	seedServiceText(t, service, artifactID, "before the anchored quote and after")

	askID := "00000000-0000-4000-8000-0000000000a3"
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedAnchoredAsk(t, service, artifactID, askID, "anchored quote", "anchored quote")

	browserReplaceText(t, service, artifactID, "the quote is gone", alice)
	counter.reset()
	if _, err := namedVersion(t, service, artifactID, "rewritten", alice); err != nil {
		t.Fatalf("write named version: %v", err)
	}
	if open, closed, cleared := counter.reads(); open != openAnchorReadsPerRefresh || closed != closedAnchorReadsPerRefresh || cleared != 0 {
		t.Fatalf("anchor reads = %d open, %d closed and %d unplaced closed, want %d, %d and none: a named version refreshes anchors",
			open, closed, cleared, openAnchorReadsPerRefresh, closedAnchorReadsPerRefresh)
	}

	var encoded []byte
	if err := service.store.Pool.QueryRow(context.Background(), `select anchor from asks where id = $1`, askID).Scan(&encoded); err != nil {
		t.Fatalf("read refreshed ask: %v", err)
	}
	var refreshed model.Anchor
	if err := json.Unmarshal(encoded, &refreshed); err != nil {
		t.Fatalf("decode refreshed ask: %v", err)
	}
	if !refreshed.Orphaned {
		t.Fatalf("refreshed anchor = %#v, want it orphaned by the rewrite", refreshed)
	}
}

func TestOnlyASettlementReadsTheClosedAnchorsAClearLeftUnplaced(t *testing.T) {
	t.Parallel()
	service, artifactID, counter := countedService(t)
	seedServiceText(t, service, artifactID, "before the anchored quote and after")
	seedAnchoredAsk(t, service, artifactID, "00000000-0000-4000-8000-0000000000a4", "anchored quote", "anchored quote")

	counter.reset()
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{
		Op: "replace", Find: "before", With: "BEFORE",
	}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("edit the document: %v", err)
	}
	if _, _, cleared := counter.reads(); cleared != 0 {
		t.Fatalf("the edit read the unplaced closed anchors %d time(s), want none", cleared)
	}
	settleCurrentGeneration(t, service, artifactID)
	if _, _, cleared := counter.reads(); cleared != 1 {
		t.Fatalf("the settlement read the unplaced closed anchors %d time(s), want once", cleared)
	}
}

func TestASettlementReadsOnlyTheUnplacedClosedRowsWhoseMarksStandOnSeveralTexts(t *testing.T) {
	t.Parallel()
	service, artifactID, counter := countedService(t)
	seedServiceText(t, service, artifactID, "Intro.\n\nA blue sky.\n\nA red sky.\n\nA green sky.\n\nTail.\n")
	d := &onePlaceDocument{service: service, artifactID: artifactID}
	for _, quote := range []string{"blue", "red", "green"} {
		for _, kind := range []onePlaceKind{onePlaceResolvedComment, onePlaceAnsweredAsk} {
			mark := MarkSpec{Kind: kind.mark, ID: uuid.NewString(), By: model.Actor{Kind: "user", ID: "alice"}}
			if _, err := joinedMarkQuote(service, artifactID, mark, quote, nil); err != nil {
				t.Fatalf("mark %q for %s: %v", quote, kind.name, err)
			}
			d.record(t, kind, mark.ID, Anchored{Quote: quote})
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	before := make([]string, len(d.anchors))
	for index, anchor := range d.anchors {
		before[index] = d.row(t, anchor).raw
	}

	for _, step := range []struct {
		name             string
		edit             onePlaceEdit
		statements, rows int64
	}{
		{"each mark on one text", changeWords(4, "Tail", "End"), 1, 0},
		{"the two marks of one paragraph on its copy too", copyBlock(1, 0, freshBlockID), 2, 4},
		{"those marks taken off", changeWords(5, "End", "Tail"), 1, 0},
	} {
		d.peerEdits(t, step.edit)
		counter.reset()
		settleCurrentGeneration(t, service, artifactID)
		if statements, rows := counter.unplaced.Load(), counter.unplacedRows.Load(); statements != step.statements || rows != step.rows {
			t.Errorf("%s: the settlement read %d rows of closed anchors that never named a block in %d statements, want %d rows in %d",
				step.name, rows, statements, step.rows, step.statements)
		}
	}

	tree := persistedProofTree(t, service.store, artifactID)
	for index, anchor := range d.anchors {
		row, want := d.row(t, anchor), "A blue sky. | Intro. | A blue sky. | A red sky. | A green sky. | Tail."
		if anchor.quote == "blue" {
			if !row.orphaned || row.quote != "blue" || row.block != "" {
				t.Errorf("the row of %s on two texts is %s, want an orphan with its quote and no block", anchor.name, row.raw)
			}
		} else {
			want = strings.Replace(want, anchor.quote, "["+anchor.quote+"]", 1)
			if row.raw != before[index] {
				t.Errorf("the row of %s on %q is %s, want it unchanged at %s", anchor.name, anchor.quote, row.raw, before[index])
			}
		}
		if drawn := drawPlaces(tree, anchor.mark, anchor.id); drawn != want {
			t.Errorf("the marks of %s on %q stand on\n\t%s\nwant\n\t%s", anchor.name, anchor.quote, drawn, want)
		}
	}
}

func boldBlock(t *testing.T, text string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return func(tree *pmdoc.Node) *pmdoc.Node {
		marked := false
		var walk func(node *pmdoc.Node)
		walk = func(node *pmdoc.Node) {
			if node.Type == "text" && node.Text == text {
				node.Marks = append(node.Marks, pmdoc.Mark{Type: "strong"})
				marked = true
				return
			}
			for _, child := range node.Children {
				walk(child)
			}
		}
		walk(tree)
		if !marked {
			t.Fatalf("no text node carries %q", text)
		}
		return tree
	}
}

func TestFormattingTheRoomGainsAfterAWritesReadIsVersionedAfterTheWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before\n\nplain paragraph")

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transactional edit: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joinedCtx, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)

	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joinedCtx, artifactID, []model.EditOp{{
		Op: "replace", Find: "before", With: "after",
	}}, alice, nil); err != nil {
		t.Fatalf("joined edit: %v", err)
	}
	editLiveTree(t, service, artifactID, boldBlock(t, "plain paragraph"))

	captured, _, err := service.captureLiveTextAndAuthors(joinedCtx, artifactID, nil)
	markdown := captured.markdown
	if err != nil {
		t.Fatalf("capture live text: %v", err)
	}
	if strings.Contains(markdown, "**plain paragraph**") || !strings.Contains(markdown, "after") {
		t.Fatalf("snapshot markdown = %q, want the transaction's own edit without the browser's formatting", markdown)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the joined edit: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionMarkdown(t, service, artifactID); !strings.Contains(latest, "**plain paragraph**") || !strings.Contains(latest, "after") {
		t.Fatalf("the settlement's version = %q, want the browser's formatting with the transaction's edit", latest)
	}
}
