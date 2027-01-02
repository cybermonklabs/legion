package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func formsOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	return queuedRows(t, q, RefsFormsOwed)
}

func decisionsFormsOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	return queuedRows(t, q, RefsDecisionsFormsOwed)
}

func decisionsFormsSeedOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	return queuedRows(t, q, RefsDecisionsFormsSeedOwed)
}

func storeFormsOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	return queuedRows(t, q, RefsStoreFormsOwed)
}

func resultFormsOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	return queuedRows(t, q, RefsResultFormsOwed)
}

// oneSourceOwed is formsOwed of the one source queue.
func oneSourceOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	return queuedRows(t, q, RefsOneSourceOwed)
}

// oneSourceSeedOwed is formsOwed of the one source queue's bootstrap half.
func oneSourceSeedOwed(t *testing.T, q store.Queryer) []string {
	t.Helper()
	return queuedRows(t, q, RefsOneSourceSeedOwed)
}

// queuedRows answers what queue owes an index. The marks for the windows alone are another pass's.
func queuedRows(t *testing.T, q store.Queryer, queue OwedQueue) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select kind || ' ' || id::text from `+queue.table+` where kind not in ('comment_windows', 'ask_windows') order by kind, id`)
	if err != nil {
		t.Fatalf("read %s: %v", queue.table, err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan %s: %v", queue.table, err)
	}
	return owed
}

func requireNoRelayedFormsOwed(t *testing.T, q store.Queryer, when string) {
	t.Helper()
	if owed := storeFormsOwed(t, q); len(owed) != 0 {
		t.Fatalf("the store forms queue holds %v %s, want it empty: the row the forms queue's settle relays is left by a delete that is not a statement after it", owed, when)
	}
	if owed := resultFormsOwed(t, q); len(owed) != 0 {
		t.Fatalf("the result forms queue holds %v %s, want it empty: the row the forms queue's settle relays is left by a delete that is not a statement after it", owed, when)
	}
	if owed := oneSourceOwed(t, q); len(owed) != 0 {
		t.Fatalf("the one source queue holds %v %s, want it empty: the row the forms queue's settle relays is left by a delete that is not a statement after it", owed, when)
	}
	if owed := oneSourceSeedOwed(t, q); len(owed) != 0 {
		t.Fatalf("the one source queue's bootstrap half holds %v %s, want it empty", owed, when)
	}
	if owed := decisionsFormsOwed(t, q); len(owed) != 0 {
		t.Fatalf("the decisions forms queue holds %v %s, want it empty: the row the forms queue's settle relays is left by a delete that is not a statement after it", owed, when)
	}
	if owed := decisionsFormsSeedOwed(t, q); len(owed) != 0 {
		t.Fatalf("the decisions forms queue's bootstrap half holds %v %s, want it empty", owed, when)
	}
}

func formsOwedFixture(t *testing.T) pgx.Tx {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	insertSecondIssue(t, tx)
	return tx
}

func execAll(t *testing.T, tx pgx.Tx, args []any, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := tx.Exec(context.Background(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func execAsTheReleaseBefore(t *testing.T, tx pgx.Tx, args []any, statements ...string) {
	t.Helper()
	execAll(t, tx, nil, `select set_config('dispatch.text_links_queued', '', true)`)
	execAll(t, tx, args, statements...)
	execAll(t, tx, nil, `set constraints all immediate`, `set constraints all deferred`, `select set_config('dispatch.text_links_queued', '', true)`)
}

func drainOwedFrom(t *testing.T, tx pgx.Tx, queue OwedQueue, kind, id string) {
	t.Helper()
	ctx := context.Background()
	listed, err := ListOwed(ctx, tx, queue, 10)
	if err != nil || len(listed) != 1 || listed[0].Kind != kind || listed[0].ID != id || listed[0].Queue != queue {
		t.Fatalf("list what %s owes = %#v (%v), want the %s alone, of that queue", queue.Table(), listed, err, kind)
	}
	if indexed, err := ReindexOwed(ctx, tx.Begin, listed[0], testOrigins); err != nil || !indexed {
		t.Fatalf("re-index the %s = %v (%v), want it indexed", kind, indexed, err)
	}
}

func settleFormsQueue(t *testing.T, q Execer) {
	t.Helper()
	for _, statement := range []string{`delete from refs_forms_owed`, `delete from refs_store_forms_owed`, `delete from refs_result_forms_owed`, `delete from refs_one_source_owed`, `delete from refs_decisions_forms_owed`} {
		if _, err := q.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func edgesFrom(t *testing.T, q store.Queryer, fromKind, fromID string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select to_kind || ' ' || to_id from refs where from_kind = $1 and from_id = $2 order by 1
	`, fromKind, fromID)
	if err != nil {
		t.Fatalf("read the edges of %s %s: %v", fromKind, fromID, err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the edges of %s %s: %v", fromKind, fromID, err)
	}
	return edges
}

