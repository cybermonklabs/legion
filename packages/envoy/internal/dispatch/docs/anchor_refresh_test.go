package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (t *statementTracer) ownerLockedTrips(since int) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var holder *pgx.Conn
	trips := 0
	for _, trip := range t.trips[since:] {
		if holder == nil {
			for _, statement := range trip.statements {
				if strings.Contains(strings.ToLower(statement.sql), "for no key update") {
					holder = trip.conn
					break
				}
			}
			if holder == nil {
				continue
			}
		}
		if trip.conn != holder {
			continue
		}
		trips++
		for _, statement := range trip.statements {
			if strings.EqualFold(strings.TrimSpace(statement.sql), "commit") {
				return trips, true
			}
		}
	}
	return trips, false
}

const anchorRefreshMarks = 20

type anchoredRow struct {
	id, quote string
	block     string
	ask       bool
}

func (row anchoredRow) table() string {
	if row.ask {
		return "asks"
	}
	return "comments"
}

func (row anchoredRow) eventType() string {
	if row.ask {
		return "ask.anchor_refreshed"
	}
	return "comment.anchor_refreshed"
}

func versionAnchorRefreshTrips(t *testing.T, changed int) int {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	tracer := &statementTracer{}
	traced := storetest.TracedStore(t, database, tracer)
	artifactID := createDocument(t, traced, "# First")
	service, _ := newTestServiceInstance(t, traced)
	alice := model.Actor{Kind: "user", ID: "alice"}

	rows := make([]anchoredRow, anchorRefreshMarks)
	var text strings.Builder
	for index := range rows {
		rows[index] = anchoredRow{
			id:    fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1),
			quote: fmt.Sprintf("quote%02d", index),
			ask:   index == 0,
		}
		fmt.Fprintf(&text, "Paragraph %s here.\n\n", rows[index].quote)
	}
	seedServiceText(t, service, artifactID, text.String())
	for index, row := range rows {
		kind := MarkComment
		if row.ask {
			kind = MarkAsk
		}
		anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: kind, ID: row.id, By: alice}, row.quote, nil)
		if err != nil {
			t.Fatalf("mark %q: %v", row.quote, err)
		}
		rows[index].block = anchored.BlockID
	}

	tx, err := traced.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the anchored rows: %v", err)
	}
	defer tx.Rollback(ctx)
	for index, row := range rows {
		stored := model.Anchor{
			ArtifactID: artifactID, MarkID: row.id, Version: 1, Quote: row.quote, BlockID: &rows[index].block,
		}
		if index < changed {
			stored.Quote = "stale " + row.quote
		}
		anchor, err := json.Marshal(stored)
		if err != nil {
			t.Fatalf("encode the anchor of %q: %v", row.quote, err)
		}
		if row.ask {
			if _, err := tx.Exec(ctx, `
				insert into asks (id, issue_key, author, question, anchor)
				values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored ask', $2)
			`, row.id, anchor); err != nil {
				t.Fatalf("create the anchored ask: %v", err)
			}
			if _, err := service.events.Append(ctx, tx, model.Event{
				IssueKey: new("DOC-1"),
				Type:     "ask.opened",
				Actor:    alice,
				Payload:  model.NewAskEventPayload(model.Ask{ID: row.id}, model.ReferenceChanges{}, ""),
			}); err != nil {
				t.Fatalf("record the anchored ask's opened event: %v", err)
			}
			continue
		}
		if _, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, anchor)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
		`, row.id, anchor); err != nil {
			t.Fatalf("create the anchored comment on %q: %v", row.quote, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the anchored rows: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	var lastEvent, lastSeq int64
	if err := traced.Pool.QueryRow(ctx, `
		select coalesce(max(id), 0), coalesce(max(seq), 0) from events where issue_key = 'DOC-1'
	`).Scan(&lastEvent, &lastSeq); err != nil {
		t.Fatalf("read the issue's last event: %v", err)
	}

	since := tracer.mark()
	if _, err := namedVersion(t, service, artifactID, "Anchors", alice); err != nil {
		t.Fatalf("write the named version: %v", err)
	}
	trips, committed := tracer.ownerLockedTrips(since)
	if !committed {
		t.Fatalf("the version's transaction was not seen taking its owner's row lock and committing (%d round trips seen), so nothing here counts what it says", trips)
	}

	for _, row := range rows {
		var encoded []byte
		if err := traced.Pool.QueryRow(ctx, fmt.Sprintf(`select anchor from %s where id = $1`, row.table()), row.id).Scan(&encoded); err != nil {
			t.Fatalf("read the anchor of %q: %v", row.quote, err)
		}
		var anchor model.Anchor
		if err := json.Unmarshal(encoded, &anchor); err != nil {
			t.Fatalf("decode the anchor of %q: %v", row.quote, err)
		}
		if anchor.Quote != row.quote || anchor.Orphaned {
			t.Errorf("the anchor of %s %s after the version quotes %q (orphaned %t), want its mark's %q", row.table(), row.id, anchor.Quote, anchor.Orphaned, row.quote)
		}
	}

	events, err := traced.Pool.Query(ctx, `
		select seq, type, payload from events where issue_key = 'DOC-1' and id > $1 order by seq
	`, lastEvent)
	if err != nil {
		t.Fatalf("read the version's events: %v", err)
	}
	defer events.Close()
	byID := make(map[string]anchoredRow, len(rows))
	for _, row := range rows {
		byID[row.id] = row
	}
	refreshed := make(map[string]int)
	wantSeq := lastSeq
	for events.Next() {
		var seq int64
		var eventType string
		var payload []byte
		if err := events.Scan(&seq, &eventType, &payload); err != nil {
			t.Fatalf("scan the version's events: %v", err)
		}
		wantSeq++
		if seq != wantSeq {
			t.Errorf("the issue's event %q has sequence %d, want %d: the version's events are not contiguous", eventType, seq, wantSeq)
			wantSeq = seq
		}
		if !strings.HasSuffix(eventType, ".anchor_refreshed") {
			continue
		}
		var body struct {
			ID     string        `json:"id"`
			Anchor *model.Anchor `json:"anchor"`
		}
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatalf("decode the %s event's payload: %v", eventType, err)
		}
		row, known := byID[body.ID]
		switch {
		case !known:
			t.Errorf("a %s event names %q, none of the document's anchored rows", eventType, body.ID)
			continue
		case eventType != row.eventType():
			t.Errorf("the refresh of %s %s is a %s event, want %s", row.table(), row.id, eventType, row.eventType())
		case body.Anchor == nil || body.Anchor.Quote != row.quote || body.Anchor.Orphaned:
			t.Errorf("the %s event of %s carries anchor %+v, want its mark's quote %q", eventType, row.id, body.Anchor, row.quote)
		}
		refreshed[body.ID]++
	}
	if err := events.Err(); err != nil {
		t.Fatalf("read the version's events: %v", err)
	}
	for index, row := range rows {
		want := 0
		if index < changed {
			want = 1
		}
		if refreshed[row.id] != want {
			t.Errorf("the version appended %d refresh events for %s %s (quote %q), want %d", refreshed[row.id], row.table(), row.id, row.quote, want)
		}
	}
	return trips
}

func TestAVersionWritesChangedAnchorsInRoundTripsThatDoNotGrowWithTheirCount(t *testing.T) {
	t.Parallel()
	two := versionAnchorRefreshTrips(t, 2)
	all := versionAnchorRefreshTrips(t, anchorRefreshMarks)
	t.Logf("a version holding its owner's row lock: %d round trips with 2 changed anchors, %d with %d", two, all, anchorRefreshMarks)
	if all > two {
		t.Errorf("a version with %d changed anchors made %d round trips holding its owner's row lock, against %d with two changed anchors: want no more",
			anchorRefreshMarks, all, two)
	}
}

func anchorBlockAndClear(t *testing.T, service *Service, table, id string) (string, string) {
	t.Helper()
	var block, cleared string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(anchor->>'block_id', ''), coalesce(anchor->>'cleared_block_id', '')
		from `+table+` where id = $1
	`, id).Scan(&block, &cleared); err != nil {
		t.Fatalf("read the block of the %s row %s: %v", table, id, err)
	}
	return block, cleared
}

