package asof

import "strings"

type shadow struct {
	Table      string
	Definition func(cut string) string
}

var shadows = [...]shadow{
	{Table: "events", Definition: createdByTheCut("events")},
	{Table: "issues", Definition: issuesShadow},
	{Table: "delivery_rank_issue_revisions", Definition: deliveryRankIssueRevisionsShadow},
	{Table: "issue_links", Definition: issueLinksShadow},
	{Table: "issue_external_links", Definition: issueExternalLinksShadow},
	{Table: "issue_components", Definition: issueComponentsShadow},
	{Table: "priority_tuples", Definition: priorityTuplesShadow},
	{Table: "projects", Definition: projectsShadow},
	{Table: "asks", Definition: asksShadow},
	{Table: "ask_followers", Definition: askFollowersShadow},
	{Table: "comments", Definition: commentsShadow},
	{Table: "messages", Definition: messagesShadow},
	{Table: "comment_deliveries", Definition: commentDeliveriesShadow},
	{Table: "message_deliveries", Definition: messageDeliveriesShadow},
	{Table: "artifacts", Definition: artifactsShadow},
	{Table: "artifact_retirements", Definition: artifactRetirementsShadow},
	{Table: "artifact_deletions", Definition: artifactDeletionsShadow},
	{Table: "artifact_version_counts", Definition: noRowAtAnyCut("artifact_version_counts")},
	{Table: "artifact_versions", Definition: createdByTheCut("artifact_versions")},
	{Table: "artifact_reviews", Definition: createdByTheCut("artifact_reviews")},
	{Table: "check_results", Definition: createdByTheCut("check_results")},
	{Table: "check_result_retractions", Definition: createdByTheCut("check_result_retractions")},
	{Table: "graph_tuples", Definition: noRowAtAnyCut("graph_tuples")},
}

// ShadowedTables are the names of the shadowed tables, in the order Shadows writes them.
func ShadowedTables() []string {
	tables := make([]string, len(shadows))
	for index := range shadows {
		tables[index] = shadows[index].Table
	}
	return tables
}

func createdByTheCut(table string) func(cut string) string {
	return func(cut string) string {
		return "select * from public." + table + " where created_at <= " + cut
	}
}

func noRowAtAnyCut(table string) func(cut string) string {
	statement := "select * from public." + table + " where false"
	return func(string) string {
		return statement
	}
}

func sqlList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

func jsonArray(expr string) string {
	return "(case jsonb_typeof(" + expr + ") when 'array' then " + expr + " else '[]'::jsonb end)"
}

func textArray(expr string) string {
	return "array(select jsonb_array_elements_text(" + jsonArray(expr) + "))"
}

func jsonValue(expr string) string {
	return "nullif(" + expr + ", 'null'::jsonb)"
}

func ownedBy(event, row string) string {
	return "(" + event + ".issue_key = " + row + ".issue_key or " + event + ".artifact_id = " + row + ".artifact_id)"
}

const postHistoryMigration = "20261110224508"

const postHistoryBegan = `(select m.applied_at from public.schema_migrations m where m.version = ` + postHistoryMigration + `)`

func historyEventsCount(post, states, rewrites, cut string) string {
	return `(select count(*) from (` + postEvents(post+".id", states) + `) r
		where r.type in ` + rewrites + ` and r.created_at >= ` + postHistoryBegan + ` and r.created_at <= ` + cut + `)`
}

func ownEvents(key, id, types string, dated bool) string {
	proof := ""
	if dated {
		proof = " and e.created_at > '-infinity'"
	}
	return `select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'` + key + `' = ` + id + `::text and e.type in ` + types + proof + `
			offset 0`
}

func postEvents(id, types string) string { return ownEvents("id", id, types, false) }

func rewriteAfterCut(post, states, rewrites, cut string) string {
	return `select r.id, r.created_at from (` + postEvents(post+".id", states) + `) r
		where r.type in ` + rewrites + ` and r.created_at > ` + cut + `
		order by r.id limit 1`
}

