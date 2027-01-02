//go:build testhooks

package store

import (
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// commentCopyTables are the server's own record of how far the copy of the messages, and what follows it, has come.
var commentCopyTables = []string{"comment_block_texts_owed", "comment_parties_cursor", "moved_posts_copy"}

func beforeCommentActs(classes RowSecurityList) RowSecurityList {
	earlier := cloneRowSecurityClasses(classes)
	events := earlier["events"]
	events.EveryProjectWhen = eventsOfEveryProject(judgedBeforeCommentActs(), slices.Concat(ownerlessEventTypes, directPostEventTypes))
	for index, target := range events.Targets {
		if target.Table == "comment_deliveries" {
			events.Targets[index].On = commentDeliveryOf("t.type = 'comment.delivery'").On
		}
	}
	earlier["events"] = events
	for _, name := range commentActTables {
		earlier[name] = RowSecurityTable{Class: RowSecurityOpen, Surface: "content"}
	}
	return earlier
}

func beforeCommentWritten(classes RowSecurityList) RowSecurityList {
	earlier := cloneRowSecurityClasses(classes)
	acts := withoutCommentWritten(commentActTypes)
	events := earlier["events"]
	events.Targets = slices.Clone(events.Targets)
	for index, target := range events.Targets {
		if target.Table == "comment_deliveries" {
			events.Targets[index].On = commentDeliveryOf("t.type in (" + QuoteLiterals(slices.Concat([]string{"comment.delivery"}, acts)) + ")").On
		}
	}
	events.EveryProjectWhen = eventsOfEveryProject(withoutCommentWritten(judgedEventTypes), slices.Concat(ownerlessEventTypes, directPostEventTypes, acts))
	earlier["events"] = events
	return earlier
}

func withoutCommentWritten(types []string) []string {
	return slices.DeleteFunc(slices.Clone(types), func(kind string) bool { return kind == commentWrittenType })
}

func contentBeforeCommentWritten() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeCommentWritten(leftThrough(RowSecurityClasses, commentWrittenEventsMigration)))))
}

func contentBeforeCommentActs() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeCommentActs(leftThrough(RowSecurityClasses, "")))))
}

const commentActTablesHead = `-- 20270102002800_comment_act_tables.up.sql: what became of a comment is for who reads the comment.
-- Three tables say it: somebody took the comment, it was sent under a key, a person put its thread away. Each row stores the
-- keys of its comment. An event of an agent that took a comment, or gave it back, takes the keys of the comment and of that
-- delivery. Any other type that no rule names is for readers of every project alone.
-- Three more tables are the server's record of the copy of the messages. No request reads or writes them. They hold ids, and
-- a sum of the text of each block: the sum of a short text can be guessed.
-- The six tables are locked at once or not at all. No row is read or written: a row from before gets its keys from its next
-- write or from the key fill. Replacing the stamp of events, and the function by which a comment passes its keys on, locks
-- neither table.
`

// RowSecurityCommentActTablesSQL renders the columns and the stamps of commentActTables, the stamp of events with
// commentActTypes in it, and the policies of commentActTables and commentCopyTables.
func RowSecurityCommentActTablesSQL() (string, error) {
	classes := contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeCommentWritten(leftThrough(RowSecurityClasses, "20270102002800_comment_act_tables")))))
	changed, err := changedStatements(contentBeforeCommentActs(), classes)
	if err != nil {
		return "", err
	}
	var columns, grants, policies strings.Builder
	for _, name := range commentActTables {
		relation := pgx.Identifier{"public", name}.Sanitize()
		var added, readable []string
		for _, column := range rowSecurityStoredColumns(classes, name) {
			quoted := pgx.Identifier{column.Name}.Sanitize()
			added, readable = append(added, "add column "+quoted+" "+column.Type), append(readable, quoted)
		}
		columns.WriteString("alter table " + relation + " " + strings.Join(added, ", ") + ";\n")
		grants.WriteString("    grant select (" + strings.Join(readable, ", ") + ") on " + relation + " to dispatch_reader;\n")
	}
	tables := slices.Concat(commentActTables, commentCopyTables)
	for _, name := range tables {
		policy, err := rowSecurityPolicySQL(withMessages(RowSecurityClasses), name)
		if err != nil {
			return "", err
		}
		policies.WriteString(policy)
	}
	return commentActTablesHead + "set local lock_timeout = '500ms';\n" + lockAtOnce("access exclusive", tables) +
		columns.String() + readerColumnGrantsSQL(grants.String()) + changed + policies.String(), nil
}

const commentWrittenEventsMigration = "20270102133120_comment_written_event_keys"

const commentWrittenEventsHead = "-- " + commentWrittenEventsMigration + ".up.sql: a session's write receipt of a comment is for who reads the comment.\n" +
	"-- The event comment.written takes the keys of its comment and of that delivery, as comment.accepted does.\n" +
	"-- This replaces the stamp function and takes no locks on tables.\n"

// RowSecurityCommentWrittenSQL renders the stamp of events with comment.written among commentActTypes.
func RowSecurityCommentWrittenSQL() (string, error) {
	return eventsStampSQL(commentWrittenEventsHead, contentLeftThrough(RowSecurityClasses, commentWrittenEventsMigration))
}

// RowSecurityCommentWrittenDownSQL restores the stamp of events as 20270102002800_comment_act_tables made it.
func RowSecurityCommentWrittenDownSQL() (string, error) {
	const head = "-- Restores events_row_security_stamp as 20270102002800_comment_act_tables.up.sql made it.\n" +
		"-- Run it only once no process serves a build that writes comment.written.\n"
	return eventsStampSQL(head, contentBeforeCommentWritten())
}
