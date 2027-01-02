package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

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

const endStepsOfMessages = `
	insert into public.key_fills (table_name, started_at, done_at)
	select step, case when begun then now() end, now()
	from unnest($1::text[]) step, (select exists (select from public.key_fills where started_at is not null and done_at is distinct from started_at)) fill(begun)
	union all select 'moved_post_writers', null, now()
	on conflict (table_name) do update
	set started_at = coalesce(key_fills.started_at, excluded.started_at), done_at = coalesce(key_fills.done_at, excluded.done_at)
	where key_fills.done_at is null or key_fills.started_at is null and excluded.started_at is not null`

// EndStepsOfMessages ends each of StepsOfMessages, and the row moved_post_writers, which the build before opens. A step gets its
// started_at too once the fill has begun. messagedrop.Run calls it before its first drop, since the fill waits until the tables
// are gone. The fill calls it at its start, since a restore can open the rows again.
func (s *Store) EndStepsOfMessages(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, endStepsOfMessages, StepsOfMessages())
	return err
}

func targetOfMessage(comment string) string {
	return "coalesce((select min(own.target) from public.comment_mentions own where own.comment_id = " + comment + " and own.added_at is null), " +
		"(select post.answer_target from public.comments post where post.id = " + comment + "))"
}

func readCommentsOfMessages(classes RowSecurityList) {
	for _, name := range messageTables {
		keepEntryBeforeMessagesLeft(name, classes[name])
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
		keepEntryBeforeMessagesLeft(name, before)
		classes[name] = table
	}
}

var onlyOfMessages = []string{"t.message_id", "t.kind = 'message_block' and p.id::text = split_part(", "t.source_relation = 'messages'"}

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
