package store

import (
	"slices"
)

// A direct post is a comment of a conversation with an agent. It has no issue and no document, so its writer, the agent and
// the post that it answers say who reads it, as they do for a message.
const (
	directPost   = "t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null"
	answeredPost = "coalesce(t.answers, t.reply_to)"
)

// directStamp names the stamp of a direct post. No other comment reaches it.
const directStamp = "direct"

// tablesOfOneComment hold rows that are about one comment and name nothing else.
var tablesOfOneComment = []string{
	"comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_mentions", "comment_thread_follows",
}

var directPostEventTypes = []string{"comment.answered", "comment.created", "comment.deleted", "comment.delivery", "comment.edited"}

var entriesBeforeDirectPosts = map[string]RowSecurityTable{}

// placeDirectPosts gives comments, and the tables that take their keys from one, the rule of a post without an issue or a
// document. The files before 20270101140000_direct_post_columns_other render beforeDirectPosts.
func placeDirectPosts(classes RowSecurityList) {
	change := func(name string, change func(table *RowSecurityTable)) {
		table := classes[name]
		entriesBeforeDirectPosts[name] = table
		table.Targets, table.Changes = slices.Clone(table.Targets), slices.Clone(table.Changes)
		change(&table)
		classes[name] = table
	}
	change("comments", func(table *RowSecurityTable) {
		quoted := rowOf("comments", directPost+" and (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = "+answeredPost)
		rewritten := requiredRowOf("asks", directPost+" and "+rewrittenAsk.On, directPost+" and "+rewrittenAsk.Required)
		table.Class, table.EachTarget = RowSecurityLink, true
		table.Owner, table.Writer, table.WriterActor = actorOwner("author"), true, "t.author"
		table.WriterWhen, table.WriterFactsFrom = directPost, "messages"
		table.Recipient, table.reachesUnseen = "'session:' || t.direct_session_id", true
		table.Answered = rowOf("comments", directPost+" and p.id = "+answeredPost)
		table.Targets = copiedRowsOf(from{quoted, secondProjectOf(quoted), rewritten})
		table.CopyChanges = []string{"answers", "reply_to", "replies_to_quote", "replies_to_block"}
		table.Unfound = heldByForeignKey + ", and only a comment without one falls to its writer"
		table.KeyOrder = []string{"created_at", "id"}
		table.KeyOrderReason = "a reply is written after the post it answers, so an earlier comment is taken before the replies that take its keys"
		table.Changes = append(table.Changes,
			RowSecurityParent{Table: "broadcasts", On: "p.id = t.broadcast_id", Late: true, LateWhen: "t.broadcast_id is not null"},
			rowOf("comments", "p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)"))
	})
	for _, name := range tablesOfOneComment {
		change(name, func(table *RowSecurityTable) {
			table.Class, table.EachTarget, table.KeysOfParent = RowSecurityLink, true, true
			table.giveTargets(name, secondProjectsOf(table.Parents))
		})
	}
	change("comment_block_refs", func(table *RowSecurityTable) {
		table.Targets = append(table.Targets, secondProjectOf(commentOf("comment_id")))
	})
	change("comment_deliveries", func(table *RowSecurityTable) {
		table.giveTargets("comment_deliveries", from{copiedRowOf(secondProjectOf(commentOf("comment_id")))})
		table.ErrorAuthorFrom = "message_deliveries"
	})
	change("broadcasts", func(table *RowSecurityTable) {
		copies := rowOf("comments", "p.broadcast_id = t.id")
		table.Targets = append(table.Targets, copiedRowsOf(from{copies, secondProjectOf(copies)})...)
	})
	change("events", func(table *RowSecurityTable) {
		index := slices.IndexFunc(table.Parents, func(edge RowSecurityParent) bool { return edge.Table == "comments" })
		table.Targets = append(table.Targets, secondProjectOf(table.Parents[index]))
		table.EveryProjectWhen = eventsOfEveryProject(judgedEventTypes, slices.Concat(ownerlessEventTypes, directPostEventTypes))
	})
	change("going_request_posts", func(table *RowSecurityTable) {
		post := secondProjectOf(commentOf("comment_id"))
		table.Targets = append(table.Targets, copiedRowOf(post), post)
	})
	change("search_text_versions", func(table *RowSecurityTable) {
		table.Owner = `case when t.project_key = '' then 'deployment' end`
		table.Targets = append(table.Targets, secondProjectOf(rowOf("comments", "t.kind = 'comment' and p.id::text = t.id")))
	})
	change("user_threads", func(table *RowSecurityTable) {
		table.Targets = append(table.Targets, secondProjectOf(rowOf("comments", "t.kind = 'comment' and p.id = t.thread_id")))
	})
}

func (l RowSecurityList) holdDirectPosts() bool { return l["comments"].WriterWhen != "" }