func TestTheClearRecordsTheClearedIDOnTheRow(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedServiceText(t, service, artifactID, "Alpha beta.\n\nOutro.\n")
	const commentID = "00000000-0000-4000-8000-0000000000c1"
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, "beta", nil)
	if err != nil {
		t.Fatalf("mark the comment's quote: %v", err)
	}
	held := anchored.BlockID
	if held == "" {
		t.Fatal("the mark's create recorded no block id")
	}
	anchor, err := json.Marshal(model.Anchor{
		ArtifactID: artifactID, MarkID: commentID, Version: 1, Quote: "beta", BlockID: &held,
	})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
	`, commentID, anchor); err != nil {
		t.Fatalf("insert the anchored comment: %v", err)
	}

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{
		Op: "delete", Block: held,
	}}, alice, nil); err != nil {
		t.Fatalf("delete the anchored block: %v", err)
	}
	if row := loadCommentAnchor(t, service, commentID); !row.Orphaned {
		t.Errorf("the comment reads orphaned %t after its block was deleted, want true", row.Orphaned)
	}
	switch block, cleared := anchorBlockAndClear(t, service, "comments", commentID); {
	case block != "":
		t.Errorf("the cleared row names the block %q, want none", block)
	case cleared != held:
		t.Errorf("the cleared row records cleared_block_id %q, want %q, the block it named", cleared, held)
	}

	restored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, "Outro.", nil)
	if err != nil {
		t.Fatalf("restore the comment's mark: %v", err)
	}
	if restored.BlockID == "" || restored.BlockID == held {
		t.Fatalf("the restored mark lies in the block %q, want a block of its own", restored.BlockID)
	}
	switch block, cleared := anchorBlockAndClear(t, service, "comments", commentID); {
	case block != restored.BlockID:
		t.Errorf("the restored row names the block %q, want %q, the block its mark lies in", block, restored.BlockID)
	case cleared != held:
		t.Errorf("the restored row records cleared_block_id %q, want %q: nothing takes the record off", cleared, held)
	}

	report, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("run the anchor block backfill: %v", err)
	}
	if report.Comments != 0 {
		t.Errorf("the backfill pinned %d comments, want none: the row holds a block of its own", report.Comments)
	}
	switch block, cleared := anchorBlockAndClear(t, service, "comments", commentID); {
	case block != restored.BlockID:
		t.Errorf("the backfill left the row naming %q, want %q", block, restored.BlockID)
	case cleared != held:
		t.Errorf("the backfill left the row recording cleared_block_id %q, want %q", cleared, held)
	}
}

func TestEveryPathGivesAnAnchorTheSameBlockForTheSameFacts(t *testing.T) {
	t.Parallel()
	ref := pmdoc.MarkRef{Type: string(MarkComment), ID: "c1"}
	run := func(text string, marked bool) *pmdoc.Node {
		node := &pmdoc.Node{Type: "text", Text: text}
		if marked {
			node.Marks = []pmdoc.Mark{{Type: ref.Type, Attrs: testRecordMarkAttrs(ref.ID, "user:alice")}}
		}
		return node
	}
	paragraph := func(id string, runs ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)}, Children: runs}
	}
	doc := func(blocks ...*pmdoc.Node) *pmdoc.Node { return &pmdoc.Node{Type: "doc", Children: blocks} }
	inside := func(marked bool) *pmdoc.Node {
		return doc(paragraph("b", run("Alpha ", false), run("beta.", marked)), paragraph("c", run("Gamma.", false)))
	}
	across := func(marked bool) *pmdoc.Node {
		return doc(paragraph("b", run("Alpha ", false), run("beta", marked)), paragraph("c", run("gamma", marked), run(" delta.", false)))
	}
	for _, row := range []struct {
		name          string
		before, after func(marked bool) *pmdoc.Node
		want          string
	}{
		{name: "the mark inside its block, the block standing", before: inside, want: "b",
			after: func(bool) *pmdoc.Node {
				return doc(paragraph("b", run("Alpha", false)), paragraph("c", run("Gamma.", false)))
			}},
		{name: "the mark inside its block, the block gone", before: inside, want: "",
			after: func(bool) *pmdoc.Node { return doc(paragraph("c", run("Gamma.", false))) }},
		{name: "the mark across its block and the next, the block standing", before: across, want: "b",
			after: func(bool) *pmdoc.Node {
				return doc(paragraph("b", run("Alpha", false)), paragraph("c", run("delta.", false)))
			}},
		{name: "the mark across its block and the next, the block gone", before: across, want: "",
			after: func(bool) *pmdoc.Node { return doc(paragraph("c", run("delta.", false))) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := "b"
			after := row.after(false)
			_, ids, err := pmdoc.BlockIDsForRanges(after, nil)
			if err != nil {
				t.Fatalf("read the block ids the write left: %v", err)
			}

			before := row.before(true)
			removed, err := recordRemovedMarkBlocks(nil, before, anchoredMarkSplits(before), anchoredMarkSplits(after))
			if err != nil {
				t.Fatalf("record the marks the write removed: %v", err)
			}
			if removed[ref].kind != markRemoved {
				t.Fatalf("the write recorded %+v of the mark it took out, want its removal", removed[ref])
			}

			live := row.before(false)
			stands := make(map[*pmdoc.Node]*pmdoc.Node)
			for _, block := range live.Children {
				for _, kept := range after.Children {
					if kept.ID() == block.ID() {
						stands[block] = kept
					}
				}
			}
			orphan := anchoredMark{id: "00000000-0000-4000-8000-0000000000a1", markType: ref.Type,
				anchor: model.Anchor{MarkID: ref.ID, BlockID: &held, Orphaned: true}}
			uploaded := uploadAnchors{live: live, target: after}.keptBlock(orphan, false, stands,
				pmdoc.BlockIDSpans(live, map[string]struct{}{held: {}}))

			for _, path := range []struct {
				name   string
				record markRecord
			}{
				{name: "a server write that took the mark out", record: removed[ref]},
				{name: "a peer's update at its settlement", record: markRecord{}},
				{name: "an upload over the orphan", record: uploaded},
			} {
				for _, closed := range []bool{false, true} {
					got := ""
					if block := anchorBlockAfter(path.record, closed, &held, ids); block != nil {
						got = *block
					}
					if got != row.want {
						t.Errorf("%s gives the anchor the block %q (closed %t), want %q", path.name, got, closed, row.want)
					}
				}
			}
		})
	}
}

func TestAnUploadsVerdictGivesWayOnlyToARemovalBeforeItInItsTransaction(t *testing.T) {
	t.Parallel()
	row := anchoredMark{id: "00000000-0000-4000-8000-0000000000a2", markType: string(MarkComment), anchor: model.Anchor{MarkID: "c1"}}
	for _, before := range []struct {
		name        string
		kind, reads markRecordKind
	}{
		{name: "an edit took the mark out", kind: markRemoved, reads: markRemoved},
		{name: "an edit left the mark on several places", kind: markUnknown, reads: markLostByUpload},
	} {
		t.Run(before.name, func(t *testing.T) {
			t.Parallel()
			var write liveWrite
			write.recordRemovedMarks(map[pmdoc.MarkRef]markRecord{row.markRef(): {kind: before.kind}})
			write.recordUploadVerdicts([]anchoredMark{row}, map[anchorRowKey]markRecord{row.rowKey(): {kind: markLostByUpload}})
			if record, _ := write.markRecordOf(row); record.kind != before.reads {
				t.Errorf("the refresh after the upload reads the record kind %d, want %d", record.kind, before.reads)
			}
		})
	}
}

func TestAnchorRefreshPublishesOnlyAfterCommitAndRollsBackTogether(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "commit"
		if fail {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "The quick brown fox")
			waitForLandedAppends(t, service, artifactID)
			const id = "00000000-0000-4000-8000-0000000000f1"
			insertAnchorRow(t, service, artifactID, "comment", id, "missing-mark", "brown")
			ctx := context.Background()
			var beforeSeq int
			var beforeID int64
			if err := service.store.Pool.QueryRow(ctx, `
				select last_seq, (select coalesce(max(id), 0) from events) from issues where key = 'DOC-1'
			`).Scan(&beforeSeq, &beforeID); err != nil {
				t.Fatalf("read event baseline: %v", err)
			}
			subscription, unsubscribe := service.events.Subscribe()
			defer unsubscribe()
			nextRefresh := func() (model.Event, bool) {
				for {
					select {
					case event, ok := <-subscription:
						if !ok {
							return model.Event{}, false
						}
						if payload, ok := event.Payload.(model.CommentEventPayload); ok &&
							event.Type == "comment.anchor_refreshed" && payload.ID == id {
							return event, true
						}
					default:
						return model.Event{}, false
					}
				}
			}
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if err := service.refreshAnchorsOf(joined, tx, artifactID, liveTree(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}, anchorRefreshing{}); err != nil {
				t.Fatalf("queue refresh: %v", err)
			}
			prefixCallbacks := 0
			if fail {
				if err := ledger.Queue(func(batch *store.WriteBatch) error {
					batch.Queue("observe anchor event prefix", `select 1`).QueryRow(func(row pgx.Row) error {
						var one int
						if err := row.Scan(&one); err != nil {
							return err
						}
						prefixCallbacks = len(ledger.events)
						return nil
					})
					batch.Queue("refuse after anchor events", `select 1 / 0`)
					return nil
				}); err != nil {
					t.Fatalf("queue refusal: %v", err)
				}
			}
			if event, ok := nextRefresh(); ok {
				t.Fatalf("queued refresh published before commit: %+v", event)
			}
			err = ledger.CommitReading(ctx, func(ctx context.Context, pending pgx.Tx) error {
				if event, ok := nextRefresh(); ok {
					t.Fatalf("written refresh published before its transaction committed: %+v", event)
				}
				var count int
				if err := pending.QueryRow(ctx, `
					select count(*) from events where id > $1 and type = 'comment.anchor_refreshed'
				`, beforeID).Scan(&count); err != nil {
					return err
				}
				if count != 1 {
					t.Fatalf("uncommitted transaction holds %d refresh events, want one", count)
				}
				return nil
			})
			if (err != nil) != fail {
				t.Fatalf("commit error = %v, want failure %t", err, fail)
			}
			if fail && (!store.ReadSQLState(err).Is("22012") || prefixCallbacks != 1) {
				t.Fatalf("rollback error=%v pre-error event callbacks=%d, want division by zero after one callback", err, prefixCallbacks)
			}
			var orphaned bool
			var afterSeq, refreshes int
			if err := service.store.Pool.QueryRow(ctx, `
				select coalesce((c.anchor->>'orphaned')::boolean, false), i.last_seq,
					(select count(*) from events e where e.id > $2 and e.type = 'comment.anchor_refreshed'
						and e.payload->>'id' = $1)
				from comments c cross join issues i where c.id = $1::uuid and i.key = 'DOC-1'
			`, id, beforeID).Scan(&orphaned, &afterSeq, &refreshes); err != nil {
				t.Fatalf("read refresh outcome: %v", err)
			}
			if fail {
				if orphaned || afterSeq != beforeSeq || refreshes != 0 || len(ledger.events) != 0 {
					t.Fatalf("rollback left orphaned=%t seq=%d refreshes=%d pending_events=%d", orphaned, afterSeq, refreshes, len(ledger.events))
				}
				if event, ok := nextRefresh(); ok {
					t.Fatalf("rolled back refresh published %+v", event)
				}
				return
			}
			if !orphaned || afterSeq != beforeSeq+1 || refreshes != 1 {
				t.Fatalf("committed refresh: orphaned=%t seq=%d refreshes=%d, want true, %d, 1", orphaned, afterSeq, refreshes, beforeSeq+1)
			}
			if event, ok := nextRefresh(); ok {
				if event.Type != "comment.anchor_refreshed" || event.Seq != beforeSeq+1 || event.Notify {
					t.Fatalf("published refresh = %+v", event)
				}
				var stored bool
				if err := service.store.Pool.QueryRow(ctx, `
					select exists (select 1 from events where id = $1 and payload->>'id' = $2)
				`, event.ID, id).Scan(&stored); err != nil || !stored {
					t.Fatalf("published event %d is not committed: exists=%t error=%v", event.ID, stored, err)
				}
			} else {
				t.Fatal("committed refresh was not published")
			}
		})
	}
}

func TestPendingAnchorEventsAreBuiltAtTheirQueuedWriteStep(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	waitForLandedAppends(t, service, artifactID)
	const id = "00000000-0000-4000-8000-0000000000f2"
	insertAnchorRow(t, service, artifactID, "comment", id, "missing-mark", "brown")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	body := "before the queued steps"
	ledger.RegisterPendingAnchor(PendingAnchor{
		ID: id, Kind: MarkComment, Open: true,
		Anchor: model.Anchor{ArtifactID: artifactID, MarkID: "missing-mark", Quote: "brown", Version: 1},
		Event: func(context.Context, pgx.Tx) (func(model.AnchorRefresh) (model.Event, error), error) {
			return func(refresh model.AnchorRefresh) (model.Event, error) {
				anchor := refresh.Anchor
				return model.Event{
					IssueKey: new("DOC-1"), Type: "comment.anchor_refreshed", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, Body: body, Anchor: &anchor}},
				}, nil
			}, nil
		},
	})
	if err := ledger.Queue(func(*store.WriteBatch) error {
		body = "at the anchor write step"
		return nil
	}); err != nil {
		t.Fatalf("queue predecessor: %v", err)
	}
	if err := service.refreshAnchorsOf(joined, tx, artifactID, liveTree(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}, anchorRefreshing{}); err != nil {
		t.Fatalf("queue refresh: %v", err)
	}
	if err := ledger.Queue(func(*store.WriteBatch) error {
		body = "after the anchor write step"
		return nil
	}); err != nil {
		t.Fatalf("queue successor: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	var stored string
	var orphaned bool
	if err := service.store.Pool.QueryRow(ctx, `
		select payload->>'body', (payload->'anchor'->>'orphaned')::boolean from events
		where type = 'comment.anchor_refreshed' and payload->>'id' = $1 order by id desc limit 1
	`, id).Scan(&stored, &orphaned); err != nil {
		t.Fatalf("read refreshed payload: %v", err)
	}
	if stored != "at the anchor write step" || !orphaned {
		t.Fatalf("stored body=%q orphaned=%t, want the queued-step body and refreshed anchor", stored, orphaned)
	}
}

func TestPendingAnchorBuilderFailureKeepsTheExecutedEventPrefix(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	waitForLandedAppends(t, service, artifactID)
	const first = "00000000-0000-4000-8000-0000000000f3"
	const second = "00000000-0000-4000-8000-0000000000f4"
	insertAnchorRow(t, service, artifactID, "comment", first, "first-missing-mark", "brown")
	insertAnchorRow(t, service, artifactID, "comment", second, "second-missing-mark", "brown")
	ctx := context.Background()
	var beforeSeq int
	var beforeID int64
	if err := service.store.Pool.QueryRow(ctx, `
		select last_seq, (select coalesce(max(id), 0) from events) from issues where key = 'DOC-1'
	`).Scan(&beforeSeq, &beforeID); err != nil {
		t.Fatalf("read event baseline: %v", err)
	}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	refused := &ErrInvalidOp{Field: "anchor", Reason: "the pending event builder refused"}
	ledger.RegisterPendingAnchor(PendingAnchor{
		ID: second, Kind: MarkComment, Open: true,
		Anchor: model.Anchor{ArtifactID: artifactID, MarkID: "second-missing-mark", Quote: "brown", Version: 1},
		Event: func(context.Context, pgx.Tx) (func(model.AnchorRefresh) (model.Event, error), error) {
			return func(model.AnchorRefresh) (model.Event, error) {
				return model.Event{}, refused
			}, nil
		},
	})
	if err := service.refreshAnchorsOf(joined, tx, artifactID, liveTree(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}, anchorRefreshing{}); err != nil {
		t.Fatalf("queue refresh: %v", err)
	}
	if err := ledger.writes.Send(ctx); err != error(refused) {
		t.Fatalf("write error=%v, want the builder's original refusal %v", err, refused)
	}
	if len(ledger.events) != 1 {
		t.Fatalf("executed %d event callbacks, want the first refresh before the second builder refused", len(ledger.events))
	}
	event := ledger.events[0]
	id, anchor := refreshedAnchor(t, event)
	if id != first || !anchor.Orphaned || event.Seq != beforeSeq+1 {
		t.Fatalf("prefix event=%+v anchor=%+v, want the first orphaned anchor at seq %d", event, anchor, beforeSeq+1)
	}
	var storedID string
	if err := tx.QueryRow(ctx, `select payload->>'id' from events where id = $1`, event.ID).Scan(&storedID); err != nil || storedID != first {
		t.Fatalf("executed prefix event is not stored in its transaction: id=%q error=%v", storedID, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	ledger.Discard()
	var count, lastSeq int
	var orphaned bool
	if err := service.store.Pool.QueryRow(ctx, `
		select (select count(*) from events where id > $1),
			(select last_seq from issues where key = 'DOC-1'),
			exists (select from comments where id = any($2::uuid[]) and coalesce((anchor->>'orphaned')::boolean, false))
	`, beforeID, []string{first, second}).Scan(&count, &lastSeq, &orphaned); err != nil {
		t.Fatalf("read rolled back anchors: %v", err)
	}
	if count != 0 || lastSeq != beforeSeq || orphaned || len(ledger.events) != 0 {
		t.Fatalf("rollback left events=%d seq=%d orphaned=%t callbacks=%d", count, lastSeq, orphaned, len(ledger.events))
	}
}

func TestARefreshRefusesAPendingAnchorOfAnUnknownWriteMode(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	waitForLandedAppends(t, service, artifactID)
	const id = "00000000-0000-4000-8000-0000000000f5"
	insertAnchorRow(t, service, artifactID, "comment", id, "missing-mark", "brown")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	ledger.RegisterPendingAnchor(PendingAnchor{
		ID: id, Kind: MarkComment, Open: true, Writes: RefreshWrites(3),
		Anchor: model.Anchor{ArtifactID: artifactID, MarkID: "missing-mark", Quote: "brown", Version: 1},
	})
	err = service.refreshAnchorsOf(joined, tx, artifactID, liveTree(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}, anchorRefreshing{})
	if err == nil || !strings.Contains(err.Error(), "unknown refresh write mode 3") {
		t.Fatalf("refresh error = %v, want the refusal of write mode 3", err)
	}
	if held, _ := ledger.RefreshedAnchor(artifactID, id); held.Orphaned {
		t.Fatalf("the refused refresh registered the moved anchor %+v", held)
	}
}

const (
	writeCostParagraphs = 6000
	writeCostComments   = writeCostParagraphs / 2
	writeCostSamples    = 3
)

//nolint:paralleltest // it holds its uploads' time to a bound, which tests running beside it would stretch.
func TestAWriteBesideThousandsOfAnchoredCommentsCostsAtMostTwiceOneBesideNone(t *testing.T) {
	if raceEnabled {
		t.Skip("a timing row runs in the plain build alone")
	}
	ctx := context.Background()
	service, plain := newTestService(t)
	service.settle = time.Hour
	anchored := createDocument(t, service.store, "# First")
	alice := model.Actor{Kind: "user", ID: "alice"}

	var text strings.Builder
	for index := range writeCostParagraphs - 1 {
		fmt.Fprintf(&text, "Paragraph %d of the document.\n\n", index)
	}
	text.WriteString("Last words 0.\n")
	for _, document := range []string{plain, anchored} {
		seedServiceText(t, service, document, text.String())
	}

	ids := make([]string, 0, writeCostComments)
	anchors := make([]string, 0, writeCostComments)
	editLiveTree(t, service, anchored, func(tree *pmdoc.Node) *pmdoc.Node {
		if len(tree.Children) != writeCostParagraphs {
			t.Fatalf("the seeded document holds %d top-level blocks, want its %d paragraphs", len(tree.Children), writeCostParagraphs)
		}
		for index := 0; index < writeCostParagraphs-1; index += 2 {
			paragraph := tree.Children[index]
			run := paragraph.Children[0]
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1)
			run.Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: testRecordMarkAttrs(id, "user:alice")}}
			block := paragraph.ID()
			if block == "" {
				t.Fatalf("the seeded paragraph %q carries no block id", run.Text)
			}
			anchor, err := json.Marshal(model.Anchor{ArtifactID: anchored, MarkID: id, Version: 1, Quote: run.Text, BlockID: &block})
			if err != nil {
				t.Fatalf("encode the anchor of %q: %v", run.Text, err)
			}
			ids = append(ids, id)
			anchors = append(anchors, string(anchor))
		}
		return tree
	})
	if _, err := service.store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		select seeded.id, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', seeded.anchor::jsonb
		from unnest($1::uuid[], $2::text[]) as seeded(id, anchor)
	`, ids, anchors); err != nil {
		t.Fatalf("insert the anchored comments: %v", err)
	}
	for _, document := range []string{plain, anchored} {
		settleCurrentGeneration(t, service, document)
	}
	placed := func() int {
		t.Helper()
		var count int
		if err := service.store.Pool.QueryRow(ctx, `
			select count(*) from comments
			where anchor->>'artifact_id' = $1 and not coalesce((anchor->>'orphaned')::boolean, false)
				and nullif(anchor->>'block_id', '') is not null
		`, anchored).Scan(&count); err != nil {
			t.Fatalf("count the placed comments: %v", err)
		}
		return count
	}
	if count := placed(); count != writeCostComments {
		t.Fatalf("%d of the %d anchored comments read their mark found on its paragraph before the writes", count, writeCostComments)
	}

	write := func(document string, round int) time.Duration {
		t.Helper()
		start := time.Now()
		if _, err := joinedApplyOps(service, document, []model.EditOp{{
			Op: "replace", Find: fmt.Sprintf("Last words %d.", round), With: fmt.Sprintf("Last words %d.", round+1),
		}}, alice, nil); err != nil {
			t.Fatalf("change the last paragraph of %s in round %d: %v", document, round, err)
		}
		return time.Since(start)
	}
	var plainTook, anchoredTook time.Duration
	for sample := range writeCostSamples {
		atPlain, atAnchored := write(plain, sample), write(anchored, sample)
		if sample == 0 || atPlain < plainTook {
			plainTook = atPlain
		}
		if sample == 0 || atAnchored < anchoredTook {
			anchoredTook = atAnchored
		}
	}
	t.Logf("a write changing one paragraph of %d: %v beside no anchored comment, %v beside %d",
		writeCostParagraphs, plainTook, anchoredTook, writeCostComments)
	if anchoredTook > 2*plainTook {
		t.Errorf("the write beside %d anchored comments took %v, more than twice the %v of the same write beside none",
			writeCostComments, anchoredTook, plainTook)
	}
	if count := placed(); count != writeCostComments {
		t.Errorf("%d of the %d anchored comments read their mark found on its paragraph after the writes, want every one", count, writeCostComments)
	}
}

