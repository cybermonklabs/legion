package rows

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/followrows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Column is a value that the selects of this package write, under its own name.
type Column string

const (
	ID              Column = "id"
	IssueKey        Column = "issue_key"
	ArtifactID      Column = "artifact_id"
	BlockArtifactID Column = "block_artifact_id"
	BlockID         Column = "block_id"
	Anchor          Column = "anchor"
	Author          Column = "author"
	Question        Column = "question"
	Options         Column = "options"
	Multiple        Column = "multiple"
	Kind            Column = "kind"
	Urgency         Column = "urgency"
	Approval        Column = "approval"
	AskedOf         Column = "asked_of"
	AskedOfBy       Column = "asked_of_by"
	AskedOfAt       Column = "asked_of_at"
	CreatedAt       Column = "created_at"
	EditedAt        Column = "edited_at"
	// Search is the index of the words by which an ask is found.
	Search Column = "search"

	// RowOpen, NodeOpen and Open are the three tests of an open ask: by its row, by its node and by
	// both. They differ while two builds run, when one build answers on the row before the node
	// follows. RowOpen reads no node, so a list that narrows by it first reads fewer of them.
	RowOpen  Column = "row_open"
	NodeOpen Column = "node_open"
	Open     Column = "open"

	// State and Answer are the graph's answer, or the row's for an ask with no node. AnswerText is
	// the words of Answer.
	State      Column = "state"
	Answer     Column = "answer"
	AnswerText Column = "answer_text"
	// AnsweredBy and AnsweredAt are who gave the graph's answer and when, and null where it has none.
	AnsweredBy Column = "answered_by"
	AnsweredAt Column = "answered_at"
	// RowState, RowAnswer and RowResolution are what the ask's row says, and NodeAnswer every fact
	// that its node holds of its answer. asks.ReadAnswer reads the row's and the node's together.
	RowState      Column = "row_state"
	RowAnswer     Column = "row_answer"
	RowResolution Column = "row_resolution"
	NodeAnswer    Column = "node_answer"
	// FoundText is the text that Search indexes, with the graph's answer in it, and FoundPieces the
	// pieces that it is joined from.
	FoundText   Column = "found_text"
	FoundPieces Column = "found_pieces"

	// Resolution is the ask's resolution as the graph holds it.
	Resolution Column = "resolution"
	// AnsweredAtText is AnsweredAt as it was written, and FirstAnsweredAtText the same of the first
	// answer that the ask holds since it last held none: a change of the answer leaves it, and an
	// ask that opens again and takes another answer starts it again. An ask whose row names no node
	// writes its row's AnsweredAtText.
	AnsweredAtText      Column = "answered_at_text"
	FirstAnsweredAtText Column = "first_answered_at_text"
	// Named is set for an ask whose row names its node.
	Named Column = "named"
	// Restorable is set for an ask that a reopen of its issue opens again.
	Restorable Column = "restorable"
	// IssueOpen is true for an ask on no issue.
	IssueOpen Column = "issue_open"
	// ProjectKey is the project of the ask's issue or document.
	ProjectKey Column = "project_key"
	// Person is whom the ask waits on: its recipient, else its issue's assignee, else its project's
	// default assignee.
	Person Column = "person"
	// Turn is whose turn it is, 'human' or 'agent'.
	Turn Column = "turn"
	// Moved is set for an approval request whose document changed after it was asked for.
	Moved Column = "moved"
	// Type is what a list shows the ask as: 'decision', 'approval' or 'question'.
	Type Column = "type"

	// IssueTitle, IssueStatus, IssueAssignee and IssuePriority are of the issue that the ask stands on, and the
	// priority is the issue's own. DocumentProject, DocumentSlug and DocumentName are of the document
	// that it stands on, and DocumentIssue is that document's issue.
	IssueTitle      Column = "issue_title"
	IssueStatus     Column = "issue_status"
	IssueAssignee   Column = "issue_assignee"
	IssuePriority   Column = "issue_priority"
	DocumentProject Column = "document_project"
	DocumentSlug    Column = "document_slug"
	DocumentName    Column = "document_name"
	DocumentIssue   Column = "document_issue"

	LastReplyAuthor Column = "last_reply_author"
	LastReplyAt     Column = "last_reply_at"

	// The documents that hold the ask's block, its anchor and its approval request.
	BlockDocument          Column = "block_document"
	BlockDocumentSlug      Column = "block_document_slug"
	BlockDocumentPrimary   Column = "block_document_primary"
	AnchorDocumentProject  Column = "anchor_document_project"
	AnchorDocumentSlug     Column = "anchor_document_slug"
	AnchorDocumentName     Column = "anchor_document_name"
	AnchorDocumentPrimary  Column = "anchor_document_primary"
	RequestDocumentProject Column = "request_document_project"
	RequestDocumentSlug    Column = "request_document_slug"
	RequestDocumentName    Column = "request_document_name"
	RequestDocumentPrimary Column = "request_document_primary"
)

