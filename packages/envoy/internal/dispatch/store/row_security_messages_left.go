package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// messageTables held the second record of a post, and the block texts that its comment still owed. The files before
// 20270101080000_message_tables_gone are rendered withMessages, which gives these tables their classes back.
var messageTables = []string{
	"comment_block_texts_owed",
	"message_block_refs", "message_block_state", "message_blocks", "message_deliveries", "message_send_request_keys", "messages", "user_agent_thread_dismissed",
}

// StepsOfMessages are the steps of the key fill that walked the message tables. This build walks none of them. The build before
// passes over one that has its done_at, and once the tables are gone over one that has its started_at too.
func StepsOfMessages() []string {
	return []string{
		"message_block_state", "message_blocks", "message_deliveries", "message_deliveries_error_author", "message_deliveries_error_receipts",
		"message_send_request_keys", "messages", "user_agent_thread_dismissed",
	}
}

// beforeMessagesLeft is what the files up to 20270101060200_comment_act_tables install.
var beforeMessagesLeft RowSecurityList

var entriesBeforeMessagesLeft = map[string]RowSecurityTable{}

// targetOfMessage is the party that a post was written to while it was a message. An edit can have added a mention since, and
// its attempts have numbers of their own.
func targetOfMessage(comment string) string {
	return "coalesce((select min(own.target) from public.comment_mentions own where own.comment_id = " + comment + " and own.added_at is null), " +
		"(select post.answer_target from public.comments post where post.id = " + comment + "))"
}

// readCommentsOfMessages gives each rule that reads a message the comment of the same id, and each that reads an attempt of
// a message the attempt of that comment. The files before 20270101070000_messages_left render withMessages.
func readCommentsOfMessages(classes RowSecurityList) {
	for _, name := range messageTables {
		entriesBeforeMessagesLeft[name] = classes[name]
		delete(classes, name)
	}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		before := table
		table.Parents, table.Targets, table.Changes = commentsIn(table.Parents), commentsIn(table.Targets), commentsIn(table.Changes)
		if lost := noneOf(before.Parents); len(before.Parents) != 0 {
			table.EveryProjectWhen = strings.ReplaceAll(table.EveryProjectWhen, lost, noneOf(table.Parents))
			table.NobodyWhen = strings.ReplaceAll(table.NobodyWhen, lost, noneOf(table.Parents))
		}
		if answered := commentsIn(from{table.Answered}); len(answered) == 1 {
			table.Answered = answered[0]
		}
		table.CopyChanges = slices.DeleteFunc(slices.Clone(table.CopyChanges), func(column string) bool { return column == "message_id" })
		if table.WriterFactsFrom != "" {
			table.WriterFactsFrom, table.FactsKeptWhen = "", "moved"
		}
		table.ErrorAuthorFrom = ""
		if fmt.Sprintf("%+v", table) == fmt.Sprintf("%+v", before) {
			continue
		}
		entriesBeforeMessagesLeft[name] = before
		classes[name] = table
	}
}

// onlyOfMessages are the conditions of the edges that go. A row with a message_id has a comment_id too, the windows of messages
// are deleted, and nothing stored names messages as the source of a request's answer.
var onlyOfMessages = []string{"t.message_id", "t.kind = 'message_block' and p.id::text = split_part(", "t.source_relation = 'messages'"}

// commentsIn returns the edges with the comment in place of the message. One that an edge on the comment says already goes.
func commentsIn(edges []RowSecurityParent) []RowSecurityParent {
	var read []RowSecurityParent
	for _, edge := range edges {
		switch edge.Table {
		case "messages":
			if slices.ContainsFunc(onlyOfMessages, func(condition string) bool { return strings.Contains(edge.On, condition) }) {
				continue
			}
			edge.Table = "comments"
		case "message_deliveries":
			edge.Table = "comment_deliveries"
			edge.On = strings.ReplaceAll(edge.On, "p.message_id", "p.comment_id") + " and p.target = " + targetOfMessage("p.comment_id")
		}
		if !slices.Contains(read, edge) {
			read = append(read, edge)
		}
	}
	return read
}

func (t RowSecurityTable) readsMessage() bool {
	return slices.ContainsFunc(slices.Concat(t.Parents, t.Targets), func(edge RowSecurityParent) bool { return strings.Contains(edge.On, "t.message_id") })
}

