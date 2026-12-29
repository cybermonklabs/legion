package asof

import (
	"slices"
	"strings"
	"time"
)

// shadow is the definition of one table at a cut. Definition gives a statement that answers
// every column of Table, by name and type, as the table stood at the cut whose timestamptz
// literal it is given. Inside a definition every base table has its schema (public.events), so
// no shadow reads another shadow of the same WITH list by its name. Definition writes that
// literal as it is given, or not at all, since shadowList calls no Definition: it writes each
// shadow from its template (shadowTemplates), made once from Definition's text.
//
// Listed, where a table has one, is the same table for a statement that names the items it reads (ListAsks,
// ListComments): a definition that takes their states from the WITH member that List writes. It writes the
// literal as Definition does, for a template of its own (listedTemplates).
type shadow struct {
	Table      string
	Definition func(cut string) string
	List       *itemList
	Listed     func(cut string) string
}

// shadows are the shadowed tables, in the order Shadows writes them. Each one is the plan's
// decision 2 for its table. No definition reads another shadow: each reads public.<table>, and
// what it needs of another table at the cut it reads from public.events itself. It is an array,
// so that Bind marks the tables a statement names in an array of its length, with no allocation.
var shadows = [...]shadow{
	// An event exists at the cut when the transaction that wrote it began at or before the cut:
	// created_at is that transaction's start. The index events_created_at (created_at, id) holds
	// the events at the cut in its first key. The outbox columns stay as the row holds them
	// now. No cut read uses refused_destinations. Session answers counts a row of
	// event_recipients that the write did not write at the event's commit only where the event's
	// published_at is at or before the cut (CutReadTables).
	{Table: "events", Definition: createdByTheCut("events")},
	{Table: "issues", Definition: issuesShadow},
	{Table: "delivery_rank_issue_revisions", Definition: deliveryRankIssueRevisionsShadow},
	{Table: "issue_links", Definition: issueLinksShadow},
	{Table: "issue_external_links", Definition: issueExternalLinksShadow},
	{Table: "issue_components", Definition: issueComponentsShadow},
	{Table: "priority_tuples", Definition: priorityTuplesShadow},
	{Table: "projects", Definition: projectsShadow},
	{Table: "asks", Definition: asksShadow, List: &listedAsks, Listed: listedAsksShadow},
	{Table: "ask_followers", Definition: askFollowersShadow},
	{Table: "comments", Definition: commentsShadow, List: &listedComments, Listed: listedCommentsShadow},
	{Table: "messages", Definition: messagesShadow},
	{Table: "comment_deliveries", Definition: commentDeliveriesShadow, List: &listedComments, Listed: listedCommentDeliveriesShadow},
	{Table: "message_deliveries", Definition: messageDeliveriesShadow},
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

const cutSentinel = "\x00cut\x00"

type shadowTemplate struct {
	parts  []string
	length int
}

var shadowTemplates, listedTemplates = func() (templates, listed [len(shadows)]shadowTemplate) {
	for index, s := range shadows {
		templates[index] = templateOf(s)
		if s.Listed != nil {
			listed[index] = templateOf(shadow{Table: s.Table, Definition: s.Listed})
		}
	}
	return templates, listed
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
// comment_id. An ask's, a comment's or a message's own events are read by the ids that ownEvents
// finds for the item alone.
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

// historyEventsCount is the number of the edit and delete events of the post whose row the alias
// post names that began at or after post_body_history began and at or before the cut cut (a
// timestamptz literal or parameter), read from public.events, the log as it is now. It tests the type
// and the times outside the read of the post's events (ownEvents). The transaction of each such
// event wrote one history row, and the rows of a post in edited_at, id order are the rows of those
// events in their order. An edit's transaction begins before it takes the post's lock, so a row's
// edited_at does not pair it with its event: two edits can overlap, and the first then writes its
// row after the second began.
func historyEventsCount(post string, own postStates, cut string) string {
	return `(select count(*) from (` + own.events(itemID(post+".id")) + `) r
		where r.type in ` + own.rewrites + ` and r.created_at >= ` + postHistoryBegan + ` and r.created_at <= ` + cut + `)`
}

// ownEvents is the select of the id, the type, the created_at, the payload and the actor of the
// events of the types that the SQL list types holds, among those that the function keys finds for
// the items whose ids the SQL array ids holds. A policy keeps a request's own test of an id in the
// payload out of the partial index of the item's events, so the function searches that index as the
// owner (store.RowSecurityEventKeySQL) and gives the ids of the events the caller may read:
// dispatch_ask_state_event_keys, dispatch_comment_state_event_keys and
// dispatch_message_state_event_keys an item's own events, and dispatch_ask_follower_event_keys the
// follows of an ask. public.events is then read by its primary key, under its policy.
//
// The function reads the log as it is now, whatever the cut, so a read of the events at the cut or
// after it tests their time. It does that outside this subquery, which OFFSET 0 keeps its own, and
// orders and limits outside it too. Beside the ids, a comparison of created_at with the cut can read
// as the cheaper scan through events_created_at, every event on one side of the cut: near the start
// of the log a test of the events at the cut, and near its end a test of the events after it. An
// order by id with a limit can read as a walk of the primary key that expects to stop early, and the
// edit and delete types alone imply the predicate of events_post_text_changes, which holds every
// post's text changes in id order. The types are tested outside for the same reason: beside the ids
// they imply the predicate of the item's own partial index, which has no id first, so PostgreSQL
// would read the whole of it for the ids while it is small.
//
// A shadow names one item for each row it answers, since its definition does not know which rows the
// statement around it asks for, so it calls the function once for each such row. A statement that is
// given its ids names them all in one call (AskEventsAtCut, AskFollowersAt, stateAroundTheCut), and so
// does one that says which items it reads (ListAsks, ListComments).
func ownEvents(keys, ids, types string) string {
	return `select e.* from (
				select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
				where e.id = any(array(select found.id from public.` + keys + `(` + ids + `) found))
				offset 0) e
			where e.type in ` + types
}

func itemID(id string) string { return "array[" + id + "::text]" }

type postStates struct{ keys, states, creates, rewrites string }

func (own postStates) events(ids string) string { return ownEvents(own.keys, ids, own.states) }

// postAtCut is the select of one row from one read of the events of the post whose row the alias post names: whether its
// creating event began at or before the cut (cut, a timestamptz literal or parameter), the payload of its newest event
// then, and the id and the created_at of its first edit or delete after the cut. A post without such an event has null
// there.
func postAtCut(post string, own postStates, cut string) string {
	return `with own as materialized (` + own.events(itemID(post+".id")) + `)
		select exists (select from own r where r.type in ` + own.creates + ` and r.created_at <= ` + cut + `) as created,
			newest.payload, rewrite.id as rewrite_id, rewrite.created_at as rewritten_at
		from (select) one
		left join (select r.payload from own r where r.created_at <= ` + cut + ` order by r.id desc limit 1) newest on true
		left join (
			select r.id, r.created_at from own r
			where r.type in ` + own.rewrites + ` and r.created_at > ` + cut + `
			order by r.id limit 1
		) rewrite on true`
}

func (own postStates) stateAtCut(cut string) string {
	return `jsonb_build_array(
			coalesce(bool_or(ev.type in ` + own.creates + ` and ev.created_at <= ` + cut + `), false),
			max(ev.id) filter (where ev.created_at <= ` + cut + `),
			min(ev.id) filter (where ev.type in ` + own.rewrites + ` and ev.created_at > ` + cut + `),
			count(*) filter (where ev.type in ` + own.rewrites + ` and ev.created_at >= ` + postHistoryBegan + ` and ev.created_at <= ` + cut + `))`
}

func listedPostAtCut(state string) string {
	return `select known.created, newest.payload, rewrite.id as rewrite_id, rewrite.created_at as rewritten_at, known.rows_before
		from (
			select (held.state->>0)::boolean as created, (held.state->>1)::bigint as newest,
				(held.state->>2)::bigint as rewrite, (held.state->>3)::bigint as rows_before
			from (select ` + state + ` as state offset 0) held offset 0
		) known
		left join lateral (select e.payload from public.events e where e.id = known.newest limit 1) newest on true
		left join lateral (select e.id, e.created_at from public.events e where e.id = known.rewrite limit 1) rewrite on true`
}

type itemList struct {
	start, name string
	events      func(ids, cut string) string
	state       func(cut string) string
}

const listEnd = ` in one call */`

var (
	listedAsks = itemList{
		start: `/* the asks of `, name: "ask_states_at_the_cut", events: askEventsThrough, state: askStateOf,
	}
	listedComments = itemList{
		start: `/* the comments of `, name: "comment_states_at_the_cut", state: commentStates.stateAtCut,
		events: func(ids, _ string) string { return commentStates.events(ids) },
	}
)

func (l *itemList) idsIn(sql string) string {
	_, rest, _ := strings.Cut(sql, l.start)
	ids, _, _ := strings.Cut(rest, listEnd)
	return ids
}

// member writes one jsonb object from the id of each listed item to its state, which stateOf reads by its key. A row
// for each item would have to be joined, and PostgreSQL expects so few of them that it can read them all for each row.
// What reads a state casts its parts behind an offset 0: under the policy on events, a comparison with an expression may
// search no index.
func (l *itemList) member(ids, cut string) string {
	listed := `(select listed.ids from ` + l.name + `_ids listed)`
	return l.name + `_ids as materialized (select ` + ids + ` as ids),
	` + l.name + ` as materialized (
		select coalesce(jsonb_object_agg(item.id, item.state), '{}') as states
		from (
			select ev.item collate "C" as id, ` + l.state(cut) + ` as state
			from (
				select named.item, null::bigint as id, null::text as type, null::timestamptz as created_at
				from unnest(` + listed + `) named(item) where named.item is not null
				union all
				select own.payload->>'id', own.id, own.type, own.created_at from (` + l.events(listed, cut) + `) own
			) ev
			group by ev.item collate "C"
		) item
	)`
}

func (l *itemList) stateOf(id, cut string) string {
	states := `(select listed.states from ` + l.name + ` listed)`
	return `(case when ` + states + ` ? ` + id + `::text then ` + states + `->` + id + `::text
			else (select ` + l.state(cut) + ` from (` + l.events(itemID(id), cut) + `) ev) end)`
}

// postBodyAtCut is the body a comment or a message had at the cut, by decision 2's one clock,
// the events'. post is the row's alias and column post_body_history's column that names it;
// past is the alias of what its events say of it (postAtCut); rowsBefore is the number of its
// history rows at the cut (historyEventsCount). A post deleted at any time reads with no body
// (decision 14), as the present read gives it.
//
//   - No edit or delete after the cut: the row's body.
//   - The first such event began at or after post_body_history did: the body that event
//     replaced, the history row its transaction wrote. The post's edits and deletes at the cut
//     since the history began wrote the rows before it (historyEventsCount), so it is the row
//     after as many rows as those events.
//   - An edit made before that history began (no row holds what it replaced): the body of the
//     newest event at the cut, unless that event cut it at 32,000 UTF-16 units
//     (body_truncated), which the answer names absent (reason T).
func postBodyAtCut(post, column, past, rowsBefore string) string {
	return `case
			when ` + post + `.deleted_at is not null then ''
			when ` + past + `.rewrite_id is null then ` + post + `.body
			when ` + past + `.rewritten_at >= ` + postHistoryBegan + ` then coalesce((
				select h.body from public.post_body_history h
				where h.` + column + ` = ` + post + `.id
				order by h.edited_at, h.id
				offset ` + rowsBefore + ` limit 1), '')
			when coalesce((` + past + `.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(` + past + `.payload->>'body', '')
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
	return shadowList(cut, &named, "")
}

// shadowList is the body of a WITH list that holds the shadow of each table that named marks, by
// its place in shadows, in the form of Listed where sql names the items it reads.
func shadowList(cut Cut, named *[len(shadows)]bool, sql string) string {
	literal := cut.Literal()
	var written []*itemList
	var members [len(shadows)]string
	var templates [len(shadows)]*shadowTemplate
	length := 0
	for index := range shadows {
		if !named[index] {
			continue
		}
		if length > 0 {
			length += len(",\n")
		}
		template := &shadowTemplates[index]
		if items := shadows[index].List; items != nil {
			if ids := items.idsIn(sql); ids != "" {
				template = &listedTemplates[index]
				if !slices.Contains(written, items) {
					written = append(written, items)
					members[index] = items.member(ids, literal) + ",\n"
				}
			}
		}
		templates[index] = template
		length += len(members[index]) + template.length + (len(template.parts)-1)*len(literal)
	}
	var list strings.Builder
	list.Grow(length)
	for index, template := range templates {
		if template == nil {
			continue
		}
		if list.Len() > 0 {
			list.WriteString(",\n")
		}
		list.WriteString(members[index])
		list.WriteString(template.parts[0])
		for _, part := range template.parts[1:] {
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
	"delivery_intents": "The intents created at or before the cut by their post's own write, which names the event it appended beside them " +
		"and shares that event's created_at, whose attempt had no receipt at or before the cut, or, of a message, no receipt but those of attempts that a Retry in another mode replaced: " +
		"the attempt's shadow (comment_deliveries, message_deliveries) gives no state to an attempt that no receipt or reply at the cut dates (sessionanswers' pendingIntents); " +
		"where the attempt's shadow has no delivery mode, a listed message's mode comes from the newest intent of that post and target created by the cut, whoever wrote it. " +
		"Beside them, only the first try and the end of an attempt that the comment_deliveries or message_deliveries shadow gives failed at the cut, " +
		"where the intent ended at or before the cut (settled_at).",
	"message_blocks": "Only the node and the id of the block that a reply names, which the reply's own row names, " +
		"and the blocks of a message deleted at any time, whose blocks read removed with no text as the message reads deleted at the cut: " +
		"the block index rewrites a message's blocks with no event, so an answer leaves out the text of every other block that a reply names, and whether it is removed.",
	"message_send_request_keys": "Only the key of a message that the messages shadow gives at the cut, joined to it by the message's id: " +
		"the transaction that stores a direct Send writes its key, and no write changes or deletes it after it.",
	"document_blocks": "Only the nodes of a document whose newest version at the cut is its present newest version: " +
		"a search at a cut leaves out the href of an ask hit whose typed block is in a document that changed after the cut.",
	"document_block_texts": "Only the newest text of each block at or before the document's version at the cut, " +
		"where document_indexed_versions holds that version.",
	"document_indexed_versions": "Only whether the document's version at the cut is indexed.",
	"document_search":           "Only the documents whose newest version at the cut is their present newest version.",
	"event_recipients": "Only the rows of an event that the events shadow gives at the cut, joined to it by the event's id, " +
		"each where the write wrote it at the event's commit (at_commit), or else where the event's published_at is at or before the cut, " +
		"whenever the outbox's lookup path or the catch-up pass wrote that row, and nothing deletes a row a read can list " +
		"(sessionanswers' recipientsArm).",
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
	"text_trees": "Only the tree of a text the read shapes, keyed by that text's sum, in the display mode it reads it in, " +
		"at the display-tree version this build reads (api's displayTreeReader.storedTrees, through texttrees.Table.ReadKeys): " +
		"a tree is a function of its text alone and no write changes the tree of a sum, so a tree is as true to the cut as its text, " +
		"and an answer that leaves out a text it read as it stands now leaves out its tree with it (the block a reply names, " +
		"api's replyBlocksAtTheCut).",
}
