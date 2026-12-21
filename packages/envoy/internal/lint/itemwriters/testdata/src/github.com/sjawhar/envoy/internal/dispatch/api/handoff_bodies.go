package api

import (
	"fmt"
	"regexp"
	"time"
)

// readHandoffBodies is the plant: a delete of a comment beside the read, in a function the
// census does not name.
func readHandoffBodies(exec func(string, ...any), key string) {
	exec("select body from handoffs where issue_key = $1", key) // allowed: a read
	exec("delete from comments where id = $1", key)             // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go readHandoffBodies writes an item row, or a table the rule cannot read, and is on no census entry \(itemwriters\.ItemRowWriters\): "delete from comments where id = \$1"\. Every writer of a comment, a message, an ask or one of their block-state rows takes that item's owner lock first`
}

// purgeComment is a statement declared outside any function, which is no writer; the function
// that runs it is.
const purgeComment = "DELETE FROM comments WHERE id = $1" // allowed: a declaration outside any function is no writer

func purge(exec func(string, ...any)) {
	exec(purgeComment) // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go purge writes an item row.*"delete from comments where id = \$1"`
}

// cteWrite writes an ask in a data-modifying common table expression.
func cteWrite(exec func(string, ...any)) {
	exec(`with gone as (delete from asks where id = $1 returning id) select count(*) from gone`) // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go cteWrite writes an item row`
}

// owe writes the block-state row of an ask, of a message and of a comment alone, each an item row.
func owe(exec func(string, ...any)) {
	exec(`update ask_block_state set owed_at = now() where ask_id = $1`) // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go owe writes an item row.*"update ask_block_state set owed_at = now\(\) where ask_id = \$1"`
	exec(`delete from message_block_state where message_id = $1`)        // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go owe writes an item row.*"delete from message_block_state where message_id = \$1"`
	exec(`insert into comment_block_state (comment_id) values ($1)`)     // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go owe writes an item row.*"insert into comment_block_state`
}

// formattedWrite writes tables a format verb fills, which the rule cannot read.
func formattedWrite(exec func(string, ...any), table string, took time.Duration) error {
	exec(fmt.Sprintf("update %s as target set body = $2 where id = $1", table)) // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go formattedWrite writes an item row, or a table the rule cannot read`
	exec(fmt.Sprintf("insert into %q (id) values ($1)", table))                 // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go formattedWrite writes an item row, or a table the rule cannot read`
	return fmt.Errorf("the room took the update %s ago", took)                  // allowed: an update with no set after its verb is a message, not a write
}

// unspelledWrite writes tables a runtime value fills, which leave no table word in the folded
// statement, and labels a batch the same way, which is read beside them.
func unspelledWrite(exec func(string, ...any), label func(string), table string) {
	exec("update " + table + " set owed_at = now() where id = $1") // want `^itemwriters: internal/dispatch/api/handoff_bodies\.go unspelledWrite writes an item row, or a table the rule cannot read, and is on no census entry \(itemwriters\.ItemRowWriters\): "update <a table the rule cannot read>"`
	exec("delete from " + table + " where id = $1")                // want `^itemwriters: .* unspelledWrite writes an item row.*"delete from <a table the rule cannot read>"`
	label("update " + table + " anchor")                           // want `^itemwriters: .* unspelledWrite writes an item row.*"update <a table the rule cannot read>"`
}

// others writes and reads rows of other tables.
func others(exec func(string, ...any)) {
	exec("insert into comment_deliveries (comment_id) values ($1)") // allowed: another table
	exec("update comments_archive set body = '' where id = $1")     // allowed: another table whose name starts the same way
	exec("select body from comments where id = $1")                 // allowed: a read
}

// itemRowWritePattern returns the rule's own pattern, its words apart by \s+.
func itemRowWritePattern() *regexp.Regexp {
	return regexp.MustCompile(`\b(?:insert\s+into|update|delete\s+from)\s+(?:comments|asks)\b`) // allowed: the pattern folds to no write of an item row
}
