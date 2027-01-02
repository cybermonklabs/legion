package asof

import (
	"strings"
	"time"
)

// shadow is the definition of one table at a cut. Definition gives a statement that answers
// every column of Table, by name and type, as the table stood at the cut whose timestamptz
// literal it is given. Inside a definition every base table has its schema (public.events), so
// no shadow reads another shadow of the same WITH list by its name. Definition writes that
// literal as it is given, or not at all, since shadowList calls no Definition: it writes each
// shadow from its template (shadowTemplates), made once from Definition's text.
type shadow struct {
	Table      string
	Definition func(cut string) string
}

// shadows are the shadowed tables, in the order Bind writes them. Each one is the plan's
// decision 2 for its table. No definition reads another shadow: each reads public.<table>, and
// what it needs of another table at the cut it reads from public.events itself. It is an array,
// so that Bind marks the tables a statement names in an array of its length, with no allocation.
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
	{Table: "comment_deliveries", Definition: commentDeliveriesShadow},
	{Table: "artifacts", Definition: artifactsShadow},
	{Table: "artifact_retirements", Definition: artifactRetirementsShadow},
	{Table: "artifact_deletions", Definition: artifactDeletionsShadow},
	// A row of artifact_version_counts holds the artifact's present count of versions, and no
	// record gives the count it held at the cut. An artifact with no row has a count not stored
	// yet, which every reader counts with count(*) of its versions (model.KeptVersionCount), and at
	// a cut that count reads the artifact_versions shadow, so it is the number of the versions made
	// at or before the cut, never the present count and never the highest version number.
	{Table: "artifact_version_counts", Definition: noRowAtAnyCut("artifact_version_counts")},
	{Table: "artifact_versions", Definition: createdByTheCut("artifact_versions")},
	{Table: "artifact_reviews", Definition: createdByTheCut("artifact_reviews")},
	{Table: "check_results", Definition: createdByTheCut("check_results")},
	{Table: "check_result_retractions", Definition: createdByTheCut("check_result_retractions")},
	{Table: "check_result_supersessions", Definition: createdByTheCut("check_result_supersessions")},
	// Delivery evidence outside the retained event history has no row at a historical cut.
	// The blocker query still reads the issue and its recorded close at that cut.
	{Table: "pull_request_heads", Definition: noRowAtAnyCut("pull_request_heads")},
	{Table: "merge_window_repositories", Definition: noRowAtAnyCut("merge_window_repositories")},
	{Table: "workflow_task_slots", Definition: noRowAtAnyCut("workflow_task_slots")},
	{Table: "workflow_task_pull_requests", Definition: noRowAtAnyCut("workflow_task_pull_requests")},
	{Table: "workflow_run_reports", Definition: noRowAtAnyCut("workflow_run_reports")},
	{Table: "workflow_run_launches", Definition: noRowAtAnyCut("workflow_run_launches")},
	{Table: "workflow_tuples", Definition: noRowAtAnyCut("workflow_tuples")},
	{Table: "workflow_nodes", Definition: noRowAtAnyCut("workflow_nodes")},
	// A read at a cut can take the facts of priorities off the tuples, and no other. No read does so yet:
	// each takes them off priority_tuples. It takes each ask's
	// answer state off the asks shadow, which names no ask node (asksShadow's node_kind, which says why
	// the tuples cannot give that state), so a statement that reads an ask's node behind its row's
	// node_kind reads no tuple at a cut. A statement that names graph_tuples at a cut for a fact of any
	// other kind, a later one included, reads no tuple, never the present store. A statement that names
	// public.graph_tuples reads the present store outside the shadows.
	{Table: "graph_tuples", Definition: graphTuplesShadow},
}

const cutSentinel = "\x00cut\x00"

type shadowTemplate struct {
	parts  []string
	length int
}

var shadowTemplates = func() (templates [len(shadows)]shadowTemplate) {
	for index := range shadows {
		templates[index] = templateOf(shadows[index])
	}
	return templates
}()

func templateOf(s shadow) shadowTemplate {
	parts := strings.Split(s.Definition(cutSentinel), cutSentinel)
	for _, part := range parts {
		if strings.IndexByte(part, 0) >= 0 {
			panic("asof: the shadow of " + s.Table + " writes its cut in a form other than the literal it is given")
		}
	}
	first := CutAt(time.Time{}).Literal()
	if strings.Join(parts, first) != s.Definition(first) {
		panic("asof: the shadow of " + s.Table + " at " + first + " is not its template at that cut")
	}
	parts[0] = s.Table + " as not materialized (" + parts[0]
	parts[len(parts)-1] += ")"
	template := shadowTemplate{parts: parts}
	for _, part := range parts {
		template.length += len(part)
	}
	return template
}

