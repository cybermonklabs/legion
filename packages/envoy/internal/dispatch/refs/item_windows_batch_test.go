package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestWriteItemsWindowsWritesWhatWriteItemWindowsWrites holds the seed's batched window write to
// the per-item one: over the same items - comments under an issue and on a document, a message, an
// ask, a comment whose stored text no longer splits into the blocks its index holds, and ids that
// name nothing - WriteItemsWindows reports what WriteItemWindows reports for each, and leaves the
// same window rows (embeddings and embedding_queue), window states and block-state rows. Each path runs in a savepoint of one
// transaction that is rolled back after it, so both start from the same rows.
func TestWriteItemsWindowsWritesWhatWriteItemWindowsWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	createReferenceProject(t, tx, "WINE")
	createReferenceIssue(t, tx, "WINE-1", "WINE")
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	insertItem := func(what, query string, args ...any) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(ctx, query, args...).Scan(&id); err != nil {
			t.Fatalf("insert %s: %v", what, err)
		}
		return id
	}
	indexItem := func(kind ItemKind, id, body string) {
		t.Helper()
		if _, err := IndexItem(ctx, tx, kind, id, body, text.Origins{}, time.Now(), nil, nil); err != nil {
			t.Fatalf("index %s %s: %v", kind, id, err)
		}
	}
	const author = `{"kind":"user","id":"alice"}`
	bodies := []string{
		"The first paragraph.\n\nThe second paragraph.",
		"One paragraph on the second issue.",
		"A comment on the document.\n\n- a list item",
		"A comment whose body moves under its index.",
	}
	issueComment := insertItem("the issue's comment",
		`insert into comments (issue_key, author, body) values ('WIND-1', $1, $2) returning id::text`, author, bodies[0])
	secondIssueComment := insertItem("the second issue's comment",
		`insert into comments (issue_key, author, body) values ('WINE-1', $1, $2) returning id::text`, author, bodies[1])
	documentComment := insertItem("the document's comment",
		`insert into comments (artifact_id, author, body) values ($1::uuid, $2, $3) returning id::text`, artifact, author, bodies[2])
	moved := insertItem("the moved comment",
		`insert into comments (issue_key, author, body) values ('WIND-1', $1, $2) returning id::text`, author, bodies[3])
	sameIssueComment := insertItem("a second comment on the issue",
		`insert into comments (issue_key, author, body) values ('WIND-1', $1, $2) returning id::text`, author, bodies[1])
	for _, comment := range []struct{ id, body string }{
		{issueComment, bodies[0]}, {secondIssueComment, bodies[1]}, {documentComment, bodies[2]},
		{moved, bodies[3]}, {sameIssueComment, bodies[1]},
	} {
		indexItem(ItemComment, comment.id, comment.body)
	}
	if _, err := tx.Exec(ctx, `update comments set body = $2 where id = $1::uuid`, moved,
		"A comment whose body moved.\n\nIts index holds one block."); err != nil {
		t.Fatalf("move the comment's body under its index: %v", err)
	}
	messageBody := "A message under the issue.\n\nWith a second paragraph."
	message := insertItem("the message",
		`insert into messages (issue_key, author, body) values ('WIND-1', $1, $2) returning id::text`, author, messageBody)
	indexItem(ItemMessage, message, messageBody)
	ask := insertAsk(t, tx, "WIND-1", "Which region?", model.AskOption{Label: "eu", Description: "for latency"})
	indexAskPartsAt(t, tx, ask, 1)
	never := "00000000-0000-0000-0000-0000000000ff"

	batches := []struct {
		kind ItemKind
		ids  []string
		want []bool
	}{
		{ItemComment, []string{issueComment, never, documentComment, moved, secondIssueComment, sameIssueComment},
			[]bool{true, false, true, false, true, true}},
		{ItemMessage, []string{message, never}, []bool{true, false}},
		{ItemAsk, []string{never, ask.ID}, []bool{false, true}},
	}

	perItem := windowWriteOutcome(t, tx, "per item", func() [][]bool {
		written := make([][]bool, len(batches))
		for index, batch := range batches {
			for _, id := range batch.ids {
				wrote, err := WriteItemWindows(ctx, tx, batch.kind, id)
				if err != nil {
					t.Fatalf("WriteItemWindows(%s %s): %v", batch.kind, id, err)
				}
				written[index] = append(written[index], wrote)
			}
		}
		return written
	})
	batched := windowWriteOutcome(t, tx, "batched", func() [][]bool {
		written := make([][]bool, len(batches))
		for index, batch := range batches {
			wrote, err := WriteItemsWindows(ctx, tx, batch.kind, batch.ids)
			if err != nil {
				t.Fatalf("WriteItemsWindows(%s %v): %v", batch.kind, batch.ids, err)
			}
			written[index] = wrote
		}
		return written
	})

	for index, batch := range batches {
		if !slices.Equal(perItem.written[index], batch.want) {
			t.Errorf("WriteItemWindows over %s %v reported %v, want %v: the fixture does not hold the cases it names",
				batch.kind, batch.ids, perItem.written[index], batch.want)
		}
		if !slices.Equal(batched.written[index], perItem.written[index]) {
			t.Errorf("WriteItemsWindows over %s %v reported %v, and WriteItemWindows %v",
				batch.kind, batch.ids, batched.written[index], perItem.written[index])
		}
	}
	if len(perItem.windows) == 0 || len(perItem.states) == 0 || len(perItem.blockStates) == 0 {
		t.Fatalf("the per-item write left %d windows, %d window states and %d block states, "+
			"so comparing with it proves nothing", len(perItem.windows), len(perItem.states), len(perItem.blockStates))
	}
	for _, table := range []struct {
		name             string
		perItem, batched []string
	}{
		{"window rows (embeddings and embedding_queue)", perItem.windows, batched.windows},
		{"embedding_window_states", perItem.states, batched.states},
		{"block state", perItem.blockStates, batched.blockStates},
	} {
		if !slices.Equal(table.perItem, table.batched) {
			t.Errorf("%s: the batched write left\n%v\nand the per-item write\n%v", table.name, table.batched, table.perItem)
		}
	}
}

