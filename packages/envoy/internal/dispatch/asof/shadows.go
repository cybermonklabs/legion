package asof

import (
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// shadow is the definition of one table at a cut. Definition gives a statement that answers
// every column of Table, by name and type, as the table stood at the cut whose timestamptz
// literal it is given. Inside a definition every base table has its schema (public.events), so
// no shadow reads another shadow of the same WITH list by its name. Definition writes that
// literal as it is given, or not at all, since shadowList calls no Definition: it writes each
// shadow from its template (shadowMembers), made once from Definition's text.
//
// The shadow of an entity with a typed history (store.HistoryEntities) has two definitions, each
// held to those rules: Definition, its history reader, reads public.<table>_history, and Payload,
// the payload derivation of the release before the history, reads the event payloads in
// public.events. Until the entity's history fill is done the history lacks the rows of the events
// written before its trigger, so shadowList writes Payload until the set of fills done that it is
// given holds the entity's (BindWith). Payload is nil for every other shadow.
type shadow struct {
	Table      string
	Definition func(cut string) string
	Payload    func(cut string) string
}

// shadows are the shadowed tables, in the order Shadows writes them. Each one is the plan's
// decision 2 for its table. No definition reads another shadow: each reads public.<table>, and
// what it needs of another table at the cut it reads from public.events, or from its entity's
// typed history (public.<table>_history), itself. It is an array, so that Bind marks the tables a
// statement names in an array of its length, with no allocation.
var shadows = [...]shadow{
	// An event exists at the cut when the transaction that wrote it began at or before the cut:
	// created_at is that transaction's start. The index events_created_at (created_at, id) holds
	// the events at the cut in its first key. The outbox columns stay as the row holds them
	// now. No cut read uses refused_destinations. Session answers requires published_at at or
	// before the cut to count a topic in published_destinations.
	{Table: "events", Definition: createdByTheCut("events")},
	{Table: "issues", Definition: issuesShadow, Payload: issuesPayloadShadow},
	{Table: "delivery_rank_issue_revisions", Definition: deliveryRankIssueRevisionsShadow},
	{Table: "issue_links", Definition: issueLinksShadow, Payload: issueLinksPayloadShadow},
	{Table: "issue_external_links", Definition: issueExternalLinksShadow, Payload: issueExternalLinksPayloadShadow},
	{Table: "issue_components", Definition: issueComponentsShadow, Payload: issueComponentsPayloadShadow},
	{Table: "priority_tuples", Definition: priorityTuplesShadow},
	{Table: "projects", Definition: projectsShadow, Payload: projectsPayloadShadow},
	{Table: "asks", Definition: asksShadow, Payload: asksPayloadShadow},
	{Table: "ask_followers", Definition: askFollowersShadow, Payload: askFollowersPayloadShadow},
	{Table: "comments", Definition: commentsShadow, Payload: commentsPayloadShadow},
	{Table: "messages", Definition: messagesShadow, Payload: messagesPayloadShadow},
	{Table: "comment_deliveries", Definition: commentDeliveriesShadow, Payload: commentDeliveriesPayloadShadow},
	{Table: "message_deliveries", Definition: messageDeliveriesShadow, Payload: messageDeliveriesPayloadShadow},
	{Table: "artifacts", Definition: artifactsShadow, Payload: artifactsPayloadShadow},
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
	// A read at a cut takes no fact off a tuple. It takes each ask's answer state off the asks
	// shadow, which names no ask node (asksShadow's node_kind, which says why the tuples cannot
	// give that state), so a statement that reads an ask's node behind its row's node_kind reads no
	// tuple at a cut; and no other read at a cut reads the store. With no row here, that holds of
	// every statement that names graph_tuples at a cut, a later one that reads a tuple included: it
	// reads no tuple, never the present store. A statement that names public.graph_tuples reads the
	// present store outside the shadows, which the relation inventory test of the shadows refuses,
	// since neither MachineryTables nor CutReadTables lists the table.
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

// cutSentinel is the cut each shadow's template is made at (templateOf). It holds a NUL byte,
// which no SQL text holds, so each place it stands in a definition's text is a place the
// definition wrote its cut.
const cutSentinel = "\x00cut\x00"

// shadowTemplate is one shadow's member of a WITH list, `<table> as not materialized
// (<definition>)`, split at its cut: the member at a cut is parts with the cut's literal between
// each two of them. length is the length of parts together.
type shadowTemplate struct {
	parts  []string
	length int
}

// shadowMember is what shadowList writes one shadow's member from: the template of its
// Definition, and for an entity with a typed history the template of its Payload and the bit of
// the entity's fill in a store.HistoryDone, 0 for every other shadow.
type shadowMember struct {
	definition, payload shadowTemplate
	fill                store.HistoryDone
}

// template is the template shadowList writes the member from under histories, the set of history
// fills done: the payload derivation's where histories lacks the entity's fill, else Definition's.
func (m *shadowMember) template(histories store.HistoryDone) *shadowTemplate {
	if histories&m.fill != m.fill {
		return &m.payload
	}
	return &m.definition
}

// shadowMembers are the members of shadows, by place, made once when the package starts.
// shadowList writes each member from its template and builds no definition's text. They panic
// where the shadows that have a payload derivation are not the entities of
// store.HistoryEntities: an entity whose shadow had none would read its history while its fill is
// owed.
var shadowMembers = func() (members [len(shadows)]shadowMember) {
	var fills store.HistoryDone
	for index := range shadows {
		s := &shadows[index]
		members[index].definition = templateOf(s.Table, s.Definition)
		switch place := store.HistoryIndex(s.Table); {
		case place < 0 && s.Payload != nil:
			panic("asof: the shadow of " + s.Table + " has a payload derivation, and store.HistoryEntities has no fill of it")
		case place >= 0 && s.Payload == nil:
			panic("asof: store.HistoryEntities has the fill of " + s.Table + ", and its shadow has no payload derivation")
		case place >= 0:
			members[index].payload = templateOf(s.Table, s.Payload)
			members[index].fill = 1 << place
			fills |= members[index].fill
		}
	}
	if fills != store.AllHistoriesDone {
		panic("asof: store.HistoryEntities has the fill of a table that no shadow holds")
	}
	return members
}()

// templateOf is the template of definition, the definition of table, made from its text at
// cutSentinel. It panics, naming the table, where the template cannot give that text at every
// cut: where the text holds a NUL byte outside a whole sentinel, and where the template at the
// first instant of the year 1 is not definition's text there. Either means that the definition
// writes its cut in a form other than the literal it is given. So a text that holds no sentinel
// passes only where definition reads no cut, as graphTuplesShadow reads none.
func templateOf(table string, definition func(cut string) string) shadowTemplate {
	parts := strings.Split(definition(cutSentinel), cutSentinel)
	for _, part := range parts {
		if strings.IndexByte(part, 0) >= 0 {
			panic("asof: the shadow of " + table + " writes its cut in a form other than the literal it is given")
		}
	}
	first := CutAt(time.Time{}).Literal()
	if strings.Join(parts, first) != definition(first) {
		panic("asof: the shadow of " + table + " at " + first + " is not its template at that cut")
	}
	parts[0] = table + " as not materialized (" + parts[0]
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
//   - artifact_reviews.event_seq: the transaction of the review's insert writes it (docs.QueueReview).
//   - artifact_reviews.carries_version: the back-fill 20261130181734 writes it, with no event, into
//     a review written before migration 20261130181700, which left it null. Every later review
//     holds it from its insert, which names it (docs.QueueReview) or, an insert of the release
//     before, which names none, takes it from that migration's insert trigger. Each writes the
//     version the review's carry followed, or nothing, and a carry was a carry from its insert,
//     so the row as it stands is right at every cut.
//   - artifact_versions.accepted_from: the transaction that inserts the version writes it, the
//     accept of a suggestion (api/comment_actions.go).
//   - artifact_versions.summary and renamed_by_delete: the delete of a comment renames the version
//     that its accepted suggestion named (renameAcceptedVersion, api/comment_delete.go). A post
//     deleted after the cut reads at the cut as deleted, with no part of its body (decision 14),
//     so the version reads renamed at the cut too, as the present read gives it.
//
// One writer changes a row with no record of when. The boot fill (docs.FillReviewContentHashes)
// writes artifact_reviews.content_sha256, and its source backfill, into a review written before
// reviews held them, appends no event, and no record gives the time it ran. So a review the fill
// pinned reads here with its pin at every cut, though it may have held none then. The shadow
// still gives the row as it stands, and a past-time answer leaves out the hash and the source of
// a review whose source is backfill and names both absent (reason E, the api package's
// approvalAtTheCut). The insert's own trigger writes every other pin, which the review held from
// its insert.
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

// ownedBy is true of an event row whose owner is the issue or the document that owns row: an
// event of a comment names its owner as the comment does (one of issue_key and artifact_id,
// events_one_owner). It lets a per-row read of a comment's events that no index of events keys by
// the comment take the owner's index: its delivery receipts, which name the comment as
// comment_id. A read of an ask's, a comment's or a message's own events reads them by the id in
// their payload alone, through the partial index of its types (events_ask_state,
// events_comment_state, events_message_state, events_ask_follower): the id is the item's, and
// with the owner beside it the planner reads every event of the owner to intersect them with the
// few events of the item.
func ownedBy(event, row string) string {
	return "(" + event + ".issue_key = " + row + ".issue_key or " + event + ".artifact_id = " + row + ".artifact_id)"
}

// postHistoryMigration is INFRA-1523's migration 20261110224508. From the time schema_migrations
// records for it, every edit and delete of a comment or a message writes a post_body_history row
// in its own transaction.
const postHistoryMigration = "20261110224508"

// postHistoryBegan is the time post_body_history began, as a SQL expression: the shadows pair a
// post's history rows with its edit and delete events from this time on.
const postHistoryBegan = `(select m.applied_at from public.schema_migrations m where m.version = ` + postHistoryMigration + `)`

// historyEventsCount is the number of the edit and delete events (rewrites, a SQL list) of the
// post whose row the alias post names that began at or after post_body_history began and at or
// before the cut cut (a timestamptz literal or parameter), read from public.events, the log as it
// is now, by the post's id in their payload. It reads the post's state events (states, a SQL list
// that holds rewrites) through postEvents, and tests the type and the times outside it, so only
// the post's own index serves the read. The time post_body_history began is a subquery's value,
// which the planner prices as a range of a fixed share of the log, so a comparison with it beside
// the post's id can read as the cheaper scan through events_created_at, every event between the
// history's start and the cut for each post, as a comparison with the cut can (ownEvents). The
// transaction of each such event wrote one history row, and the rows of a post in edited_at, id
// order are the rows of those events in their order. An edit's transaction begins before it takes
// the post's lock, so a row's edited_at does not pair it with its event: two edits can overlap,
// and the first then writes its row after the second began.
func historyEventsCount(post, states, rewrites, cut string) string {
	return `(select count(*) from (` + postEvents(post+".id", states) + `) r
		where r.type in ` + rewrites + ` and r.created_at >= ` + postHistoryBegan + ` and r.created_at <= ` + cut + `)`
}

// ownEvents is the select of the id, the type, the created_at, the payload and the actor of each
// event of the types that the SQL list types holds whose payload names, under key, the item whose
// id the expression id gives (id for a comment's, a message's or an ask's own events, ask_id for
// the follows of an ask), read from public.events in a subquery that OFFSET 0 keeps its own. A read
// of one item's events by that id whose where clause tests their time, or that orders or limits
// them, reads them through it and does that outside it, so the subquery names nothing but what
// the item's own index serves, keyed by the id, whose predicate the types imply:
// events_comment_state, events_message_state, events_ask_state or events_ask_follower. Where the
// index's predicate also holds created_at is not null (events_ask_state), dated is true and the
// subquery tests created_at > '-infinity', which every event passes: only a comparison of
// created_at in the where clause proves that predicate to the planner (migration
// 20261120004316). Written as created_at is not null, the test of a column that is not null,
// PostgreSQL 18.7 dropped it and read all of events for each ask. The range > '-infinity' is the
// whole log, which is no cheaper read through events_created_at than the item's own index. Two
// other indexes can serve a read that names more:
//   - The edit and delete types alone imply the predicate of events_post_text_changes, the index
//     of every post's text changes in event id order. A read that named them beside the order by
//     id and the limit could be planned on that index in id order, testing each event for the
//     post's id and expecting the limit to stop the scan early; for a post with no edit after the
//     cut, that read walks the whole index. So a read of a post's edits names its state types
//     here and tests the edit and delete types outside (rewriteAfterCut).
//   - events_created_at holds every event by its time. PostgreSQL keeps no statistics of an
//     expression of the payload (commentsShadow), so it takes an item to have hundreds of events,
//     and a comparison of created_at with the cut beside the item's id can read as the cheaper
//     scan through that index, every event on one side of the cut for each item: near the start
//     of the log, where few events are before the cut, a test of the events at the cut, and near
//     its end, where few are after it, a test of the events after it.
//
// The item's own index holds created_at, and a scan of it reads each event's row for its type or
// its payload anyway, so the tests outside the subquery read the rows a test inside it would. An
// order and a limit outside it do not stop that scan early: PostgreSQL pushes neither into a
// subquery it cannot flatten. So a read of the newest event at the cut or the first after it
// (commentsShadow, messagesShadow, asksShadow, anchorsAroundTheCut, AsksWordingUnknownStatement,
// CommentBodiesNotGivenStatement) fetches each of the item's state events, a few for each item,
// and sorts them, where with the tests inside, a scan of the index in id order could stop at the
// first event that passes the test of the cut.
func ownEvents(key, id, types string, dated bool) string {
	proof := ""
	if dated {
		proof = " and e.created_at > '-infinity'"
	}
	return `select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'` + key + `' = ` + id + `::text and e.type in ` + types + proof + `
			offset 0`
}

// postEvents is ownEvents of the comment or the message whose id the expression id gives, by the
// id in their payload, of the types that the SQL list types holds (its state types, or some of
// them), through events_comment_state or events_message_state.
func postEvents(id, types string) string { return ownEvents("id", id, types, false) }

// rewriteAfterCut is the select of the id and the created_at of the first edit or delete event
// (rewrites, a SQL list) after the cut (cut, a timestamptz literal or parameter) of the post whose
// row the alias post names; it answers no row where the post has none. It reads the post's state
// events (states, a SQL list that holds rewrites) through postEvents, and tests the type and the
// time, orders and limits outside it.
func rewriteAfterCut(post, states, rewrites, cut string) string {
	return `select r.id, r.created_at from (` + postEvents(post+".id", states) + `) r
		where r.type in ` + rewrites + ` and r.created_at > ` + cut + `
		order by r.id limit 1`
}

// postHistoryRows is the select of the rows of the typed history history (comments_history or
// messages_history) of the post whose id the expression id gives, which column holds, of the kinds
// that the SQL list kinds holds: the post's own events (postEvents) as the history keeps them, read
// through the history's index of a post's rows. A read of them tests the time, orders and limits
// outside it, as a read of postEvents does.
func postHistoryRows(history, column, id, kinds string) string {
	return `select h.* from public.` + history + ` h where h.` + column + ` = ` + id + ` and h.kind in ` + kinds
}

// historyRewriteAfterCut is rewriteAfterCut over the post's typed history: the event id and the
// created_at of the post's first edit or delete after the cut.
func historyRewriteAfterCut(post, history, column, states, rewrites, cut string) string {
	return `select r.event_id as id, r.created_at from (` + postHistoryRows(history, column, post+".id", states) + `) r
		where r.kind in ` + rewrites + ` and r.created_at > ` + cut + `
		order by r.event_id limit 1`
}

// historyRewritesCount is historyEventsCount over the post's typed history: the number of the
// post's edits and deletes that began at or after post_body_history began and at or before the
// cut, the time post_body_history began read as it is now.
func historyRewritesCount(post, history, column, states, rewrites, cut string) string {
	return `(select count(*) from (` + postHistoryRows(history, column, post+".id", states) + `) r
		where r.kind in ` + rewrites + ` and r.created_at >= ` + postHistoryBegan + ` and r.created_at <= ` + cut + `)`
}

// postBodyAtCut is the body a comment or a message had at the cut, by decision 2's one clock,
// the events', read from the post's typed history (history, which column keys). post is the row's
// alias; newest is the alias of the history row of its newest state event at the cut and later the
// alias of its first edit or delete after the cut (historyRewriteAfterCut; each with no row when
// there is none); states and rewrites are the post's state types and its edit and delete types
// (SQL lists). A post deleted at any time reads with no body (decision 14), as the present read
// gives it.
//
//   - No edit or delete after the cut: the row's body.
//   - The first such event began at or after post_body_history did: the body that event
//     replaced, the post_body_history row its transaction wrote, which the history copies onto
//     an edit or a delete of the post (replaced_body). The post's edits and deletes at the cut
//     since post_body_history began wrote the rows before it (historyRewritesCount), so it is the
//     copy after as many copies as those events, in the rows' own (edited_at, id) order: the
//     time decides only how many, and an edit's transaction begins before it takes the post's
//     lock, so two edits can overlap, and the first then writes its row after the second began.
//   - An edit made before post_body_history began (no row holds what it replaced): the payload
//     body of the newest event at the cut, unless that event cut it at 32,000 UTF-16 units
//     (body_truncated), which the answer names absent (reason T).
func postBodyAtCut(post, history, column, newest, later, states, rewrites, cut string) string {
	return `case
			when ` + post + `.deleted_at is not null then ''
			when ` + later + `.id is null then ` + post + `.body
			when ` + later + `.created_at >= ` + postHistoryBegan + ` then coalesce((
				select h.replaced_body from public.` + history + ` h
				where h.` + column + ` = ` + post + `.id and h.replaced_id is not null
				order by h.replaced_edited_at, h.replaced_id
				offset ` + historyRewritesCount(post, history, column, states, rewrites, cut) + ` limit 1), '')
			when coalesce(` + newest + `.body_truncated, false) then ''
			else coalesce(` + newest + `.payload_body, '')
		end`
}

// postEventBodyAtCut is postBodyAtCut's body at the cut for the payload derivations
// (commentsPayloadShadow, messagesPayloadShadow), by the same four cases, read from the post's
// events and from post_body_history itself. column is post_body_history's column that names the
// post; newest is the alias of its newest state event at the cut and later the alias of its first
// edit or delete event after the cut (rewriteAfterCut; each with no row when there is none). The
// body that an edit or a delete after post_body_history began replaced is the post_body_history
// row its transaction wrote: the post's edits and deletes at the cut since then wrote the rows
// before it (historyEventsCount), so it is the row after as many rows as those events.
func postEventBodyAtCut(post, column, newest, later, states, rewrites, cut string) string {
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
//
// Each entity with a typed history has its history reader here (ShadowsWith with every fill done).
func Shadows(cut Cut, tables ...string) string {
	return ShadowsWith(cut, store.AllHistoriesDone, tables...)
}

// ShadowsWith is Shadows with the shadow of each entity with a typed history chosen by histories,
// the set of history fills done: its history reader where histories holds the entity's fill, else
// its payload derivation (shadow).
func ShadowsWith(cut Cut, histories store.HistoryDone, tables ...string) string {
	var named [len(shadows)]bool
	for _, table := range tables {
		if index := shadowNamed(table, true); index >= 0 {
			named[index] = true
		}
	}
	return shadowList(cut, &named, histories)
}

// shadowList is the body of a WITH list that holds the shadow of each table that named marks, by
// its place in shadows, each written from the template histories chooses (shadowMember.template).
// It writes each member from its template into one buffer grown once to the list's length, so the
// list is one allocation beside the cut's literal.
func shadowList(cut Cut, named *[len(shadows)]bool, histories store.HistoryDone) string {
	literal := cut.Literal()
	length := 0
	for index := range shadows {
		if !named[index] {
			continue
		}
		if length > 0 {
			length += len(",\n")
		}
		template := shadowMembers[index].template(histories)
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
		parts := shadowMembers[index].template(histories).parts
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
	"document_block_texts": "Only the rows of the document's version at the cut, " +
		"for a version that document_indexed_versions holds.",
	"document_indexed_versions": "Only the rows of the document's version at the cut.",
	"document_search":           "Only the documents whose newest version at the cut is their present newest version.",
	"embeddings": "Only the windows of items that did not change after the cut, " +
		"embedded at or before the cut.",
	"graph_nodes": "Only a node's visibility, through the predicate refs.VisibleKind and refs.VisibleEnd bind: " +
		"which nodes the acting person may see is read as it stands now, so an answer at a cut gives no node " +
		"that person may not see today. The node and tuple store keeps no history of a node's visibility.",
	"people":         "Only current membership status, for project authorization at the cut.",
	"project_access": "Only current project grants, for project authorization at the cut.",
	"post_body_history": "In the payload derivations of the comments and messages shadows, which a read binds until that entity's history " +
		"fill is done, only the body that the first comment.edited, comment.deleted, message.edited or message.deleted event " +
		"of the post after the cut replaced, for an event at or after the time schema_migrations records for 20261110224508: " +
		"the row of the post, in edited_at and id order, after as many rows as the post has such events at the cut at or after that time. " +
		"Their history readers read the history's copies of these rows (comments_history, messages_history), not the table. " +
		"In the history read of one post, only the rows that the post's edit and delete events at the cut wrote: " +
		"the first rows in edited_at and id order, as many as the post has such events at or after that time " +
		"(CommentHistoryRowsAtCut, MessageHistoryRowsAtCut).",
	"search_text_versions": "Only the version of each item that held at the cut, which store.TextVersionsAt gives only for a cut " +
		"the keyword table's fill has reached: through store.TextVersions.SQL(), or, in a meaning arm at a cut, " +
		"as the version of the highest event_seq of those that started at or before the cut, the same version " +
		"(api's searchAsOfVersionThen).",
	"search_text_versions_spec": "Only through store.TextVersions.SQL(), for the rows of search_text_versions it names.",
	"text_trees": "Only the tree of a text the read shapes, keyed by that text's sum, in the display mode it reads it in, " +
		"at the display-tree version this build reads (api's displayTreeReader.storedTrees, through texttrees.Table.ReadKeys): " +
		"a tree is a function of its text alone and no write changes the tree of a sum, so a tree is as true to the cut as its text, " +
		"and an answer that leaves out a text it read as it stands now leaves out its tree with it (the block a reply names, " +
		"api's replyBlocksAtTheCut).",
}
