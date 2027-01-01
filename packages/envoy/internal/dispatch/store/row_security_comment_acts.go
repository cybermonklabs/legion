package store

import (
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const commentActKeysHead = `-- 20270101120021_comment_act_event_keys.up.sql: an event of a session that took a post, or gave it back, takes the keys of its post.
-- comment.accepted and comment.withdrawn name one comment and one delivery of it, as comment.delivery does, so they join the event
-- types that events_row_security_stamp judges, and take the second keys of that delivery.
-- An event of a type outside that list is for readers of every project. This replaces the function's body and locks no table.
`

const commentActKeysDownHead = `-- Puts back events_row_security_stamp as 20270101114857 made it: a comment.accepted or comment.withdrawn written after this
-- is for readers of every project alone. Run it only once no process serves a build that writes one.
`

const commentActKeysDownVersion = "delete from public.schema_migrations where version = 20270101120021;\n"

// commentActTypes are the events of a session that took a post, or gave it back. Each names one comment and one delivery of
// it, as comment.delivery does.
var commentActTypes = []string{"comment.accepted", "comment.withdrawn"}

// commentActTables hold what became of one comment: that somebody took it, the key that it was sent under, and who put its
// thread away. They name nothing else.
var commentActTables = []string{"comment_acceptances", "comment_send_request_keys", "user_agent_comment_thread_dismissed"}

// commentCopyTables are the server's own record of how far the copy of the messages, and what follows it, has come.
var commentCopyTables = []string{"comment_block_texts_owed", "comment_parties_cursor", "moved_posts_copy"}

// contentWithDirectPosts is what the files up to 20270101140100_direct_posts_fill install.
var contentWithDirectPosts RowSecurityList

func commentDeliveryOf(types string) RowSecurityParent {
	return rowOf("comment_deliveries", types+" and "+uuidNamed("comment_id", "t.payload ->> 'comment_id'")+
		" and p.attempt::text = t.payload ->> 'attempt' and p.target = t.payload ->> 'target'")
}

func beforeCommentActs(classes RowSecurityList) RowSecurityList {
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(withoutCommentActs(judgedEventTypes), ownerlessEventTypes)
	for index, target := range events.Targets {
		if target.Table == "comment_deliveries" {
			events.Targets[index].On = commentDeliveryOf("t.type = 'comment.delivery'").On
		}
	}
	classes["events"] = events
	return classes
}

func withoutCommentActs(types []string) []string {
	return slices.DeleteFunc(slices.Clone(types), func(kind string) bool { return slices.Contains(commentActTypes, kind) })
}

// RowSecurityCommentActsSQL replaces the stamp of events by one that judges comment.accepted and comment.withdrawn.
func RowSecurityCommentActsSQL() (string, error) {
	classes := beforeDirectPosts(RowSecurityClasses)
	judgeCommentActs(classes, ownerlessEventTypes)
	return eventsStampSQL(commentActKeysHead, classes)
}

// RowSecurityCommentActsDownSQL puts back the stamp of events that stood before.
func RowSecurityCommentActsDownSQL() (string, error) {
	stamp, err := eventsStampSQL(commentActKeysDownHead, beforeDirectPosts(RowSecurityClasses))
	return stamp + commentActKeysDownVersion, err
}

func judgeCommentActs(classes RowSecurityList, ownerless []string) {
	events := classes["events"]
	events.Targets = slices.Clone(events.Targets)
	for index, target := range events.Targets {
		if target.Table == "comment_deliveries" {
			events.Targets[index].On = commentDeliveryOf("t.type in (" + QuoteLiterals(slices.Concat([]string{"comment.delivery"}, commentActTypes)) + ")").On
		}
	}
	events.EveryProjectWhen = eventsOfEveryProject(judgedEventTypes, ownerless)
	classes["events"] = events
}

// placeCommentActs gives commentActTables the keys of their comment, and the events commentActTypes those of their comment
// and its delivery. A file older than 20270101140200_comment_act_tables renders contentWithDirectPosts or an earlier
// registry, which has the tables without a class.
func placeCommentActs(classes RowSecurityList) {
	judgeCommentActs(classes, slices.Concat(ownerlessEventTypes, directPostEventTypes, commentActTypes))
	for _, name := range commentActTables {
		table := RowSecurityTable{Class: RowSecurityLink, Parents: from{commentOf("comment_id")}, EachTarget: true, KeysOfParent: true, Surface: "content", Activated: true, onePlan: true}
		if name == "user_agent_comment_thread_dismissed" {
			table.MeetsInOneRow = "the statement takes one person's threads, and a comment gives its keys to one row of each person"
		}
		table.giveTargets(name, secondProjectsOf(table.Parents))
		classes[name] = table
	}
}

func beforeCommentActTables(classes RowSecurityList) RowSecurityList {
	earlier := withMessages(classes)
	for _, name := range commentActTables {
		earlier[name] = RowSecurityTable{Class: RowSecurityOpen, Surface: "content"}
	}
	return earlier
}

const commentActTablesHead = `-- 20270101140200_comment_act_tables.up.sql: what became of a comment is for who reads the comment.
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
	classes := contentOnlyRegistry(beforeMessagesLeft)
	changed, err := changedStatements(contentOnlyRegistry(contentWithDirectPosts), classes)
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
