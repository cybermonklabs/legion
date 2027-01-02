package store

import "slices"

// answeredComments are the posts that an event of a direct conversation names beside its own: the one that it answers, and the
// first of the thread, whose person stands in thread_logins. An agent's answer is a comment.answered and a person's a
// comment.created, where a message wrote a message.answered for both.
var answeredComments = from{directEventNames("answers"), directEventNames("reply_to")}

func directEventNames(field string) RowSecurityParent {
	return rowOf("comments", "t.type like 'comment.%' and t.issue_key is null and t.artifact_id is null and "+uuidNamed("id", "t.payload ->> '"+field+"'"))
}

// placeMessageRules gives a comment, and its events, what the rule of a message had and theirs did not. A file older than
// 20270102040100_comments_keep_message_rules renders beforeMessageRules.
func placeMessageRules(classes RowSecurityList) {
	markCommentNotices(classes)
	events := classes["events"]
	events.Targets = slices.Concat(events.Targets, copiedRowsOf(answeredComments), copiedRowsOf(secondProjectsOf(answeredComments)))
	classes["events"] = events
}

func isAnsweredComment(edge RowSecurityParent) bool {
	return slices.ContainsFunc(answeredComments, func(answered RowSecurityParent) bool { return answered.On == edge.On })
}

// markCommentNotices marks a comment for readers of every project where a message would be. The outbox also writes ordinary
// comments, which leave another project's role out: their ids are random (version 4), and the id of a notice is made from its
// events, so a comment of the outbox with any other id counts as a notice. A reply that quotes a marked post holds its words.
func markCommentNotices(classes RowSecurityList) {
	notice := func(row string) string {
		return "(" + rowAlias.ReplaceAllString(classes["messages"].EveryProjectWhen, row+".") + " and uuid_extract_version(" + row + ".id) is distinct from 4)"
	}
	comments := classes["comments"]
	comments.EveryProjectWhen = notice("t") + ` or (t.replies_to_quote is not null or t.replies_to_block is not null)
	and exists (select from public.comments p where p.id = ` + answeredPost + " and (" + notice("p") + " or '" + EveryProjectTarget + "' = any(p.target_project_keys)))"
	classes["comments"] = comments
}