// Bare are the columns of an ask's own row that asks.Scan reads, in its order.
var Bare = []Column{
	ID, IssueKey, ArtifactID, BlockID, BlockArtifactID, Author, Question, Options, Multiple, Urgency,
	Anchor, RowState, RowAnswer, RowResolution, CreatedAt, EditedAt, Kind, Approval, AskedOf, AskedOfBy, AskedOfAt,
}

// Placed are Bare and the documents that hold the ask's block, its anchor and its approval request.
var Placed = append(slices.Clone(Bare),
	BlockDocument, BlockDocumentSlug, BlockDocumentPrimary,
	AnchorDocumentProject, AnchorDocumentSlug, AnchorDocumentName, AnchorDocumentPrimary,
	RequestDocumentProject, RequestDocumentSlug, RequestDocumentName, RequestDocumentPrimary,
)

// Whole are the columns of an ask with all that asks.ScanShown reads of it, in its order.
var Whole = append(slices.Clone(Placed),
	LastReplyAuthor, LastReplyAt, Turn, Person, NodeAnswer,
	IssueTitle, IssueStatus, IssueAssignee, IssuePriority, DocumentProject, DocumentSlug, DocumentName,
)

// BareOf lists Bare from the select aliased ask, and WholeOf lists Whole.
func BareOf(ask string) string  { return listOf(ask, Bare) }
func WholeOf(ask string) string { return listOf(ask, Whole) }

func listOf(ask string, columns []Column) string {
	listed := make([]string, len(columns))
	for index, column := range columns {
		listed[index] = ask + `.` + string(column) + castOf(column)
	}
	return strings.Join(listed, `, `)
}

func castOf(column Column) string {
	switch column {
	case ID, ArtifactID, BlockArtifactID, BlockDocument:
		return `::text`
	}
	return ``
}

// OfTable lists columns as BareOf does, but from the table of asks itself, aliased a, with the joins
// that they need. It is for asks, which reads its table for its writes. The joins alias the documents
// that hold the ask's block, its anchor and its approval request ba, aa and pa.
func OfTable(columns []Column) (list, joins string) {
	listed := make([]string, len(columns))
	for index, column := range columns {
		listed[index] = definitions[column].sql + castOf(column)
	}
	return strings.Join(listed, `, `), joinsOf(columns)
}

func joinsOf(columns []Column, also ...lookup) (joins string) {
	var needed [len(lookups)]bool
	for _, read := range also {
		needed[read] = true
	}
	for _, column := range columns {
		for _, read := range definitions[column].reads {
			needed[read] = true
		}
	}
	for read, joined := range lookups {
		if needed[read] {
			joins += joined
		}
	}
	return joins
}

type lookup int

const (
	issue lookup = iota
	document
	reply
	blockDocument
	anchorDocument
	requestDocument
)

var lookups = [...]string{
	issue: `
		left join lateral (
			select i.key, i.title, i.status, i.assignee, i.priority, i.project_key, i.closed_at from issues i
			where i.key = a.issue_key limit 1
		) i on true`,
	document: `
		left join lateral (
			select ar.issue_key, ar.project_key, ar.session_id, ar.slug, ar.name from artifacts ar where ar.id = a.artifact_id limit 1
		) oa on true`,
	reply: `
		left join lateral (` + NewestReply + `) lr on true`,
	blockDocument:   documentLookup(`ba`, `a.block_artifact_id`),
	anchorDocument:  writtenDocumentLookup(`aa`, store.CastableUUID(`a.anchor->>'artifact_id'`)),
	requestDocument: writtenDocumentLookup(`pa`, `(a.approval->>'artifact_id')::uuid`),
}

func documentLookup(alias, id string) string {
	return documentWhere(alias, `where ar.id = `+id)
}

func writtenDocumentLookup(alias, id string) string {
	return documentWhere(alias, `join (select `+id+` as id offset 0) written on ar.id = written.id`)
}

func documentWhere(alias, found string) string {
	return `
		left join lateral (
			select ar.id, ar.issue_key, ar.project_key, ar.slug, ar.name, ar.is_primary from artifacts ar
			` + found + ` limit 1
		) ` + alias + ` on true`
}

