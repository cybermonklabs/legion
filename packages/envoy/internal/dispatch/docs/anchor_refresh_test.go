package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// ownerLockedTrips is how many round trips the first connection to take an event owner's row lock
// since mark (a `for no key update` read of the issue, artifact or project row, which an event
// append's write phase takes (events.lockEventOwner), or the document's owner row a version
// write locks first) made from that lock statement to its transaction's commit, both included,
// and whether it was seen to commit. Every writer of an event of that owner waits for that row
// lock until the transaction ends.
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

// anchorRefreshMarks is how many open anchors each document of the test carries: one ask and the
// rest comments.
const anchorRefreshMarks = 20

// anchoredRow is one open ask or comment anchored on a mark of the test's document.
type anchoredRow struct {
	id, quote string
	// block is the block the mark lies in, which a create records on the anchor
	// (docs.Anchored.BlockID): the rows here count the round trips a refresh spends and not the
	// block ids it writes, so each is seeded with the block its mark gives it and the refresh
	// leaves that alone.
	block string
	ask   bool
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

// versionAnchorRefreshTrips writes a named version of a fresh document carrying anchorRefreshMarks
// open anchors, the first changed of which have stored quotes that no longer match their marks, and
// returns how many round trips the version's transaction made holding its owner's row lock.
// It requires what the version leaves to be what it is today: every anchor's row carries its mark's
// quote, and each changed anchor, and no other, has one refresh event of its kind, whose payload
// names that quote, at the next sequences of the issue's events.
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

// A version write refreshes every open anchor of its document against the version's tree, and
// each anchor whose quote changed is written back with an event of its own, all while the
// transaction holds its owner's row lock, which every event writer of that issue waits for
// (events/broker.go). One after another, each changed anchor costs an update, a reload of its row
// and an event append: about seven round trips under that lock for each. Written together, one
// update per table and one batch of events, the round trips the lock is held for do not grow with
// the number of anchors that changed: two changed anchors, the ask and a comment, so both tables
// are written, cost what twenty do. And what the version leaves - the rows, the events, their
// order among the issue's events - is what it was.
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

// anchorBlockAndClear is the block id a row's anchor names and the block id a refresh took off
// it (cleared_block_id), each as the stored anchor holds it: "" for a key the anchor does not
// hold or holds as null.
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

// A refresh that takes a row's block id off writes the id it took on the row itself, under
// cleared_block_id, which the block-id backfill and the reads at a cut take and no answer
// serves. The key stays where a later refresh gives the row a block again: it dates no write,
// and the backfill passes a row holding it by.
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

	// The block the mark lies in is deleted, so the refresh of that write orphans the row and
	// takes its block id off.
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

	// The mark is written again, over the text that stands now: the refresh of that write gives
	// the row the block the restored mark lies in, and the record of the clear stays.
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

	// The backfill pins a row with no block id, and this row holds one, so it passes the row by.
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

// Every path that sets an anchor's block gives the same facts the same block through the one rule
// (anchorBlockAfter), each from the record it keeps of the anchor's mark: a server write that took
// the mark out (recordRemovedMarkBlocks), a peer's update at its settlement, which keeps no record
// since the settlement does not know what the peer removed, and an upload that wrote the mark
// nowhere again, for a row already orphaned before it (uploadAnchors.keptBlock). Each row is the
// document before the write, with the mark where the anchor's row stands on b, and the document
// the write left, b standing or gone; the upload's document before it is the same one without the
// mark, and each block of the upload holding a live block's id stands in for it. The mark lay in
// the block the row holds, so an open row and a closed one take the same block.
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
			removed, err := recordRemovedMarkBlocks(nil, before, anchoredMarkSet(before), anchoredMarkSet(after))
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
			uploaded := uploadAnchors{live: live, target: after}.keptBlock(orphan, nil, map[pmdoc.MarkRef]int{}, stands,
				blocksHoldingIDs(live, map[string]struct{}{held: {}}))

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

// writeCostParagraphs is how many paragraphs the documents of the write-cost row hold, every
// second one but the last holding the whole mark of one anchored comment on the anchored document
// (writeCostComments of them), and writeCostSamples how many times each write is timed, the two
// documents in turn: a busy machine only adds to a write's time, so the shortest of each is its
// cost.
const (
	writeCostParagraphs = 6000
	writeCostComments   = writeCostParagraphs / 2
	writeCostSamples    = 3
)

// A write that changes one paragraph of a document of 6,000 paragraphs holding 3,000 anchored
// comments takes at most twice the time of the same write on the same text holding none. The
// write refreshes every anchor of its document: the refresh finds each anchor's mark, and the
// block that mark lies in, in one ordered walk of the tree, so the anchors add work in proportion
// to their count. A walk of the tree for each anchored range, 3,000 walks of 6,000 blocks, takes
// the write past the bound.
func TestAWriteBesideThousandsOfAnchoredCommentsCostsAtMostTwiceOneBesideNone(t *testing.T) {
	// Not parallel: it holds one write's wall time to at most twice another's, which the tests
	// beside it would stretch on either side.
	if raceEnabled {
		// The detector's instrumentation changes how long each write takes, so the race build
		// times nothing of the refresh; docs_norace_test runs this row in a plain build.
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

	// Each comment's row records its mark's quote and block, so every write's refresh reads all of
	// them and changes none.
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
	// Both documents are settled, so neither write carries a settlement's work the other does not.
	for _, document := range []string{plain, anchored} {
		waitForLandedAppends(t, service, document)
		service.settleRoom(document, 0)
	}
	// placed is how many of the comments read their mark found, on its own paragraph.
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

	// write changes the last paragraph, which no mark covers, from its text of round to that of the
	// next round, and answers the write's wall time.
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