// windowOutcome is what a window write reported and the rows it left, each table a sorted list
// of rows as text.
type windowOutcome struct {
	written                      [][]bool
	windows, states, blockStates []string
}

// windowWriteOutcome runs write in a savepoint of tx, reads what it left - the window rows, the
// window states and every item block-state row - and rolls back to the savepoint, so the next
// write starts from the same rows.
func windowWriteOutcome(t *testing.T, tx pgx.Tx, what string, write func() [][]bool) windowOutcome {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `savepoint window_write`); err != nil {
		t.Fatalf("%s: take the savepoint: %v", what, err)
	}
	outcome := windowOutcome{written: write()}
	read := func(query string) []string {
		t.Helper()
		rows, err := tx.Query(ctx, query)
		if err != nil {
			t.Fatalf("%s: %s: %v", what, query, err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %s: %v", what, query, err)
		}
		return values
	}
	outcome.windows = read(`
		select row_text from (
			select concat_ws(' | ', 'embeddings', kind, id, text_snapshot, content_hash, covers::text, project_key) as row_text
			from embeddings where kind in ('comment_block', 'message_block', 'ask_part')
			union all
			select concat_ws(' | ', 'embedding_queue', kind, id, text_snapshot, content_hash, covers::text, project_key,
			                 attempt_count, confirmed_failures, dead, dead_model)
			from embedding_queue where kind in ('comment_block', 'message_block', 'ask_part')
		) windows order by 1`)
	outcome.states = read(`
		select concat_ws(' | ', kind, owner_key, block_state) from embedding_window_states
		where kind in ('comment_block', 'message_block', 'ask_part') order by 1`)
	outcome.blockStates = read(`
		select row_text from (
			select concat_ws(' | ', 'comment', comment_id, revision, next_block, body_sha256, owed_at, windows_owed_at) as row_text
			from comment_block_state
			union all
			select concat_ws(' | ', 'message', message_id, body_sha256, owed_at, windows_owed_at) from message_block_state
			union all
			select concat_ws(' | ', 'ask', ask_id, revision, next_block, body_sha256, owed_at, windows_owed_at) from ask_block_state
		) states order by 1`)
	if _, err := tx.Exec(ctx, `rollback to savepoint window_write`); err != nil {
		t.Fatalf("%s: roll back to the savepoint: %v", what, err)
	}
	return outcome
}