const (
	ownerProject    = `coalesce(i.project_key, oa.project_key)`
	documentSession = `oa.session_id`

	ownerAssignee = `(select (select p.default_assignee from projects p where p.key = named_owner.project_key)
		from (select ` + ownerProject + ` as project_key offset 0) named_owner)`
)

var owner = []lookup{issue, document}

type definition struct {
	sql   string
	reads []lookup
}

var definitions = map[Column]definition{
	ID:                  {sql: `a.id`},
	IssueKey:            {sql: `a.issue_key`},
	ArtifactID:          {sql: `a.artifact_id`},
	BlockArtifactID:     {sql: `a.block_artifact_id`},
	BlockID:             {sql: `a.block_id`},
	Anchor:              {sql: `a.anchor`},
	Author:              {sql: `a.author`},
	Question:            {sql: `a.question`},
	Options:             {sql: `a.options`},
	Multiple:            {sql: `a.multiple`},
	Kind:                {sql: `a.kind`},
	Urgency:             {sql: `a.urgency`},
	AskedOf:             {sql: `a.asked_of`},
	AskedOfBy:           {sql: `a.asked_of_by`},
	AskedOfAt:           {sql: `a.asked_of_at`},
	Approval:            {sql: `a.approval`},
	AnsweredBy:          {sql: nodeAnswererOf(`a`)},
	AnsweredAt:          {sql: nodeAnsweredAtOf(`a`)},
	AnsweredAtText:      {sql: nodeAnsweredAtTextOf(`a`)},
	FirstAnsweredAtText: {sql: firstAnsweredAtTextOf(`a`)},
	CreatedAt:           {sql: `a.created_at`},
	EditedAt:            {sql: `a.edited_at`},
	Search:              {sql: `a.search`},
	State:               {sql: NodeStateOf(`a`)},
	Answer:              {sql: NodeAnswerJSONOf(`a`)},
	AnswerText:          {sql: nodeAnswerTextOf(`a`)},
	Resolution:          {sql: NodeResolutionOf(`a`)},
	RowState:            {sql: `a.state`},
	RowAnswer:           {sql: `a.answer`},
	RowResolution:       {sql: `a.resolution`},
	NodeAnswer:          {sql: NodeAnswerColumn(`a`)},
	Named:               {sql: `a.node_kind is not null and a.node_address is not null`},
	FoundText:           {sql: foundText},
	FoundPieces:         {sql: foundPieces},
	Restorable:          {sql: RestorableOf(`a`)},
	RowOpen:             {sql: RowOpenOf(`a`)},
	NodeOpen:            {sql: nodeOpenOf(`a`)},
	Open:                {sql: OpenOf(`a`)},
	IssueOpen:           {sql: IssueIsOpen, reads: []lookup{issue}},
	ProjectKey:          {sql: ownerProject, reads: owner},
	Person:              {sql: askedOfPerson(ownerAssignee), reads: owner},
	Turn:                {sql: WhoseTurn, reads: []lookup{reply}},
	Moved:               {sql: moved},
	Type: {sql: `case when a.block_id is not null and a.block_artifact_id is not null then 'decision'
			when a.kind = 'approval' then 'approval' else 'question' end`},
	IssueTitle:      {sql: `i.title`, reads: []lookup{issue}},
	IssueStatus:     {sql: `i.status::text`, reads: []lookup{issue}},
	IssueAssignee:   {sql: `i.assignee`, reads: []lookup{issue}},
	IssuePriority:   {sql: `i.priority`, reads: []lookup{issue}},
	DocumentProject: {sql: `oa.project_key`, reads: []lookup{document}},
	DocumentSlug:    {sql: `oa.slug`, reads: []lookup{document}},
	DocumentName:    {sql: `oa.name`, reads: []lookup{document}},
	DocumentIssue:   {sql: `oa.issue_key`, reads: []lookup{document}},
	LastReplyAuthor: {sql: `lr.author`, reads: []lookup{reply}},
	LastReplyAt:     {sql: `lr.created_at`, reads: []lookup{reply}},

	BlockDocument:          {sql: `ba.id`, reads: []lookup{blockDocument}},
	BlockDocumentSlug:      {sql: `ba.slug`, reads: []lookup{blockDocument}},
	BlockDocumentPrimary:   {sql: `ba.is_primary`, reads: []lookup{blockDocument}},
	AnchorDocumentProject:  {sql: `aa.project_key`, reads: []lookup{anchorDocument}},
	AnchorDocumentSlug:     {sql: `aa.slug`, reads: []lookup{anchorDocument}},
	AnchorDocumentName:     {sql: `aa.name`, reads: []lookup{anchorDocument}},
	AnchorDocumentPrimary:  {sql: `aa.is_primary`, reads: []lookup{anchorDocument}},
	RequestDocumentProject: {sql: `pa.project_key`, reads: []lookup{requestDocument}},
	RequestDocumentSlug:    {sql: `pa.slug`, reads: []lookup{requestDocument}},
	RequestDocumentName:    {sql: `pa.name`, reads: []lookup{requestDocument}},
	RequestDocumentPrimary: {sql: `pa.is_primary`, reads: []lookup{requestDocument}},
}