func blockEdgesOf(t *testing.T, q store.Queryer, table, column, owner string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select block_id || ' ' || to_kind || ' ' || to_id from `+table+` where `+column+` = $1::uuid order by 1
	`, owner)
	if err != nil {
		t.Fatalf("read the %s rows of %s: %v", table, owner, err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the %s rows of %s: %v", table, owner, err)
	}
	return edges
}

func insertSecondIssue(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create issue CORE-2: %v", err)
	}
}

func indexDocumentVersion(t *testing.T, tx pgx.Tx, document string, number int, parts []part) {
	t.Helper()
	ctx := context.Background()
	markdown, blocks := documentOf(parts)
	versionAt := time.Date(2026, 1, 2, 3, 4, number, 0, time.UTC)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, $2, $3, $4)
	`, document, number, markdown, versionAt); err != nil {
		t.Fatalf("write version %d of %s: %v", number, document, err)
	}
	located := NewReader(ctx, tx, model.Actor{}, "artifact", document, testOrigins).Mentions(markdown)
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, document, number, versionAt, markdown, blocks, located, nil, testOrigins, TypedFacts{}); err != nil {
		t.Fatalf("index the blocks of version %d of %s: %v", number, document, err)
	}
	replaceDocumentVersion(t, tx, document, number, versionAt, located, true)
}

func replaceDocumentVersion(t *testing.T, tx pgx.Tx, document string, number int, versionAt time.Time, located []text.Located, blocksIndexed bool) {
	t.Helper()
	ctx := context.Background()
	replacement, err := PlanReplace(ctx, tx, "artifact", document, text.Refs(located), &versionAt)
	if err != nil {
		t.Fatalf("plan the references of version %d of %s: %v", number, document, err)
	}
	if blocksIndexed {
		replacement = replacement.SettlingForms()
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("index version %d of %s: %v", number, document, err)
	}
}