func postBodyAtCut(post, column, newest, later, states, rewrites, cut string) string {
	return `case
			when ` + post + `.deleted_at is not null then ''
			when ` + later + `.id is null then ` + post + `.body
			when ` + later + `.created_at >= ` + postHistoryBegan + ` then coalesce((
				select h.body from public.post_body_history h
				where h.` + column + ` = ` + post + `.id
				order by h.edited_at, h.id
				offset ` + historyEventsCount(post, states, rewrites, cut) + ` limit 1), '')
			when coalesce((` + newest + `.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(` + newest + `.payload->>'body', '')
		end`
}

// Shadows is the body of a WITH list that holds one member for each shadowed table that tables
// names, `<table> as not materialized (<definition>)`, in the order of shadows, the cut written in
// each as a timestamptz literal. A name that is not a shadowed table adds no member, so with no
// shadowed table named the body is empty. Bind puts the shadows of the tables a statement names
// in front of it. NOT MATERIALIZED lets PostgreSQL push the statement's own filters into each
// definition, as it does for the table, and drop each column of a definition that the statement
// does not read. It stays so where a statement names a table many times (the issue listing names
// issues in eleven places): a materialized shadow is read once, but for every row of the table
// and with every column, a search vector and a claim included. On a copy of production's event
// log the issues shadow materialized made each statement measured slower: the issue listing 6.7 s
// against 8.5 s, the issue read's row 0.15 s against 7.5 s, an issue's asks 0.4 s against 11 s.
func Shadows(cut Cut, tables ...string) string {
	var named [len(shadows)]bool
	for _, table := range tables {
		if index := shadowNamed(table, true); index >= 0 {
			named[index] = true
		}
	}
	return shadowList(cut, &named)
}

func shadowList(cut Cut, named *[len(shadows)]bool) string {
	literal := cut.Literal()
	var list strings.Builder
	for index := range shadows {
		if !named[index] {
			continue
		}
		if list.Len() > 0 {
			list.WriteString(",\n")
		}
		list.WriteString(shadows[index].Table)
		list.WriteString(" as not materialized (")
		list.WriteString(shadows[index].Definition(literal))
		list.WriteString(")")
	}
	return list.String()
}

func shadowNamed(identifier string, quoted bool) int {
	for index := range shadows {
		table := shadows[index].Table
		if quoted && identifier == table || !quoted && equalFoldASCII(identifier, table) {
			return index
		}
	}
	return -1
}

func equalFoldASCII(word, name string) bool {
	if len(word) != len(name) {
		return false
	}
	for index := range len(word) {
		c := word[index]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != name[index] {
			return false
		}
	}
	return true
}

// MachineryTables are the tables that a past-time read reads as they are now, each with its
// reason. Such a table holds no Dispatch content. It holds only the state of Dispatch's own
// machinery, which decides how a read runs. The relation inventory test of the shadows admits
// these tables with no shadow.
var MachineryTables = map[string]string{
	"embeddings_project_key_backfill": "It records how far the fill of embeddings.project_key went. " +
		"That progress selects the statement of a meaning search, at the present and at a cut " +
		"(api/search.go, meaningStatementFor and meaningStatementAtACut), and whether the present's issue arm " +
		"reads the issue vectors the fill has not labelled (api/search.go, searchLabelFillDone). " +
		"It holds no Dispatch content.",
	"issue_task_progress_rules": "It holds, for each issue, the version and the rule its present stored task count was read by. " +
		"That stamp validates the reading rule of the present cached count, at the present and at a cut " +
		"(docs.TaskProgressDrift, which api's tasksAtTheCutStatement reads), where the shadows of artifacts and artifact_versions " +
		"and the test of the latest version at the cut still decide which version the cut holds, " +
		"so a stamp of a later version never makes a cut trust that version's count. " +
		"It holds no Dispatch content.",
	"search_text_versions_fill": "It holds the cursor of the keyword table's fill, the time the fill reached and the token its pass's marks carry. " +
		"That reach decides whether a search at a cut is answered or refused (store.TextVersionsAt), " +
		"and that token which marks the keyword relation counts (store.TextVersions.SQL). " +
		"It holds no Dispatch content.",
	"session_projects_filled": "It records that the fill of session_projects finished, which decides whether the session rule " +
		"(access.SessionClause) reads a session's project pairs. A search's owner rule for a comment or an ask of no project " +
		"binds that rule, at the present and at a cut (api/search.go, searchOwnedReadable), and reads who may see what as " +
		"it stands now. It holds no Dispatch content.",
}