func withMessages(classes RowSecurityList) RowSecurityList {
	earlier := cloneRowSecurityClasses(classes)
	for name, table := range entriesBeforeMessagesLeft {
		if now, stands := earlier[name]; stands {
			table.Surface, table.Activated, table.Unkeyed, table.TargetOnly, table.onePlan, table.primaryKeyRead = now.Surface, now.Activated, now.Unkeyed, now.TargetOnly, now.onePlan, now.primaryKeyRead
		}
		earlier[name] = table
	}
	return earlier
}

// keptFactsSQL keeps what a row of FactsKeptWhen holds about its writer and its recipient, whatever an update writes. A row
// with keys keeps its own, and its targets still follow its copies. A row without keys stays without them outside the fill.
func (l RowSecurityList) keptFactsSQL(name string) string {
	moved := l[name].FactsKeptWhen
	if moved == "" {
		return ""
	}
	var facts, keys strings.Builder
	for _, column := range rowSecurityStoredColumns(l, name) {
		if writerFact(column.Name) {
			fmt.Fprintf(&facts, "  new.%[1]s := old.%[1]s;\n", column.Name)
		} else {
			fmt.Fprintf(&keys, "    new.%[1]s := old.%[1]s;\n", column.Name)
		}
	}
	return "if tg_op = 'UPDATE' and old." + moved + " and " + outsideFill(name) + " then\n" + facts.String() +
		"  if was_unfilled then\n" + keys.String() + "    return new;\n  end if;\n  facts_kept := true;\n  replacing := false;\nend if;\n"
}

// messagesLeftRegistry is what 20270101070000_messages_left installs. Until the server drops the message tables, the build
// before writes them, and their own rules stand.
func messagesLeftRegistry() RowSecurityList {
	installed := cloneRowSecurityClasses(contentNewestInstalled)
	for _, name := range messageTables {
		installed[name] = beforeMessagesLeft[name]
	}
	return contentOnlyRegistry(installed)
}

const messagesLeftRules = "-- The rules as RowSecurityMessagesLeftSQL renders them.\n"

// RowSecurityMessagesLeftSQL renders each function that gives a row its keys, or finds the rows that a request may read, in
// the form that reads the comment of a post and no message.
func RowSecurityMessagesLeftSQL() (string, error) {
	changed, err := changedStatements(contentOnlyRegistry(beforeMessagesLeft), messagesLeftRegistry())
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	sql.WriteString(messagesLeftRules + installedTrigger.ReplaceAllString(changed, ""))
	for _, render := range []func(RowSecurityList) (string, error){
		rowSecurityGoingLocksSQL,
		RowSecurityBlockAnchorSQL, RowSecurityEventKeySQL, RowSecurityKeyLookupSQL, RowSecurityStatusCommentsSQL, RowSecurityTextSearchSQL,
	} {
		held, err := render(withMessages(RowSecurityClasses))
		if err != nil {
			return "", err
		}
		now, err := render(RowSecurityClasses)
		if err != nil {
			return "", err
		}
		before := functionsOf(held)
		for _, function := range functionsOf(now) {
			if !slices.Contains(before, function) {
				sql.WriteString(strings.Replace(function, "create function ", "create or replace function ", 1))
			}
		}
	}
	return sql.String(), nil
}

const messagesLeftTriggersHead = `-- 20270101070002_messages_left_triggers.up.sql: the triggers that give a row its keys no longer name what only the read of
-- a message needed. While a trigger names message_id, the column cannot be dropped.
-- The tables are locked at once or not at all, against writes alone. No row is read or written.
`

// RowSecurityMessagesLeftTriggersSQL renders the triggers of the functions of RowSecurityMessagesLeftSQL whose columns differ.
func RowSecurityMessagesLeftTriggersSQL() (string, error) {
	changed, err := changedStatements(contentOnlyRegistry(beforeMessagesLeft), messagesLeftRegistry())
	if err != nil {
		return "", err
	}
	return triggersAtOnce(messagesLeftTriggersHead + "set local lock_timeout = '500ms';\n" + strings.Join(installedTrigger.FindAllString(changed, -1), "")), nil
}