func writeAskText(t *testing.T, tx pgx.Tx, reader *Reader, ask model.Ask, at time.Time, questionFirst bool) {
	t.Helper()
	ctx := context.Background()
	index, err := ReadItemIndex(ctx, tx, ItemAsk, ask.ID)
	if err != nil {
		t.Fatalf("read the part index of ask %s: %v", ask.ID, err)
	}
	var held bool
	if err := tx.QueryRow(ctx, `select `+AskBlockHeldSQL("a")+` from asks a where a.id = $1::uuid`, ask.ID).Scan(&held); err != nil {
		t.Fatalf("read whether a block holds the ask: %v", err)
	}
	indexed := AskIndexedText(ask, held)
	parts, err := PlanAskParts(index, reader, ask, indexed, at)
	if err != nil {
		t.Fatalf("plan the parts of ask %s: %v", ask.ID, err)
	}
	dated := &at
	if questionFirst {
		dated = nil
	}
	question, err := PlanReplace(ctx, tx, "ask", ask.ID, text.Refs(reader.Mentions(indexed.Question)), dated)
	if err != nil {
		t.Fatalf("plan the question of ask %s: %v", ask.ID, err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if questionFirst {
			question.Queue(b)
			parts.SettlingForms().Queue(b)
			return nil
		}
		parts.Queue(b)
		question.SettlingForms().Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("index ask %s: %v", ask.ID, err)
	}
}

func TestAWriteLeavesNothingOwedInTheFormsQueue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	comment := createReferenceComment(t, tx, "CORE-1")
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the comment's own write owes %v, want the comment alone", owed)
	}

	write := func(body string) {
		t.Helper()
		indexItemAsAWriteDoes(t, tx, ItemComment, comment, body, testOrigins, time.Now())
	}
	write("The plan: dispatch://CORE-1/plan.")
	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, []string{"issue CORE-1"}) {
		t.Fatalf("the comment's edges are %v, want the tab address's issue", edges)
	}
	if edges := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment); len(edges) != 1 {
		t.Fatalf("the comment's blocks hold %v, want the tab address's edge", edges)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after the write indexed its own text, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after the write indexed its own text")
	write("Nothing cited now.")
	if edges := edgesFrom(t, tx, "comment", comment); len(edges) != 0 {
		t.Fatalf("the comment's edges are %v after an edit that cites nothing, want none", edges)
	}
	if edges := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", comment); len(edges) != 0 {
		t.Fatalf("the comment's blocks hold %v after an edit that cites nothing, want none", edges)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after a write that deleted an edge and a block's edge, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after a write that deleted an edge and a block's edge")

	document, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	for number, body := range []string{"See https://dispatch.example/issues/CORE-1/plan.", "Nothing cited now."} {
		indexDocumentVersion(t, tx, document, number+1, []part{{"b1", "paragraph", body}})
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the queue holds %v after version %d indexed its own text, want it empty", owed, number+1)
		}
		requireNoRelayedFormsOwed(t, tx, fmt.Sprintf("after version %d indexed its own text", number+1))
	}
	if edges := blockEdgesOf(t, tx, "block_refs", "artifact_id", document); len(edges) != 0 {
		t.Fatalf("the document's blocks hold %v after a version that cites nothing, want none", edges)
	}

	insertReference(t, tx, "comment", comment, "issue", "CORE-1")
	insertReference(t, tx, "artifact", document, "issue", "CORE-1")
	if _, err := tx.Exec(ctx, `delete from refs where from_id = any($1)`, []string{comment, document}); err != nil {
		t.Fatalf("delete the edges as an older build's re-index does: %v", err)
	}
	if owed, want := formsOwed(t, tx), []string{"artifact " + document, "comment " + comment}; !slices.Equal(owed, want) {
		t.Fatalf("after a bare delete the queue holds %v, want %v", owed, want)
	}
	requireNoRelayedFormsOwed(t, tx, "after a bare delete of edges, which a trigger on refs owes the forms queue alone")
}