// CutReadTables records why a read at a cut may use a table with no shadow. Content must
// still be restricted to the cut. Access predicates use present grants so an earlier cut
// cannot restore the right to read content.
var CutReadTables = map[string]string{
	"access_group_members": "Only current group membership, for project authorization at the cut.",
	"artifact_version_forms": "Only the form rows of the versions that the artifact_versions shadow gives at the cut, each read by its version's id: " +
		"a version's form row is written in the statement that writes the version, and a later write that turns a version into a delta " +
		"changes no version's text.",
	"ask_block_texts": "Only the texts of the parts that a meaning hit covers, of an ask whose text did not change after the cut.",
	"ask_blocks": "Only the node and the id of the part that a reply names, which the reply's own row names: " +
		"an answer leaves out the part ids of every ask (reason P, api's leaveOutAskParts), " +
		"and the text of each part that a reply names, and whether it is removed.",
	"comment_block_texts": "Only the texts of the blocks that a meaning hit covers, of a comment whose text did not change after the cut.",
	"comment_blocks": "Only the node and the id of the block that a reply names, which the reply's own row names, " +
		"and the blocks of a comment deleted at any time, whose blocks read removed with no text as the comment reads deleted at the cut: " +
		"the block index rewrites a comment's blocks with no event, so an answer leaves out the text of every other block that a reply names, and whether it is removed.",
	"comment_mentions": "Only the mentions of a comment that the comments shadow gives at the cut, " +
		"where added_at is null (written with the comment) or at or before the cut (added by an edit at or before it).",
	"message_blocks": "Only the node and the id of the block that a reply names, which the reply's own row names, " +
		"and the blocks of a message deleted at any time, whose blocks read removed with no text as the message reads deleted at the cut: " +
		"the block index rewrites a message's blocks with no event, so an answer leaves out the text of every other block that a reply names, and whether it is removed.",
	"message_send_request_keys": "Only the key of a message that the messages shadow gives at the cut, joined to it by the message's id: " +
		"the transaction that stores a direct Send writes its key, and no write changes or deletes it after it.",
	"document_blocks": "Only the nodes of a document whose newest version at the cut is its present newest version: " +
		"a search at a cut leaves out the href of an ask hit whose typed block is in a document that changed after the cut.",
	"document_block_spans": "Only the rows of the document's version at the cut, " +
		"for a version that document_indexed_versions holds.",
	"document_block_texts": "Only the rows of the document's version at the cut, " +
		"for a version that document_indexed_versions holds.",
	"document_indexed_versions": "Only the rows of the document's version at the cut.",
	"document_search":           "Only the documents whose newest version at the cut is their present newest version.",
	"embeddings": "Only the windows of items that did not change after the cut, " +
		"embedded at or before the cut.",
	"graph_nodes": "Only a node's visibility, through the predicate refs.VisibleKind and refs.VisibleEnd bind: " +
		"which nodes the acting person may see is read as it stands now, so an answer at a cut gives no node " +
		"that person may not see today. The node and tuple store keeps no history of a node's visibility.",
	"item_person_mentions": "Only current naming evidence, to decide which logins a limited member can see in the answer at a cut.",
	"people":               "Only current membership status, for project authorization at the cut.",
	"project_access":       "Only current project grants, for project authorization at the cut.",
	"post_body_history": "Only the body that the first comment.edited, comment.deleted, message.edited or message.deleted event " +
		"of the post after the cut replaced, for an event at or after the time schema_migrations records for 20261110224508: " +
		"the row of the post, in edited_at and id order, after as many rows as the post has such events at the cut at or after that time. " +
		"In the history read of one post, only the rows that the post's edit and delete events at the cut wrote: " +
		"the first rows in edited_at and id order, as many as the post has such events at or after that time " +
		"(CommentHistoryRowsAtCut, MessageHistoryRowsAtCut).",
	"search_text_versions": "Only the version of each item that held at the cut, which store.TextVersionsAt gives only for a cut " +
		"the keyword table's fill has reached: through store.TextVersions.SQL(), or, in a meaning arm at a cut, " +
		"as the version of the highest event_seq of those that started at or before the cut, the same version " +
		"(api's searchAsOfVersionThen).",
	"search_text_versions_spec": "Only through store.TextVersions.SQL(), for the rows of search_text_versions it names.",
}