func TestASettlementPlacesAClosedAnchorAgainOnceItRepairsTheRepeatedIDThatClearedIt(t *testing.T) {
	t.Parallel()
	for _, closed := range []struct {
		name, table, insert string
		kind                MarkKind
		besideMarkID        string
		before, after       string
	}{
		{name: "a resolved comment", table: "comments", kind: MarkComment, insert: resolvedCommentInsert},
		{name: "an answered ask", table: "asks", kind: MarkAsk, insert: answeredAskInsert},
		{
			name: "a resolved comment beside a mark whose id no row can hold", table: "comments",
			kind: MarkComment, insert: resolvedCommentInsert, besideMarkID: "c-\x00",
		},
		{name: "a resolved comment whose words changed before the clear", table: "comments", kind: MarkComment, insert: resolvedCommentInsert, before: "gamma"},
		{name: "an answered ask whose words changed before the clear", table: "asks", kind: MarkAsk, insert: answeredAskInsert, before: "gamma"},
		{name: "a resolved comment whose words changed after the clear", table: "comments", kind: MarkComment, insert: resolvedCommentInsert, after: "gamma"},
		{name: "an answered ask whose words changed after the clear", table: "asks", kind: MarkAsk, insert: answeredAskInsert, after: "gamma"},
	} {
		t.Run(closed.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			alice := model.Actor{Kind: "user", ID: "alice"}
			seedServiceText(t, service, artifactID, "Alpha beta.\n\nOutro.\n")
			settleCurrentGeneration(t, service, artifactID)
			const id = "00000000-0000-4000-8000-0000000000d2"
			anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: closed.kind, ID: id, By: alice}, "beta", nil)
			if err != nil {
				t.Fatalf("mark beta with the %s mark %s: %v", closed.kind, id, err)
			}
			held := anchored.BlockID
			if held == "" {
				t.Fatal("the mark's create recorded no block id")
			}
			insertUploadRow(t, service, closed.table, closed.insert, id, map[string]any{
				"artifact_id": artifactID, "mark_id": id, "version": 1,
				"quote": "beta", "orphaned": false, "block_id": held,
			})

			change := func(block int, with string) {
				editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					for _, run := range tree.Children[block].Children {
						run.Text = strings.Replace(run.Text, "beta", with, 1)
					}
					return tree
				})
			}
			words := "beta"
			if closed.before != "" {
				words = closed.before
				change(0, words)
				settleCurrentGeneration(t, service, artifactID)
			}
			editAsPeer(t, service, artifactID, splitKeepingTheBlockID(t, words))
			if closed.besideMarkID != "" {
				editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					outro := tree.Children[len(tree.Children)-1].Children[0]
					outro.Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: testRecordMarkAttrs(closed.besideMarkID, "user:alice")}}
					return tree
				})
			}
			waitForLandedAppends(t, service, artifactID)
			if _, err := namedVersion(t, service, artifactID, "Named before the settlement", alice); err != nil {
				t.Fatalf("name a version before the settlement: %v", err)
			}
			if block, cleared := anchorBlockAndClear(t, service, closed.table, id); block != "" || cleared != held {
				t.Fatalf("after the named version %s names the block %q and records cleared_block_id %q, want none and the clear of %q: its mark lies in the second holder of the repeated id",
					closed.name, block, cleared, held)
			}

			if closed.before == "" && closed.after == "" {
				tx, ledger := joinProbe(t, service)
				if err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", nil); err != nil {
					t.Errorf("prepare the close before the settlement: %v", err)
				}
				ledger.Discard()
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatalf("roll the prepared close back: %v", err)
				}
			}
			if closed.after != "" {
				change(1, closed.after)
			}

			settleCurrentGeneration(t, service, artifactID)
			repaired := persistedProofTree(t, service.store, artifactID)
			if len(repaired.Children) != 3 {
				t.Fatalf("the stored document holds %d blocks, want the two halves of the split and the paragraph after them", len(repaired.Children))
			}
			later := repaired.Children[1].ID()
			if later == "" || later == held {
				t.Fatalf("the settlement left the marked half holding %q, want an id of its own", later)
			}
			if block, cleared := anchorBlockAndClear(t, service, closed.table, id); block != later || cleared != held {
				t.Errorf("after the settlement repaired the repeat %s names the block %q and records cleared_block_id %q, want %q, the half its mark lies in, and the earlier clear of %q",
					closed.name, block, cleared, later, held)
			}
		})
	}
}