const moved = `a.kind = 'approval' and case when a.approval ? 'documents'
			then jsonb_path_exists(a.approval, '$.documents[*] ? (@.requested_version < @.version)')
			else jsonb_path_exists(a.approval, '$ ? (@.requested_version < @.version)') end`

// WhoseTurn is Turn for the ask aliased a and its newest reply (NewestReply) aliased lr. An ask
// whose turn no reply decides takes the turn it opened on (asks.turn): agent for a question that a
// person wrote in its issue's conversation tree and asked of nobody, until it is handed to a person
// (asks.HandTo), else a person's.
// The event-key function finds visible IDs first, and openings keeps the timestamp filter off events
// so that the request and owner both read those rows by primary key.
const WhoseTurn = `case
			when ` + moved + `
			then 'agent'
			when a.kind = 'approval' and lr.id = a.handed_back_reply_id then 'human'
			when a.state = 'open' and a.kind <> 'approval' and coalesce(lr.turn, a.turn) = 'agent'
			then case when exists (
				with openings as materialized (
					select e.created_at, e.payload from events e
					where e.id = any(array(select id from public.dispatch_ask_event_keys(array[a.id::text])))
						and e.type = 'ask.opened'
				)
				select from openings where payload ? 'withdrawn_answer'
					and created_at > coalesce(lr.created_at, '-infinity')
			) then 'human' else 'agent' end
			else coalesce(lr.turn, a.turn, 'human') end`

// ItemRoute is the page of the ask aliased a on the site. Its issue is aliased i and its project's
// document ar. The page of an issue lands an anchored ask on its document.
var ItemRoute = routeOf(`i.key`, `ar.project_key`, `ar.slug`)

// OwnRoute is ItemRoute for a select of this package aliased a that writes IssueKey, DocumentProject
// and DocumentSlug, with no issue and no document joined beside it.
var OwnRoute = routeOf(`a.issue_key`, `a.document_project`, `a.document_slug`)

func routeOf(issue, project, document string) string {
	return `case
	when ` + issue + ` is not null then '/issues/' || ` + issue + ` || '/asks/' || a.id::text
	else '/projects/' || ` + project + ` || '/documents/' || ` + document + ` || '?ask=' || a.id::text
end`
}

// Seen is a select, to stand in a FROM, of the asks that the viewer bound at viewer may open:
// those of the projects they read, and an ask on a file of an agent's conversation for a party to
// that conversation. It writes the columns named and reads nothing for another, since a column
// that a list does not use would still cost it a read of each ask.
func Seen(viewer string, columns ...Column) string {
	return selectOf(`
		where `+access.OwnedRowClause(ownerProject, documentSession, viewer), columns)
}

var presentTables = regexp.MustCompile(`\bfrom (asks|issues|artifacts|projects|comments|graph_tuples|artifact_deletions|events) `)

// Now makes a select of this package read the present tables while the request reads a past time.
func Now(selected string) string {
	return presentTables.ReplaceAllString(selected, `from public.$1 `)
}

// Judged is Seen without its rule, for a caller that judges each ask itself,
// or has judged the issue or the document that the ask stands on.
func Judged(columns ...Column) string {
	return selectOf(``, columns)
}

// Unchecked is Judged for work of the server itself, and for a list that tells of asks which nobody
// checks the reader against.
func Unchecked(columns ...Column) string {
	return selectOf(``, columns)
}

func selectOf(where string, columns []Column) string {
	var judged []lookup
	if where != `` {
		judged = owner
	}
	selected := make([]string, len(columns))
	for index, column := range columns {
		defined, ok := definitions[column]
		if !ok {
			panic(fmt.Sprintf("asks/rows: no column %q", column))
		}
		selected[index] = `(` + defined.sql + `) as ` + string(column)
	}
	return `(
		select ` + strings.Join(selected, `,
			`) + `
		from asks a` + joinsOf(columns, judged...) + where + `)`
}

