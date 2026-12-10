package store

import (
	"context"
	"testing"
)

// beforeItemBlockMark is the schema the leading mark's test stores its items at: the last
// migration before 20261210200400_item_block_mark_owed, which the queue's table, its two triggers
// and its seed follow.
const beforeItemBlockMark = 20261210003352

// A comment and a message stored before the leading mark's migrations whose body starts with
// U+FEFF are owed a block index by this build's split, and a body that does not start with the
// mark - none at all, or one later in the text - is owed nothing: the seed reads the two triggers'
// test. After the migrations the triggers owe every write of a body that starts with the mark,
// whichever build makes it: an insert, a direct message's among them, and an edit that gives a
// body the mark, while an edit of a marked item moves its row's enqueued_at; a write of a body
// that does not start with the mark owes nothing.
func TestTheItemBlockMarkMigrationsOweEveryBodyThatStartsWithTheMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeItemBlockMark)
	seedCoreWithADefaultAssignee(t, store)
	seedBlockIndexIssue(t, store)
	insertComment := func(body string) string {
		return insertReturningID(t, store, `
			insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
			returning id::text`, body)
	}
	insertMessage := func(body string) string {
		return insertReturningID(t, store, `
			insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"session","id":"s1"}', $1)
			returning id::text`, body)
	}
	editBody := func(table, id, body string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `update `+table+` set body = $2 where id = $1::uuid`, id, body); err != nil {
			t.Fatalf("edit the body of %s %s: %v", table, id, err)
		}
	}
	markedComment := insertComment("\ufeffA comment that opens with the mark.\n\nSecond.")
	markedMessage := insertMessage("\ufeff# A message that opens with the mark\n\nSecond.")
	plainComment := insertComment("A comment with no mark.")
	innerMessage := insertMessage("A message whose mark \ufeff stands inside its text.")

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seeded := assertOwedIn(t, store, "item_block_mark_owed",
		owedSource{"comment", markedComment},
		owedSource{"message", markedMessage})

	written := insertComment("\ufeffA comment written after the migrations.")
	insertMessage("A message written after the migrations, with no mark.")
	direct := insertReturningID(t, store, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, 'session:s1')
		returning id::text`, "\ufeffA direct message that opens with the mark.")
	editBody("comments", plainComment, "\ufeffThe comment now opens with the mark.")
	editBody("messages", innerMessage, "The message still holds no mark \ufeff first.")
	editBody("comments", markedComment, "\ufeffThe marked comment, edited.\n\nSecond.")

	owed := assertOwedIn(t, store, "item_block_mark_owed",
		owedSource{"comment", markedComment},
		owedSource{"message", markedMessage},
		owedSource{"comment", written},
		owedSource{"message", direct},
		owedSource{"comment", plainComment})
	if before, after := seeded[owedSource{"comment", markedComment}], owed[owedSource{"comment", markedComment}]; !after.After(before) {
		t.Errorf("the edit of the marked comment left its row at enqueued_at %v, want later than the seed's %v: a drain that listed the seed's time would settle a body it never read",
			after, before)
	}
	if before, after := seeded[owedSource{"message", markedMessage}], owed[owedSource{"message", markedMessage}]; !after.Equal(before) {
		t.Errorf("the marked message's row moved from %v to %v with no write of the message", before, after)
	}
}