func TestACloseRefreshesTheAnchorsOfTheDocumentsItSettles(t *testing.T) {
	t.Parallel()
	split := func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node { return splitKeepingTheBlockID(t, "beta") }
	rename := func(*testing.T) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[0].Attrs.BlockID = pmdoc.Some("00000000-0000-4000-8000-0000000000e9")
			return tree
		}
	}
	for _, row := range []struct {
		name, table, insert string
		kind                MarkKind
		edit                func(*testing.T) func(*pmdoc.Node) *pmdoc.Node
		cleared             bool
		versions            int
	}{
		{name: "an open comment in the half of a split block that gets an id of its own", table: "comments", kind: MarkComment, insert: openCommentInsert, edit: split, versions: 1},
		{name: "an open comment on a block that holds another id and the same text", table: "comments", kind: MarkComment, insert: openCommentInsert, edit: rename},
		{name: "a resolved comment that an earlier version left without a block", table: "comments", kind: MarkComment, insert: resolvedCommentInsert, edit: split, cleared: true, versions: 1},
		{name: "an answered ask that an earlier version left without a block", table: "asks", kind: MarkAsk, insert: answeredAskInsert, edit: split, cleared: true, versions: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			alice := model.Actor{Kind: "user", ID: "alice"}
			seedServiceText(t, service, artifactID, "Alpha beta.\n\nOutro.\n")
			settleCurrentGeneration(t, service, artifactID)
			const id = "00000000-0000-4000-8000-0000000000d3"
			anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: row.kind, ID: id, By: alice}, "beta", nil)
			if err != nil {
				t.Fatalf("mark beta with the %s mark %s: %v", row.kind, id, err)
			}
			held := anchored.BlockID
			if held == "" {
				t.Fatal("the mark's create recorded no block id")
			}
			insertUploadRow(t, service, row.table, row.insert, id, map[string]any{
				"artifact_id": artifactID, "mark_id": id, "version": 1,
				"quote": "beta", "orphaned": false, "block_id": held,
			})

			editAsPeer(t, service, artifactID, row.edit(t))
			waitForLandedAppends(t, service, artifactID)
			if row.cleared {
				if _, err := namedVersion(t, service, artifactID, "Named before the close", alice); err != nil {
					t.Fatalf("name a version before the close: %v", err)
				}
				editAsPeer(t, service, artifactID, appendBlocks(t, "Written after the named version.\n"))
				waitForLandedAppends(t, service, artifactID)
			}
			standing := held
			if row.cleared {
				standing = ""
			}
			if block, _ := anchorBlockAndClear(t, service, row.table, id); block != standing {
				t.Fatalf("before the close the row names the block %q, want %q", block, standing)
			}
			version := latestVersionNumber(t, service, artifactID)

			_, ledger := joinProbe(t, service)
			if err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", nil); err != nil {
				t.Fatalf("prepare the close of the document's issue: %v", err)
			}
			if err := ledger.Commit(context.Background()); err != nil {
				t.Fatalf("commit the prepared close: %v", err)
			}

			if wrote := latestVersionNumber(t, service, artifactID) - version; wrote != row.versions {
				t.Fatalf("the close wrote %d versions, want %d", wrote, row.versions)
			}
			var marked string
			for _, block := range persistedProofTree(t, service.store, artifactID).Children {
				if slices.ContainsFunc(pmdoc.ListMarks(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}}), func(mark pmdoc.Marked) bool { return mark.ID == id }) {
					marked = block.ID()
				}
			}
			if marked == "" || marked == held {
				t.Fatalf("the stored document holds the mark in the block %q, want one with another id than %q", marked, held)
			}
			var quote string
			if err := service.store.Pool.QueryRow(context.Background(), `select anchor->>'quote' from `+row.table+` where id = $1`, id).Scan(&quote); err != nil {
				t.Fatalf("read the row's quote: %v", err)
			}
			if block, _ := anchorBlockAndClear(t, service, row.table, id); block != marked || quote != "beta" {
				t.Errorf("after the close the row names the block %q and quotes %q, want %q, the block that holds its mark, and beta", block, quote, marked)
			}
		})
	}
}

