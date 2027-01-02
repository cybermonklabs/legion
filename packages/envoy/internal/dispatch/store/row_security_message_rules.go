package store

import (
	"maps"
	"slices"
	"strings"
)

// answeredComments are the posts that an event of a direct conversation names beside its own: the one that it answers, and the
// first of the thread, whose person stands in thread_logins. An agent's answer is a comment.answered and a person's a
// comment.created, where a message wrote a message.answered for both.
var answeredComments = from{directEventNames("answers"), directEventNames("reply_to")}

func directEventNames(field string) RowSecurityParent {
	return rowOf("comments", "t.type like 'comment.%' and t.issue_key is null and t.artifact_id is null and "+uuidNamed("id", "t.payload ->> '"+field+"'"))
}

// placeMessageRules gives a comment, and its events, what the rule of a message had and theirs did not. A file older than
// 20270102060000_comments_keep_message_rules renders beforeMessageRules.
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
	comments := classes["comments"]
	comments.EveryProjectWhen = classes.noticeComment("t") + ` or (t.replies_to_quote is not null or t.replies_to_block is not null)
	and exists (select from public.comments p where p.id = ` + answeredPost + " and (" + classes.noticeComment("p") + " or '" + EveryProjectTarget + "' = any(p.target_project_keys)))"
	classes["comments"] = comments
}

func (l RowSecurityList) noticeComment(row string) string {
	return "(" + rowAlias.ReplaceAllString(l["messages"].EveryProjectWhen, row+".") + " and uuid_extract_version(" + row + ".id) is distinct from 4)"
}

// copiesThatLackAMark are the tables with a row that copied the keys of a comment before the comment had the mark for readers
// of every project, each with the edges that such a mark comes by. A copy keeps what it took, so nothing but the key fill
// gives it the mark. Where a change of the source stamps the copy again, that stamp adds the mark. The events of a marked
// comment are the work of the last step of the direct posts, which finds them by the comment.
func (l RowSecurityList) copiesThatLackAMark() map[string][]RowSecurityParent {
	copies := map[string][]RowSecurityParent{}
	if l["comments"].EveryProjectWhen == "" {
		return copies
	}
	marked := []string{"comments"}
	for index := 0; index < len(marked); index++ {
		source := marked[index]
		for _, name := range slices.Sorted(maps.Keys(l)) {
			edges := slices.DeleteFunc(slices.Clone(l[name].Targets), func(edge RowSecurityParent) bool {
				return edge.Table != source || !edge.Second || !l.gives(edge)
			})
			if name == "events" || !l[name].installed() || len(edges) == 0 {
				continue
			}
			if !slices.Contains(marked, name) {
				marked = append(marked, name)
			}
			if copied := edgesThatCopy(edges, true); len(copied) != 0 && !l.changeStamps(source, name) {
				copies[name] = append(copies[name], copied...)
			}
		}
	}
	return copies
}

// lacksCopiedMark says of a row t with keys that a row which it copied has the mark for readers of every project, and it has
// none. It is empty for a table without such a copy.
func (l RowSecurityList) lacksCopiedMark(name string) string {
	edges := l.copiesThatLackAMark()[name]
	if len(edges) == 0 {
		return ""
	}
	marked := make([]string, len(edges))
	for index, edge := range edges {
		marked[index] = "exists (select from public." + edge.Table + " p where " + edge.On + " and '" + EveryProjectTarget + "' = any(p." + l[edge.Table].TargetColumn() + "))"
	}
	return "not (" + l.unfilledRow(name, "t") + ") and not '" + EveryProjectTarget + "' = any(t." + l[name].TargetColumn() + ") and (" + strings.Join(marked, " or ") + ")"
}

// lacksAnsweredCommentSQL says of an event t that it was stored without the keys of a post that it answers. Such an event
// looks finished, because a stamp adds no source to keys that are whole. A post without keys has none to give yet, so such an
// event counts only with orUnkeyed, for who asks whether a walk still has something to find.
func (l RowSecurityList) lacksAnsweredCommentSQL(orUnkeyed bool) string {
	if !l.judgesAnsweredComments() {
		return "false"
	}
	guarded := func(required, parties string) string {
		return required + " and not (coalesce(t.copied_owner_required, false) and t.copied_parties <@ " + parties + ")"
	}
	keyed := "not (" + l.unfilledRow("comments", "p") + ") and "
	if orUnkeyed {
		keyed = "(" + l.unfilledRow("comments", "p") + ") or "
	}
	lacks := keyed + "(" +
		"not array_remove(array_remove(p.project_key || p.target_project_keys, null), '" + NobodyTarget + "') <@ (coalesce(t.copied_project_keys, '{}') || t.subject_project)\n" +
		"\t\t\tor '" + NobodyTarget + "' = any(p.target_project_keys) and not coalesce('" + NobodyTarget + "' = any(t.target_project_keys), false)\n" +
		"\t\t\tor " + guarded("p.project_key is null and p.owner is not null", "p.parties") + " and not coalesce(t.subject_project is null and t.parties <@ p.parties, false)\n" +
		"\t\t\tor " + guarded("p.target_owner_required", "p.target_parties") + ")"
	var found string
	for index, answered := range answeredComments {
		if index != 0 {
			found += "\n\t\tor "
		}
		found += "exists (select from public.comments p where " + answered.On + " and (" + lacks + "))"
	}
	return found
}