// createdByTheCut is the shadow of an append-only table: each row whose insert began at or before
// the cut, as the row stands. created_at is the inserting transaction's now(), the clock events
// keep. Every column of the table is the row's own, so a column added later is answered with no
// change here. These writers change such a row after its insert, and the row as it stands is
// right at the cut too:
//   - artifact_reviews.event_seq: the transaction of the review's insert writes it (docs.Ledger.QueueReview).
//   - artifact_reviews.carries_version: the back-fill 20261130181734 writes it, with no event, into
//     a review written before migration 20261130181700, which left it null. Every later review
//     holds it from its insert, which names it (docs.Ledger.QueueReview) or, an insert of the release
//     before, which names none, takes it from that migration's insert trigger. Each writes the
//     version the review's carry followed, or nothing, and a carry was a carry from its insert,
//     so the row as it stands is right at every cut.
//   - artifact_versions.accepted_from: the transaction that inserts the version writes it, the
//     accept of a suggestion (api/core/requestkit/comment_actions.go).
//   - artifact_versions.summary and renamed_by_delete: the delete of a comment renames the version
//     that its accepted suggestion named (renameAcceptedVersion, api/comment_delete.go). A post
//     deleted after the cut reads at the cut as deleted, with no part of its body (decision 14),
//     so the version reads renamed at the cut too, as the present read gives it.
//   - artifact_versions.search: where a version was stored without its search words,
//     store.FillVersionWords writes them, made from the version's own text.
//   - artifact_versions.markdown: the version pass's demotion (versions.DemoteStatement) sets it
//     null where it stores the version's text as a delta in artifact_version_forms. A delta changes
//     no version's text, which the accessor reads the same from either form, so the row as it
//     stands reads right at the cut too.
//
// One kind of value has no record of when it was written: artifact_reviews.content_sha256 of a
// review whose content_sha256_source is backfill, which took its hash after its insert, with no
// event and no record of the time. So such a review reads here with its pin at every cut, though
// it may have held none then. The shadow still gives the row as it stands, and a past-time answer
// leaves out the hash and the source of a review whose source is backfill and names both absent
// (reason E, the api package's approvalAtTheCut). The insert's own trigger writes every other pin,
// which the review held from its insert.
func createdByTheCut(table string) func(cut string) string {
	return func(cut string) string {
		return "select * from public." + table + " where created_at <= " + cut
	}
}

// noRowAtAnyCut is the shadow of a table that holds no row at any cut: every column of the table,
// by its name and type, and no row, so a statement that names the table at a cut reads none of
// its rows, never the present ones. The table's entry in shadows says why it holds none.
func noRowAtAnyCut(table string) func(cut string) string {
	statement := "select * from public." + table + " where false"
	return func(string) string {
		return statement
	}
}

// sqlList is values as a SQL list of string literals, such as ('a', 'b'). Each value is a
// constant of this package, never the text of a request.
func sqlList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

// jsonArray is the JSON value expr when it is an array, else an empty array: a payload of an
// older shape that lacks the key, or holds null, reads as no element.
func jsonArray(expr string) string {
	return "(case jsonb_typeof(" + expr + ") when 'array' then " + expr + " else '[]'::jsonb end)"
}

// textArray is the JSON array expr holds as text[], '{}' when it holds none.
func textArray(expr string) string {
	return "array(select jsonb_array_elements_text(" + jsonArray(expr) + "))"
}

// jsonValue is the JSON value expr as SQL null when the key is absent or holds JSON null, which
// is what the column holds for a field the writer stored as null.
func jsonValue(expr string) string {
	return "nullif(" + expr + ", 'null'::jsonb)"
}

// postHistoryMigration is migration 20261110224508. From the time schema_migrations
// records for it, every edit and delete of a comment or a message writes a post_body_history row
// in its own transaction.
const postHistoryMigration = "20261110224508"

// postHistoryBegan is the time post_body_history began, as a SQL expression: the shadows pair a
// post's history rows with its edit and delete events from this time on.
const postHistoryBegan = `(select m.applied_at from public.schema_migrations m where m.version = ` + postHistoryMigration + `)`

func historyEventsCount(events, rewrites, cut string) string {
	return `(select count(*) from (` + events + `) r
		where r.type in ` + rewrites + ` and r.created_at >= ` + postHistoryBegan + ` and r.created_at <= ` + cut + `)`
}

// keyedEvents is the select of the id, the type, the created_at, the payload and the actor of each event of the types
// (a SQL list) that one of the store's key functions (row_security_event_keys.go) finds by what its payload names. A row
// policy keeps a condition on a payload out of the indexes, so the function searches the index as the tables' owner and
// gives the ids of the events that the caller may see. Each event is then looked up by its id alone (foundEvent), and a
// caller tests the time, orders and limits outside the select, which OFFSET 0 keeps its own.
func keyedEvents(function, arguments, types string) string {
	return `select e.id, e.type, e.created_at, e.payload, e.actor
			from public.` + function + `(` + arguments + `) found
			` + foundEvent("public.events", "id", "type", "created_at", "payload", "actor") + `
			where e.type in ` + types + `
			offset 0`
}