func TestAnAskThatMovesTwoTimesInOneTransactionRecordsEachMove(t *testing.T) {
	t.Parallel()
	const id, markID = "00000000-0000-4000-8000-0000000000f6", "moving"
	marked := &pmdoc.Node{Type: "text", Text: "beta", Marks: []pmdoc.Mark{{Type: string(MarkAsk), Attrs: testRecordMarkAttrs(markID, "user:alice")}}}
	paragraph := func(id string, run *pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id)}, Children: []*pmdoc.Node{run}}
	}
	alpha := paragraph("held", &pmdoc.Node{Type: "text", Text: "Alpha"})
	moved := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{alpha, paragraph("next", marked)}}
	gone := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{alpha}}
	replaced := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph("other", &pmdoc.Node{Type: "text", Text: "Alpha"})}}
	for _, row := range []struct {
		name           string
		closed, opened bool
		moves          []*pmdoc.Node
		block, cleared string
		want           []string
	}{
		{
			name: "an open ask", opened: true, moves: []*pmdoc.Node{replaced, moved},
			block: "next", cleared: "held",
			want: []string{"block , cleared held, orphaned true, before false", "block next, cleared , orphaned false, before true"},
		},
		{
			name: "a closed ask", closed: true, opened: true, moves: []*pmdoc.Node{moved, gone},
			cleared: "next",
			want:    []string{"block next, cleared , orphaned false, before false", "block , cleared next, orphaned false, before false"},
		},
		{
			name: "a closed ask that no event opened", closed: true, moves: []*pmdoc.Node{moved, gone},
			cleared: "next",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			insertAnchorRow(t, service, artifactID, "ask", id, markID, "beta")
			ctx := context.Background()
			if _, err := service.store.Pool.Exec(ctx, `update asks set anchor = jsonb_set(anchor, '{block_id}', '"held"') where id = $1`, id); err != nil {
				t.Fatalf("name the block of the ask's anchor: %v", err)
			}
			if row.closed {
				if _, err := service.store.Pool.Exec(ctx, `
					update asks set state = 'answered', answer = '{"selected":[],"text":"Yes.","user":"alice","at":"2026-01-01T00:00:00Z"}' where id = $1
				`, id); err != nil {
					t.Fatalf("answer the ask: %v", err)
				}
			}
			if !row.opened {
				if _, err := service.store.Pool.Exec(ctx, `delete from events where type = 'ask.opened' and payload->>'id' = $1`, id); err != nil {
					t.Fatalf("take away the event that opened the ask: %v", err)
				}
			}
			joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
				for _, tree := range row.moves {
					if err := service.refreshAnchorsOf(ctx, tx, artifactID, tree, model.Actor{Kind: "user", ID: "alice"}, anchorRefreshing{}); err != nil {
						return err
					}
				}
				return nil
			})

			var orphaned bool
			if err := service.store.Pool.QueryRow(ctx, `select (anchor->>'orphaned')::boolean from asks where id = $1`, id).Scan(&orphaned); err != nil {
				t.Fatalf("read the ask's anchor: %v", err)
			}
			if block, cleared := anchorBlockAndClear(t, service, "asks", id); block != row.block || cleared != row.cleared || orphaned {
				t.Errorf("the ask's row names the block %q, records cleared_block_id %q and reads orphaned %t, want %q, %q and no orphan",
					block, cleared, orphaned, row.block, row.cleared)
			}
			rows, err := service.store.Pool.Query(ctx, `
				select format('block %s, cleared %s, orphaned %s, before %s',
					payload->'anchor'->>'block_id', payload->>'cleared_block_id',
					(payload->'anchor'->>'orphaned')::boolean::text, (payload->>'orphaned_before')::boolean::text)
				from events where type = 'ask.anchor_refreshed' and payload->>'id' = $1 order by id
			`, id)
			if err != nil {
				t.Fatalf("read the ask's refreshes: %v", err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the ask's refreshes: %v", err)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("the events of the ask's refreshes read %q, want %q: each the anchor that its own move left", got, row.want)
			}
		})
	}
}
