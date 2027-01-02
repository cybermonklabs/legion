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
// 20270101231500_comments_keep_message_rules renders beforeMessageRules.
func placeMessageRules(classes RowSecurityList) {
	markCommentNotices(classes)
	events := classes["events"]
	events.Targets = slices.Concat(events.Targets, copiedRowsOf(answeredComments), copiedRowsOf(secondProjectsOf(answeredComments)))
	classes["events"] = events
}

func isAnsweredComment(edge RowSecurityParent) bool {
	return slices.ContainsFunc(answeredComments, func(answered RowSecurityParent) bool { return answered.On == edge.On })
}

func (l RowSecurityList) judgesAnsweredComments() bool {
	return slices.ContainsFunc(l["events"].Targets, isAnsweredComment)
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

// lacksAnsweredCommentSQL says of an event t that it was stored without the keys of a post that it answers. Such an event
// looks finished, because a stamp adds no source to keys that are whole.
func (l RowSecurityList) lacksAnsweredCommentSQL() string {
	if !l.judgesAnsweredComments() {
		return "false"
	}
	guarded := func(required, parties string) string {
		return required + " and not (coalesce(t.copied_owner_required, false) and t.copied_parties <@ " + parties + ")"
	}
	lacks := "not (" + l.unfilledRow("comments", "p") + ") and (" +
		"not array_remove(array_remove(p.project_key || p.target_project_keys, null), '" + NobodyTarget + "') <@ (coalesce(t.copied_project_keys, '{}') || t.subject_project)\n" +
		"\t\t\tor '" + NobodyTarget + "' = any(p.target_project_keys) and not coalesce('" + NobodyTarget + "' = any(t.target_project_keys), false)\n" +
		"\t\t\tor " + guarded("p.project_key is null and p.owner is not null", "p.parties") + " and not coalesce(t.subject_project is null and t.parties <@ p.parties, false)\n" +
		"\t\t\tor " + guarded("p.target_owner_required", "p.target_parties") + ")"
	var found string
	for index, answered := range answeredComments {
		if index != 0 {
			found += "\n\t\tor "
		}
		found += "exists (select from public.comments p where " + answered.On + " and " + lacks + ")"
	}
	return found
}