// foundEvent is the join of the columns of the one event whose id a key function gave as found.id, from the table events.
// PostgreSQL takes a key function to give 1,000 events, so another index can look cheaper to it, such as one of a type or
// of events_created_at, and a read would go through that index to its end. OFFSET 0 keeps the lookup by the id.
func foundEvent(events string, columns ...string) string {
	return `cross join lateral (select one.` + strings.Join(columns, `, one.`) + `
				from ` + events + ` one where one.id = found.id offset 0) e`
}

// ownKeys is an array of the ids of the events that one of the store's key functions finds for the one item whose id the
// expression id gives.
func ownKeys(function, id string) string {
	return `array(select found.id from public.` + function + `(array[` + id + `::text]) found)`
}

// keysOnce is the lateral join own, whose ids are keys, an array of events' ids. A call of a key function takes longer than
// the lookups of the events that it finds, so a read that looks at an item's events more than once finds their ids once:
// PostgreSQL runs the subquery, which OFFSET 0 keeps, one time for each item.
func keysOnce(keys string) string {
	return `cross join lateral (select ` + keys + ` as ids offset 0) own`
}

// ownEvents is keyedEvents of one item, the ids of whose events keys gives (ownKeys, or own.ids beside keysOnce).
// PostgreSQL takes an array that it does not know to hold ten ids, which is near the number of an item's events.
func ownEvents(keys, types string) string {
	return `select e.id, e.type, e.created_at, e.payload, e.actor
			from public.events e
			where e.id = any(` + keys + `) and e.type in ` + types + `
			offset 0`
}

func commentEvents(id, types string) string {
	return ownEvents(ownKeys(commentStateKeys, id), types)
}

// rewriteAfterCut is the select of the id and the created_at of the first edit or delete event
// (rewrites, a SQL list) after the cut (cut, a timestamptz literal or parameter) that events, the
// read of a post's state events (commentEvents, or commentStates for a comment), gives; it answers no
// row where the post has none. It tests the type and the time, orders and limits outside that read.
func rewriteAfterCut(events, rewrites, cut string) string {
	return `select r.id, r.created_at from (` + events + `) r
		where r.type in ` + rewrites + ` and r.created_at > ` + cut + `
		order by r.id limit 1`
}

// postBodyAtCut is the body a comment or a message had at the cut, by decision 2's one clock,
// the events'. post is the row's alias and column post_body_history's column that names it;
// newest is the alias of its newest state event at the cut and later the alias of its first
// edit or delete event after the cut (rewriteAfterCut; each with no row when there is none);
// events is the read of the post's state events and rewrites its edit and delete types (a SQL
// list). A post deleted at any time reads with no body (decision 14), as the present read gives
// it.
//
//   - No edit or delete after the cut: the row's body.
//   - The first such event began at or after post_body_history did: the body that event
//     replaced, the history row its transaction wrote. The post's edits and deletes at the cut
//     since the history began wrote the rows before it (historyEventsCount), so it is the row
//     after as many rows as those events.
//   - An edit made before that history began (no row holds what it replaced): the body of the
//     newest event at the cut, unless that event cut it at 32,000 UTF-16 units
//     (body_truncated), which the answer names absent (reason T).
func postBodyAtCut(post, column, newest, later, events, rewrites, cut string) string {
	return `case
			when ` + post + `.deleted_at is not null then ''
			when ` + later + `.id is null then ` + post + `.body
			when ` + later + `.created_at >= ` + postHistoryBegan + ` then coalesce((
				select h.body from public.post_body_history h
				where h.` + column + ` = ` + post + `.id
				order by h.edited_at, h.id
				offset ` + historyEventsCount(events, rewrites, cut) + ` limit 1), '')
			when coalesce((` + newest + `.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(` + newest + `.payload->>'body', '')
		end`
}

// shadowList is the body of a WITH list that holds the shadow of each table that named marks, by
// its place in shadows.
func shadowList(cut Cut, named *[len(shadows)]bool) string {
	literal := cut.Literal()
	length := 0
	for index := range shadows {
		if !named[index] {
			continue
		}
		if length > 0 {
			length += len(",\n")
		}
		template := cut.template(index)
		length += template.length + (len(template.parts)-1)*len(literal)
	}
	var list strings.Builder
	list.Grow(length)
	for index := range shadows {
		if !named[index] {
			continue
		}
		if list.Len() > 0 {
			list.WriteString(",\n")
		}
		parts := cut.template(index).parts
		list.WriteString(parts[0])
		for _, part := range parts[1:] {
			list.WriteString(literal)
			list.WriteString(part)
		}
	}
	return list.String()
}

// shadowNamed is the place in shadows of the table that identifier names, or -1 when it names no
// shadowed table. PostgreSQL folds a word that is not quoted to lower case, so such a word names a
// table in any case of its ASCII letters. A quoted identifier names a table only in the table's
// own case.
func shadowNamed(identifier string, quoted bool) int {
	for index := range shadows {
		table := shadows[index].Table
		if quoted && identifier == table || !quoted && equalFoldASCII(identifier, table) {
			return index
		}
	}
	return -1
}

// equalFoldASCII reports whether word is name with any of name's lower-case ASCII letters in
// upper case, which is how PostgreSQL folds a word that is not quoted.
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