func TestAVersionThatLeavesItsBlocksToTheBlockIndexStaysOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	document, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	const markdown = "See dispatch://CORE-1/plan."
	versionAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, 1, $2, $3)
	`, document, markdown, versionAt); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	located := NewReader(ctx, tx, model.Actor{}, "artifact", document, testOrigins).Mentions(markdown)

	replaceDocumentVersion(t, tx, document, 1, versionAt, located, false)

	if edges := edgesFrom(t, tx, "artifact", document); !slices.Equal(edges, []string{"issue CORE-1"}) {
		t.Fatalf("the document's edges are %v, want the tab address's issue", edges)
	}
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"artifact " + document}) {
		t.Fatalf("the queue holds %v after a version that left its blocks to the block index, want the document owed", owed)
	}
}

func TestAnOlderBuildsAnswerLeavesTheAskOwed(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ctx := context.Background()
	insertSecondIssue(t, tx)
	ask := insertAsk(t, tx, "CORE-1", "Which tab holds it?",
		model.AskOption{Label: "dispatch://CORE-2/plan"}, model.AskOption{Label: "Neither"})
	writeAskText(t, tx, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, time.Now(), true)
	cite := Target{Kind: "issue", ID: "CORE-2"}
	if got := askPartTargets(t, tx, ask.ID); !slices.Equal(got, []Target{cite}) {
		t.Fatalf("the ask's parts link %v, want the option's tab address", got)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after this build wrote the ask, want it empty", owed)
	}

	writeAskAnswer(t, tx, &ask, "bob", []string{"dispatch://CORE-2/plan"}, "")
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"ask " + ask.ID}) {
		t.Fatalf("after an older build's answer wrote the ask's row the queue holds %v, want the ask owed", owed)
	}
	execAsTheReleaseBefore(t, tx, []any{ask.ID}, `delete from ask_block_refs where ask_id = $1::uuid`)

	listed, err := ListOwed(ctx, tx, RefsFormsOwed, 10)
	if err != nil || len(listed) != 1 || listed[0].ID != ask.ID {
		t.Fatalf("list what the forms queue owes = %#v (%v), want the ask", listed, err)
	}
	if indexed, err := ReindexOwed(ctx, tx.Begin, listed[0], testOrigins); err != nil || !indexed {
		t.Fatalf("drain the ask = %v (%v), want it indexed", indexed, err)
	}
	if got := askPartTargets(t, tx, ask.ID); !slices.Equal(got, []Target{cite, cite}) {
		t.Fatalf("after the drain the ask's parts link %v, want the option's and the answer's tab address", got)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after the drain, want it empty", owed)
	}

	writeAskOptions(t, tx, &ask, append(ask.Options, model.AskOption{Label: "dispatch://CORE-2/verification"})...)
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"ask " + ask.ID}) {
		t.Fatalf("after an older build's edit of the options alone the queue holds %v, want the ask owed", owed)
	}
}

// A forms drain must index a present ask's parts regardless of whether its document holds its
// block. An unheld ask indexes the option and the answer; a held ask indexes only the answer.
// Treating the block-held result as the row-exists result skips the unheld ask's parts.
func TestFormsDrainIndexesPartsOfBothHeldAndUnheldAsks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held bool
		want []Target
	}{
		{"unheld", false, []Target{{Kind: "issue", ID: "ACME-1"}, {Kind: "issue", ID: "CORE-2"}}},
		{"held control", true, []Target{{Kind: "issue", ID: "ACME-1"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx := askPartFixture(t)
			insertSecondIssue(t, tx)
			createReferenceProject(t, tx, "ACME")
			createReferenceIssue(t, tx, "ACME-1", "ACME")
			ask := insertAsk(t, tx, "CORE-1", "Which tab?", model.AskOption{Label: "dispatch://CORE-2/plan"})
			if row.held {
				document, refKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "notes")
				execAll(t, tx, []any{document, refKey + "#q1"}, `
					insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
					values ($1::uuid, 'q1', $2, 'ask', '', 'Which tab?', 1, now())`)
				execAll(t, tx, []any{ask.ID, document}, `
					update asks set block_id = 'q1', block_artifact_id = $2::uuid where id = $1::uuid`)
			}
			writeAskAnswer(t, tx, &ask, "bob", nil, "dispatch://ACME-1/plan")
			settleFormsQueue(t, tx)
			execAll(t, tx, []any{ask.ID}, `insert into refs_forms_owed (kind, id) values ('ask', $1::uuid)`)
			drainOwedFrom(t, tx, RefsFormsOwed, "ask", ask.ID)
			got := askPartTargets(t, tx, ask.ID)
			slices.SortFunc(got, func(a, b Target) int { return strings.Compare(a.ID, b.ID) })
			if !slices.Equal(got, row.want) {
				t.Fatalf("parts after forms drain = %v, want %v", got, row.want)
			}
			if owed := formsOwed(t, tx); len(owed) != 0 {
				t.Fatalf("forms queue after indexing = %v, want empty", owed)
			}
		})
	}
}

func TestABareDeleteFromEachBlockTableLeavesItsOwnerOwed(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ctx := context.Background()
	document, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "spec")
	indexDocumentVersion(t, tx, document, 1, []part{{"b1", "paragraph", "See dispatch://CORE-1/plan."}})
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", "See dispatch://CORE-1/plan.")
	message := insertIndexedItem(t, tx, ItemMessage, "CORE-1", "See dispatch://CORE-1/plan.")
	ask := insertAsk(t, tx, "CORE-1", "Is dispatch://CORE-1/plan right?", model.AskOption{Label: "Yes"})
	writeAskText(t, tx, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, time.Now(), true)
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after this build indexed every owner, want it empty", owed)
	}

	for _, owner := range []struct {
		table, column, kind, id string
	}{
		{"block_refs", "artifact_id", "artifact", document},
		{"comment_block_refs", "comment_id", "comment", comment},
		{"message_block_refs", "message_id", "message", message},
		{"ask_block_refs", "ask_id", "ask", ask.ID},
	} {
		if edges := blockEdgesOf(t, tx, owner.table, owner.column, owner.id); len(edges) != 1 {
			t.Fatalf("%s holds %v for the %s, want its one edge", owner.table, edges, owner.kind)
		}
		if _, err := tx.Exec(ctx, `delete from `+owner.table+` where `+owner.column+` = $1::uuid and to_id = 'CORE-9'`, owner.id); err != nil {
			t.Fatalf("delete nothing from %s: %v", owner.table, err)
		}
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("a delete from %s that removed nothing owes %v, want nothing", owner.table, owed)
		}
		if _, err := tx.Exec(ctx, `delete from `+owner.table+` where `+owner.column+` = $1::uuid`, owner.id); err != nil {
			t.Fatalf("delete the %s's edges from %s as an older build's re-index does: %v", owner.kind, owner.table, err)
		}
		want := []string{owner.kind + " " + owner.id}
		if owed := formsOwed(t, tx); !slices.Equal(owed, want) {
			t.Fatalf("after a bare delete from %s the queue holds %v, want %v owed", owner.table, owed, want)
		}
		settleFormsQueue(t, tx)
	}

	reply := insertIndexedItem(t, tx, ItemComment, "CORE-1", "Again: dispatch://CORE-1/plan.")
	settleFormsQueue(t, tx)
	if _, err := tx.Exec(ctx, `delete from comments where id = $1::uuid`, reply); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}
	if edges := blockEdgesOf(t, tx, "comment_block_refs", "comment_id", reply); len(edges) != 0 {
		t.Fatalf("the deleted comment's block edges %v outlived it", edges)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the delete its owner's delete cascaded to owes %v, want nothing", owed)
	}
}

func TestThisBuildsAskWritesSettleAfterTheirParts(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ctx := context.Background()
	insertSecondIssue(t, tx)
	ask := insertAsk(t, tx, "CORE-1", "Is dispatch://CORE-2/plan right?",
		model.AskOption{Label: "dispatch://CORE-2/plan"}, model.AskOption{Label: "No"})
	writeAskText(t, tx, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, time.Now(), true)
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after the ask's first write, want it empty", owed)
	}

	writeAskOptions(t, tx, &ask, model.AskOption{Label: "No"})
	writeAskText(t, tx, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, time.Now(), true)
	cite := Target{Kind: "issue", ID: "CORE-2"}
	if got := askPartTargets(t, tx, ask.ID); !slices.Equal(got, []Target{cite}) {
		t.Fatalf("after the edit the ask's parts link %v, want the question's alone", got)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after an edit whose parts dropped an edge, want it empty", owed)
	}

	execAsTheReleaseBefore(t, tx, []any{ask.ID}, `insert into refs (from_kind, from_id, to_kind, to_id) values ('ask', $1, 'issue', 'CORE-9')`)
	writeAskAnswer(t, tx, &ask, "bob", []string{"No"}, "See dispatch://CORE-2/verification.")
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"ask " + ask.ID}) {
		t.Fatalf("the answer's row write owes %v, want the ask", owed)
	}
	writeAskText(t, tx, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, ask.Answer.At, false)
	if edges := edgesFrom(t, tx, "ask", ask.ID); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("after the answer the ask's edges are %v, want its question's alone", edges)
	}
	if got := askPartTargets(t, tx, ask.ID); !slices.Equal(got, []Target{cite, cite}) {
		t.Fatalf("after the answer the ask's parts link %v, want the question's and the answer's", got)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after this build's answer, want it empty", owed)
	}

	execAsTheReleaseBefore(t, tx, []any{ask.ID},
		`delete from refs where from_kind = 'ask' and from_id = $1`,
		`delete from ask_block_refs where ask_id = $1::uuid`,
		`insert into refs_forms_owed (kind, id) values ('ask', $1::uuid) on conflict do nothing`)
	if indexed, err := reindexFormsOwed(ctx, tx, ItemAsk, ask.ID); err != nil || !indexed {
		t.Fatalf("block-index the owed ask = %v (%v), want it indexed", indexed, err)
	}
	if edges := edgesFrom(t, tx, "ask", ask.ID); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Fatalf("after the block index the ask's edges are %v, want its question's", edges)
	}
	if got := askPartTargets(t, tx, ask.ID); !slices.Equal(got, []Target{cite, cite}) {
		t.Fatalf("after the block index the ask's parts link %v, want the question's and the answer's", got)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the queue holds %v after this build's block index of the ask, want it empty", owed)
	}
}

func TestTheFormsQueueDrainReindexesWithThisBuildsGrammar(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	raw := func(body string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
			returning id::text
		`, body).Scan(&id); err != nil {
			t.Fatalf("write the comment %q: %v", body, err)
		}
		return id
	}
	comment := raw("The plan: dispatch://CORE-1/plan.")
	listed, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
	if err != nil {
		t.Fatalf("list what the forms queue owes: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != comment || listed[0].Queue != RefsFormsOwed {
		t.Fatalf("owed = %#v, want the comment alone, of the forms queue", listed)
	}

	if indexed, err := ReindexOwed(ctx, database.Pool.Begin, listed[0], testOrigins); err != nil || !indexed {
		t.Fatalf("re-index the comment = %v (%v), want it indexed", indexed, err)
	}

	if edges := edgesFrom(t, database.Pool, "comment", comment); !slices.Equal(edges, []string{"issue CORE-1"}) {
		t.Fatalf("the comment's edges are %v, want the tab address's issue", edges)
	}
	if owed := formsOwed(t, database.Pool); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after the re-index, want it empty", owed)
	}
	if owed := owedRows(t, database.Pool); len(owed) != 0 {
		t.Fatalf("the whole grammar's queue holds %v after the re-index, want it settled with the forms queue", owed)
	}

	moved := raw("The verification tab: dispatch://CORE-1/verification.")
	listed, err = ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list what the forms queue owes = %#v (%v), want the second comment", listed, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update refs_forms_owed set enqueued_at = enqueued_at + interval '1 second' where kind = 'comment' and id = $1
	`, moved); err != nil {
		t.Fatalf("move the comment's enqueued_at: %v", err)
	}
	if indexed, err := ReindexOwed(ctx, database.Pool.Begin, listed[0], testOrigins); err != nil || indexed {
		t.Fatalf("re-index a comment a write moved = %v (%v), want it left owed", indexed, err)
	}
	if owed := formsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + moved}) {
		t.Fatalf("the forms queue holds %v, want the moved comment still owed", owed)
	}
	if edges := edgesFrom(t, database.Pool, "comment", moved); len(edges) != 0 {
		t.Fatalf("the drain wrote %v from text it left owed, want nothing", edges)
	}
}

func TestTheFormsQueueListsPastACursor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	var comments []string
	for index := range 3 {
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Text.')
			returning id::text
		`).Scan(&id); err != nil {
			t.Fatalf("write comment %d: %v", index, err)
		}
		comments = append(comments, id)
	}
	whole, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
	if err != nil || len(whole) != 3 {
		t.Fatalf("list the whole queue = %#v (%v), want the three comments", whole, err)
	}
	for index := 1; index < len(whole); index++ {
		if !whole[index-1].Before(whole[index]) {
			t.Fatalf("row %d (%#v) does not sort before row %d (%#v) as the queue lists them", index-1, whole[index-1], index, whole[index])
		}
	}

	past, err := ListOwedAfter(ctx, database.Pool, RefsFormsOwed, whole[0], 10)
	if err != nil {
		t.Fatalf("list past the first row: %v", err)
	}
	if !slices.Equal(past, whole[1:]) {
		t.Fatalf("listed past the first row %#v, want %#v", past, whole[1:])
	}
	if last, err := ListOwedAfter(ctx, database.Pool, RefsFormsOwed, whole[2], 10); err != nil || len(last) != 0 {
		t.Fatalf("listed past the last row %#v (%v), want nothing", last, err)
	}
}