// Sight is a select, to stand in a FROM, of the id of each ask and, as sees, whether the viewer
// bound at viewer may open it.
func Sight(viewer string) string {
	return `(
		select a.id, ` + access.OwnedRowClause(ownerProject, documentSession, viewer) + ` as sees
		from asks a` + lookups[issue] + lookups[document] + `)`
}

const (
	FollowersUnchecked = followrows.Unchecked
	SnoozedUnchecked   = `(select login, ask_id, snoozed_until from user_ask_snooze)`
)

// FollowersOfUnchecked selects the sessions that follow each of the asks whose ids are in the array ids, for
// asks.ScanFollower.
func FollowersOfUnchecked(ids string) string {
	return `
		select f.ask_id::text, f.session_id, f.since
		from ask_followers f
		where f.ask_id = any(` + ids + `)
		order by f.ask_id, f.since, f.session_id`
}

// AnswerEvents selects columns of the events in which a person answered an ask themselves, aliased
// e in from and narrowed by filter. A retried request appends its answer again, so of the events
// with one ask and time it takes the first.
func AnswerEvents(columns, from, filter string) string {
	const key = `e.payload->>'id', e.payload->'answer'->>'at'`
	return `select distinct on (` + key + `) ` + columns + `
		from ` + from + `
		where e.type = 'ask.answered' and e.actor->>'kind' = 'user'
		  and e.actor->>'id' = e.payload->'answer'->>'user' and ` + filter + `
		order by ` + key + `, e.id asc`
}

var askStateTypes = `('` + strings.Join(asof.AskStateTypes(), `', '`) + `')`

// EventsOf is the from item e of one ask's events of types, a SQL list, by the ask's id, which the
// expression ask gives. The inner select names every type of events_ask_state, and offset 0 keeps
// types and the caller's tests of the issue and the actor out of it. Inside, they would prove the
// predicate of another partial index, as answers alone prove that of events_issue_ask_turns, and a
// plan can AND that index with the ask's and read all of it for each ask. Every event passes the
// test of created_at, which proves the rest of the predicate of events_ask_state. Written as
// `created_at is not null`, PostgreSQL drops it, as the column is not null, and then proves nothing.
func EventsOf(ask, types string) string {
	return `(
			select * from (
				select e.id, e.seq, e.issue_key, e.type, e.created_at, e.actor, e.payload from events e
				where e.payload->>'id' = ` + ask + `::text and e.type in ` + askStateTypes + ` and e.created_at > '-infinity'
				offset 0
			) e
			where e.type in ` + types + `
		) e`
}

// PersonRepliesOf is a select, to stand in a FROM, of the events that created a person's replies to the ask
// whose id the expression ask gives, each of which left the ask waiting on its agent. It finds them through
// the comments. The index of events by a reply's ask, events_workflow_person_ask_reply, needs the issue and
// the kind of actor, and those two also prove the predicate of events_issue_person_events, which a plan can
// then read whole for each ask. Each offset 0 keeps every test but the key and the type out of its select,
// for the same reason. The author and the turn of the comment spare the events of an agent's replies.
func PersonRepliesOf(ask string) string {
	return `(
			select e.* from (
				select c.id, c.author, c.turn from comments c where c.ask_id = ` + ask + ` offset 0
			) c cross join lateral (
				select e.id, e.seq, e.issue_key, e.type, e.created_at, e.actor, e.payload from events e
				where e.payload->>'id' = c.id::text and e.type = 'comment.created' offset 0
			) e
			where c.author->>'kind' = 'user' and c.turn = 'agent'
		) e`
}

// RowOpenAsksUnchecked is a select, to stand in a FROM, of the asks that are open by their row, for the
// people in the threads of an issue's open asks (events.IssueLoginsOf).
var RowOpenAsksUnchecked = `(select a.id, a.issue_key from asks a where ` + RowOpenOf(`a`) + `)`

// ReachesUnchecked selects, for each ask whose id $1 holds (text[]), the session that claimed its issue and the
// role that the issue is routed to, for asks.ScanReach.
var ReachesUnchecked = `
		select a.id::text,
			case when i.claimed_by->>'kind' = 'session' then nullif(i.claimed_by->>'id', '') end,
			nullif(i.route, '')
		from ` + Judged(ID, IssueKey) + ` a
		left join issues i on i.key = a.issue_key
		where a.id = any($1::uuid[])`