func TestTheFormsQueueDrainOfAGoneSourceLeavesNothingOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'See CORE-1.')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-1');
	`, comment); err != nil {
		t.Fatalf("write the comment's edge: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from comments where id = $1`, comment); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}
	listed, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
	if err != nil || len(listed) != 1 || listed[0].ID != comment {
		t.Fatalf("list what the forms queue owes = %#v (%v), want the gone comment", listed, err)
	}

	if indexed, err := ReindexOwed(ctx, database.Pool.Begin, listed[0], testOrigins); err != nil || !indexed {
		t.Fatalf("drain the gone comment = %v (%v), want it drained", indexed, err)
	}

	if edges := edgesFrom(t, database.Pool, "comment", comment); len(edges) != 0 {
		t.Fatalf("the gone comment keeps edges %v, want none", edges)
	}
	if owed := formsOwed(t, database.Pool); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after the drain deleted a gone source's edges, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, database.Pool, "after the drain deleted a gone source's edges")
}

func TestRebuildRefsLeavesEachSourceOwedUntilThisBuildsBlockIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	var comment, gone string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'The plan: dispatch://CORE-1/plan.')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&gone); err != nil {
		t.Fatalf("draw a uuid: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values
			('comment', $1, 'issue', 'CORE-9'),
			('comment', $2, 'issue', 'CORE-1')
	`, comment, gone); err != nil {
		t.Fatalf("write a stale edge and an orphan: %v", err)
	}
	// The rows an older build relayed to the result, store, one source and decisions forms queues
	// before its sources went, and the seeds' for a source removed since, are settled by the sweep
	// too, and the comment's, whose source stands, are not.
	for _, queue := range []string{"refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed", "refs_one_source_seed_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed"} {
		if _, err := database.Pool.Exec(ctx, `
			insert into `+queue+` (kind, id) values ('comment', $1::uuid), ('comment', $2::uuid)
		`, comment, gone); err != nil {
			t.Fatalf("owe %s the comment and the gone source: %v", queue, err)
		}
	}

	report, err := RebuildAll(ctx, database.Pool, testOrigins)
	if err != nil {
		t.Fatalf("rebuild-refs: %v", err)
	}

	if report.Comments != 1 || report.Orphans != 1 {
		t.Fatalf("rebuild = %#v, want the comment re-indexed and the orphan swept", report)
	}
	if edges := edgesFrom(t, database.Pool, "comment", comment); !slices.Equal(edges, []string{"issue CORE-1"}) {
		t.Fatalf("the comment's edges are %v after rebuild-refs, want the tab address's issue alone", edges)
	}
	if owed := formsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the forms queue holds %v after rebuild-refs, want the comment, whose blocks wait for the block index, and nothing gone", owed)
	}
	if owed := storeFormsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the store forms queue holds %v after rebuild-refs, want the comment alone: the sweep settles what a gone source holds, and the rebuild settles nothing of it for a source it re-indexes", owed)
	}
	if owed := resultFormsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the result forms queue holds %v after rebuild-refs, want the comment alone: the sweep settles what a gone source holds, and the rebuild settles nothing of it for a source it re-indexes", owed)
	}
	if owed := oneSourceOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the one source queue holds %v after rebuild-refs, want the comment alone: the sweep settles what a gone source holds, and the rebuild settles nothing of it for a source it re-indexes", owed)
	}
	if owed := oneSourceSeedOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the bootstrap one source queue holds %v after rebuild-refs, want the comment alone, as the live one does", owed)
	}
	if owed := decisionsFormsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the decisions forms queue holds %v after rebuild-refs, want the comment alone: the sweep settles what a gone source holds, and the rebuild settles nothing of it for a source it re-indexes", owed)
	}
	if owed := decisionsFormsSeedOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the bootstrap decisions queue holds %v after rebuild-refs, want the comment alone, as the live one does", owed)
	}

	if indexed, err := reindexFormsOwed(ctx, database.Pool, ItemComment, comment); err != nil || !indexed {
		t.Fatalf("block-index the comment = %v (%v), want it indexed", indexed, err)
	}
	if edges := blockEdgesOf(t, database.Pool, "comment_block_refs", "comment_id", comment); len(edges) != 1 {
		t.Fatalf("the comment's blocks hold %v after this build's block index, want the tab address's edge", edges)
	}
	if owed := formsOwed(t, database.Pool); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's block index of the comment, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, database.Pool, "after this build's block index of the comment")
}

func TestRebuildRefsKeepsTheScopesItOwesUntilEveryItemIsMarked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'A comment.');
		insert into refs_grammar_owed (kind, id) values ('scope', gen_random_uuid());
		create function refuse_the_mark() returns trigger language plpgsql as $$
		begin
			raise exception 'the mark loses a deadlock' using errcode = 'deadlock_detected';
		end $$;
		insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?');
		create trigger refuse_the_mark before insert on refs_forms_owed for each row when (new.kind = 'ask') execute function refuse_the_mark();
	`); err != nil {
		t.Fatalf("owe a scope and refuse the last mark: %v", err)
	}
	scopes := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from refs_grammar_owed where kind = 'scope'`).Scan(&count); err != nil {
			t.Fatalf("count the scopes owed: %v", err)
		}
		return count
	}

	if _, err := RebuildAll(ctx, database.Pool, testOrigins); err == nil {
		t.Fatal("rebuild-refs passes although its last mark fails")
	}
	if got := scopes(); got != 1 {
		t.Fatalf("%d scopes are owed after a rebuild whose last mark failed, want the 1 that no mark replaces", got)
	}

	if _, err := database.Pool.Exec(ctx, `drop trigger refuse_the_mark on refs_forms_owed`); err != nil {
		t.Fatalf("let the mark pass: %v", err)
	}
	if _, err := RebuildAll(ctx, database.Pool, testOrigins); err != nil {
		t.Fatalf("rebuild-refs: %v", err)
	}
	if got := scopes(); got != 0 {
		t.Fatalf("%d scopes are owed after a whole rebuild, want none", got)
	}
}

func reindexFormsOwed(ctx context.Context, q interface {
	store.Queryer
	Begin(ctx context.Context) (pgx.Tx, error)
}, kind ItemKind, id string) (bool, error) {
	source := Owed{Queue: RefsFormsOwed, Kind: string(kind), ID: id}
	if err := q.QueryRow(ctx, `select enqueued_at from refs_forms_owed where kind = $1 and id = $2::uuid`, source.Kind, id).Scan(&source.EnqueuedAt); err != nil {
		return false, err
	}
	return ReindexOwed(ctx, q.Begin, source, testOrigins)
}
