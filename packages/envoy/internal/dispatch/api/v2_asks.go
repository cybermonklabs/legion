package api

// v2_asks.go is the asks of /api/v2 (R1 of dispatch://INFRA-4071/spec).
// A read of an ask answers the
// ask row, askV2 (J4, J24); the writes but a follower's answer its core, askWriteV2, without
// what include= adds; a follow answers the follower and an unfollow 204; and a write runs the
// work its /api/v1 route runs, each path object checked first and answered with its own 404
// (R7).

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// The authorities of the ask rows (authorities_v2.go): a value that reads or
// writes as a person needs the person scope.
var (
	askMarkAuthority = authorityRule{
		Where: authorityWhere{In: partQuery, Name: "include"}, Value: "mark", Scopes: routeScopeSet{model.ScopePerson},
	}
	askWaitingOnMeAuthority = authorityRule{
		Where: authorityWhere{In: partQuery, Name: "waiting_on"}, Value: "me", Scopes: routeScopeSet{model.ScopePerson},
	}
	askAskedOfAuthority = authorityRule{
		Where: authorityWhere{In: partBody, Name: "asked_of"}, Scopes: routeScopeSet{model.ScopePerson},
	}
	askAnsweredAuthority = authorityRule{
		Where: authorityWhere{In: partBody, Name: "state"}, Value: "answered", Scopes: routeScopeSet{model.ScopePerson},
	}
	askDeclinedAuthority = authorityRule{
		Where: authorityWhere{In: partBody, Name: "state"}, Value: "declined", Scopes: routeScopeSet{model.ScopePerson},
	}
)

// The refusals of an ask's writes.
var (
	askInvalidRefusal      = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
	askBlockMissingRefusal = apicode.Refusal{Condition: apicode.AskBlockMissing, Code: apicode.TargetNotFound}
)

// askOpenRefusals are the refusals of the ask a document's or an issue's ask list opens (openAsk),
// with more, the route's own, after them.
func askOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		undeclaredKeyRefusal, valuePastBoundRefusal, anchorInvalidRefusal, artifactNotDocumentRefusal,
		askInvalidRefusal, assigneeNotSignedInRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
	}...), more...)
}

// The refusals of a follow and an unfollow of an ask (changeAskFollowerV2, askFollowerActor).
var (
	followerSessionBlankRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionBlank, Code: apicode.FollowerInput}
	followOfAnotherSessionRefusal = apicode.Refusal{Condition: apicode.FollowOfAnotherSession, Code: apicode.FollowerForbidden}
)

// askRowText is what a description of a route answering asks says of the row it answers.
const askRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names), the priority its issue resolves to (resolved_priority: its own, else " +
	"that of the nearest issue above it that has one) and the key of the issue that comes from (priority_from, " +
	"null where it is the issue's own), those two always present and null on a project document's ask, which " +
	"has no issue; include=thread adds its thread and include=mark (the person scope) the caller's mark on it."

func v2AskIDs() *idRoute { return &idRoute{Kind: "ask", NotFound: apicode.AskNotFound} }

// v2AskList is the List of the ask lists: no bounds of their own, so 50 and 200
// (listBounds.limits), which each list's description words its page from.
var v2AskList = listBounds{}

// askWriteV2 is the ask a /api/v2 write of one answers and the core of a read of one (askV2): the
// ask as the dashboard reads it (shapedAsk) with what the lists read beside it at top
// level. A write never answers the members include= adds to a read, its thread and the caller's
// mark (completeWrittenAskV2), so its type holds neither and the document states what the write
// answers (dispatch://INFRA-4071/spec R6); so no answer a write's key keeps can hold a reply's
// block (TestEveryKeyedAnswerThatCanHoldAReplyBlockIsReadAfresh). It is a type of its own, so no
// /api/v1 shape's tags change (R3).
type askWriteV2 struct {
	shapedAsk
	// OpenedEventID is the id of the ask's ask.opened event: a value, where
	// model.Ask's is a pointer the /api/v1 document leaves optional (R6). A read that finds none
	// is the server's fault, and answers 500 naming the ask in the log (completeAsksV2).
	OpenedEventID int64 `json:"opened_event_id"`
	// Ref is the ask's dispatch:// address, under its issue or the project document that owns it
	// (refs.AskRef), and "" for an ask no address names.
	Ref string `json:"ref"`
	// Issue is the ask's issue, and Document its project document; the other is null.
	Issue    *inboxIssue    `json:"issue"`
	Document *inboxDocument `json:"document"`
	// Priority is the ask's issue's priority, null for one with none and for a document's ask.
	Priority *int `json:"priority"`
	// LastReply is the newest reply in the ask's thread, null for an ask nobody has replied to.
	LastReply *model.AskLastReply `json:"last_reply"`
	// QuestionBlockID is, on a read of a source's question map (source=), the `:::ask{#id}` block
	// of the source's document this row is the ask of: the block a #id in the source's text names,
	// which a copy of an ask in another block holds under an id of its own.
	QuestionBlockID string `json:"question_block_id,omitempty"`
	// ScopeArtifactID is the document whose question map the ask is in, read with the row
	// (askScopeColumn): the document its block is on, else the one its anchor names, else the one
	// that owns it, else its issue's spec, as every ask.* event names it
	// (model.AskEventPayload.ScopeArtifactID). Absent for an ask on no document. A keyed repeat of
	// a write answers the bytes its key kept, so the repeat of a write made before the field
	// carries none.
	ScopeArtifactID string `json:"scope_artifact_id,omitempty"`
}

// askV2 is the ask row of /api/v2's reads (the route map's J4 and J24): the ask as a write
// answers it (askWriteV2), the priority its issue resolves to, and the members include= adds.
// Its wording, its anchor and its approval are the read's own (v2_cut_members.go), so a read at a
// cut can leave out what the records at the cut do not give of them (asof.AbsentFields), and a
// write's answer (askWriteV2) keeps its own.
type askV2 struct {
	askWriteV2
	// ResolvedPriority and PriorityFrom are the ask's issue's (model.Issue's), null on a project
	// document's ask, which has no issue. A write's answer (askWriteV2) carries neither.
	ResolvedPriority *int    `json:"resolved_priority"`
	PriorityFrom     *string `json:"priority_from"`
	// Question, Options, Multiple and Urgency are the ask's wording, which a cut leaves out where a
	// restore changed it with no event (holdWording sets each).
	Question *string `json:"question,omitempty"`
	*AskOptionsV2
	Multiple *bool   `json:"multiple,omitempty"`
	Urgency  *string `json:"urgency,omitempty"`
	// Anchor is the ask's anchor, null for none, and Approval what an approval ask names.
	Anchor   *anchorV2      `json:"anchor"`
	Approval *askApprovalV2 `json:"approval,omitempty"`
	// Thread is the ask's thread, with include=thread: thread as read, answered once the request's
	// reader has resolved its trees (answerThreadsV2).
	Thread *askThreadV2 `json:"thread,omitempty"`
	thread *askThread
	// Mark is the caller's mark on the ask, with include=mark.
	Mark *askMarkV2 `json:"mark,omitempty"`
}

// holdWording sets the members of the row that are the read's own from its ask, once its shape is
// taken (shapedAsk.shape): the options are the shaped ones, whose trees the request's reader
// resolves into them.
func (row *askV2) holdWording() {
	question, multiple, urgency := row.Ask.Question, row.Ask.Multiple, row.Ask.Urgency
	row.Question, row.Multiple, row.Urgency = &question, &multiple, &urgency
	row.AskOptionsV2 = &AskOptionsV2{Options: row.shapedAsk.Options}
	row.Anchor = newAnchorV2(row.Ask.Anchor)
	row.Approval = newAskApprovalV2(row.Ask.Approval)
}

// answerThreadsV2 answers the thread each row read (askV2.thread), once the request's reader has
// resolved its trees.
func answerThreadsV2(rows []askV2) {
	for index := range rows {
		rows[index].Thread = newAskThreadV2(rows[index].thread)
	}
}

// askMarkV2 is the caller's own mark on an ask, as a mark of the caller's reads (the route map's
// section (e)).
type askMarkV2 struct {
	Kind         string  `json:"kind"`
	ID           string  `json:"id"`
	SnoozedUntil *string `json:"snoozed_until"`
}

// askListV2Query is GET /api/v2/asks's query.
type askListV2Query struct {
	pageQuery
	// State is open, answered, resolved or all; none is open, or all with Source.
	State string `query:"state" enum:"open,answered,resolved,all"`
	// Project keeps the asks of these projects.
	Project []string `query:"project"`
	// WaitingOn is me, a person's email, or none: the asks no step names anybody for.
	WaitingOn queryFilter[string] `query:"waiting_on"`
	// AuthorSession keeps the asks one session asked.
	AuthorSession string `query:"author_session"`
	// Source is `<kind>:<id>`, a reference source whose document's question map the list reads.
	Source string `query:"source"`
	// From and To window created_at.
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
	// Include adds thread, which renders each listed row whole (renders), and mark.
	Include []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
	// Sort is priority (the Inbox's order: the priority each ask's issue resolves to first, in
	// every state) or created_at.
	Sort querySort `query:"sort" enum:"priority,created_at" default:"priority"`
	// AsOf is the cut the route answers as of (asOfQuery, asOfGate).
	AsOf string `query:"as_of"`
}

// askListV2 is the body GET /api/v2/asks answers.
type askListV2 struct {
	page[askV2]
	Count          int     `json:"count"`
	WaitingOnHuman int     `json:"waiting_on_human"`
	WaitingOnAgent int     `json:"waiting_on_agent"`
	AsOf           string  `json:"as_of"`
	Document       *string `json:"document,omitempty"`
}

// askReadV2Query is GET /api/v2/asks/{id}'s query.
type askReadV2Query struct {
	Include []string `query:"include,comma" enum:"thread,mark"`
	// AsOf is the cut the route answers as of (asOfQuery, asOfGate).
	AsOf string `query:"as_of"`
}

// issueAsksV2Query is GET /api/v2/issues/{key}/asks's query.
type issueAsksV2Query struct {
	pageQuery
	State string `query:"state" enum:"all,open,answered,resolved" default:"all"`
	// Include adds thread, which renders each listed row whole (renders), and mark.
	Include []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
	// AsOf is the cut the routes answer as of (asOfQuery, asOfGate).
	AsOf string `query:"as_of"`
}

// editAskV2Input is PATCH /api/v2/asks/{id}'s body: a reword, editAskInput's fields, or a hand-on,
// asked_of.
type editAskV2Input struct {
	editAskInput
	AskedOf *string `json:"asked_of"`
}

// answerAskStateInput is the answered arm of PUT /api/v2/asks/{id}/state: answerAskInput's fields.
type answerAskStateInput struct {
	State string `json:"state"`
	answerAskInput
}

// resolveAskStateInput is the resolved and the retracted arm of PUT /api/v2/asks/{id}/state: the
// reason the ask closes without an answer.
type resolveAskStateInput struct {
	State  string       `json:"state"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

// declineAskStateInput is the declined arm of PUT /api/v2/asks/{id}/state: the person's optional
// reason.
type declineAskStateInput struct {
	State  string       `json:"state"`
	Reason *string      `json:"reason"`
	Actor  *model.Actor `json:"actor"`
}

// askV2Include is what a read of asks adds to each row (include, J1).
type askV2Include struct {
	thread bool
	// markOf is the canonical login whose mark each row carries, "" for none.
	markOf string
}

// askIncludeOf reads include's members: thread, and mark, which is the caller's own and so needs
// the person the caller acts for (actingPerson, which the row's authority has already held to the
// person scope). It writes a refusal itself and answers false.
func (s *server) askIncludeOf(w http.ResponseWriter, r *http.Request, include []string) (askV2Include, bool) {
	read := askV2Include{thread: slices.Contains(include, "thread")}
	if slices.Contains(include, "mark") {
		person, ok := s.actingPerson(w, r)
		if !ok {
			return askV2Include{}, false
		}
		read.markOf = person.ID
	}
	return read, true
}

// askV2Read is one statement over the asks a /api/v2 read lists.
type askV2Read struct {
	conditions []string
	arguments  []any
	order      string
	// markOf is the login whose snooze each row carries (include=mark), "" for none.
	markOf string
	// writeBack says the statement is a write's read-back (writtenAskRowsV2), whose answer
	// (askWriteV2) drops the resolved priority, so it makes no priority walk and reads none.
	writeBack bool
	// scopeFor is the reader each row names the document of its texts for
	// (askReaderScopeColumn), nil on the read of a write's answer, which names none.
	scopeFor *model.Actor
}

// argument binds value and answers its placeholder.
func (read *askV2Read) argument(value any) string {
	read.arguments = append(read.arguments, value)
	return "$" + strconv.Itoa(len(read.arguments))
}

// where adds a condition every row meets.
func (read *askV2Read) where(condition string) {
	read.conditions = append(read.conditions, condition)
}

// clause is the conditions joined, true for none.
func (read askV2Read) clause() string {
	if len(read.conditions) == 0 {
		return "true"
	}
	return strings.Join(read.conditions, " and ")
}

// askV2Columns are what a /api/v2 read of asks selects beyond askReadColumns, off askReadFrom's
// joins and askScopeJoin's. It is a var, as askScopeColumn is.
var askV2Columns = `, i.key, i.title, i.assignee, i.priority, ar.project_key, ar.slug, ar.name, ` + askScopeColumn

// askV2Rows reads the rows read lists, in its order, one page of them where page is given and
// every one where it is nil. A row is the ask as askReadColumns reads it with what askV2Columns
// adds, the priority its issue resolves to, the caller's snooze where read carries a mark, and
// the ask's scope for read.scopeFor where it names a reader (askReaderScopeColumn);
// completeAsksV2 fills in the rest.
//
// The resolved priority is listInbox's: `subjects` is the issues of every ask read's clause
// selects, not only the page's, so the walk (refs.IssuePriorityTerms) climbs once for the
// statement, and an order by the resolved priority (askListOrder) reads it on every row it sorts.
// The clause is the read's own, askStateCondition's literal state in it, so the open asks' partial
// index stays eligible inside `subjects` too. Every condition of a clause reads the ask, its
// issue, its document and their project alone (askedOfPersonJoins). A write's read-back
// (writeBack) makes no walk and reads both null, since its answer drops them.
func (s *server) askV2Rows(ctx context.Context, q queryer, read askV2Read, page *pageQuery) ([]askV2, error) {
	read.arguments = slices.Clone(read.arguments)
	walk, priority, priorityJoin := ``, `null::int, null::text`, ``
	if !read.writeBack {
		walk = `with recursive subjects as (
			select distinct i.key
			from asks a` + askedOfPersonJoins + `
			where ` + read.clause() + ` and i.key is not null
		), ` + refs.IssuePriorityTerms + `
		`
		priority = refs.IssuePriorityColumns
		priorityJoin = `
		` + refs.IssuePriorityJoin
	}
	snooze, snoozeJoin := `null::timestamptz`, ``
	if read.markOf != "" {
		snooze = `sn.snoozed_until`
		snoozeJoin = `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = ` + read.argument(read.markOf)
	}
	scope := ``
	if read.scopeFor != nil {
		read.arguments = append(read.arguments, refs.VisibilityArg(*read.scopeFor))
		scope = `, ` + askReaderScopeColumn(len(read.arguments))
	}
	statement := walk + `select ` + askReadColumns + askV2Columns + `, ` + priority + `, ` + snooze + scope + `
		` + askReadFrom + askScopeJoin + priorityJoin + snoozeJoin + `
		where ` + read.clause() + `
		order by ` + read.order
	if page != nil {
		statement += ` limit ` + read.argument(page.Limit) + ` offset ` + read.argument(page.Offset)
	}
	rows, err := q.Query(ctx, statement, read.arguments...)
	if err != nil {
		return nil, fmt.Errorf("read the asks: %w", err)
	}
	defer rows.Close()
	listed := []askV2{}
	// Every target is set at each scan, a pointer to nil for a null, so one list serves every
	// row; the row itself starts from zero, since a field below is set only where it applies.
	var row askV2
	var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName, scopeArtifact, askScope *string
	var snoozedUntil *time.Time
	extra := []any{&issueKey, &issueTitle, &issueAssignee, &row.Priority,
		&documentProject, &documentSlug, &documentName, &scopeArtifact, &row.ResolvedPriority, &row.PriorityFrom, &snoozedUntil}
	if read.scopeFor != nil {
		extra = append(extra, &askScope)
	}
	for rows.Next() {
		row = askV2{}
		ask, reply, err := scanAskRead(rows, extra...)
		if err != nil {
			return nil, err
		}
		if read.scopeFor != nil {
			ask.Scope = model.ScopeNamed(askScope)
		}
		row.Ask, row.LastReply, row.ScopeArtifactID = ask, reply, deref(scopeArtifact)
		if issueKey != nil {
			row.Issue = &inboxIssue{Key: *issueKey, Title: *issueTitle, Assignee: issueAssignee}
		}
		if documentProject != nil {
			row.Document = &inboxDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
		}
		if read.markOf != "" {
			row.Mark = &askMarkV2{Kind: "ask", ID: ask.ID}
			if snoozedUntil != nil {
				stamp := timestampValue(*snoozedUntil)
				row.Mark.SnoozedUntil = &stamp
			}
		}
		listed = append(listed, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the asks: %w", err)
	}
	return listed, nil
}

// completeAsksV2 fills in what every row of rows a read of asks lists carries beyond its read
// (askV2Rows): its identity event, its backlink count, its part ids and its rewrite
// (prepareAsksV2), its address and its trees (finishAsksV2), its anchor's block position on the
// read of one ask (single) alone, at no cut, and the thread where include asks for it, read with
// the rows' texts through one reader, so the texts are one query and one store. It reads them as
// who, the caller's credential as a read of the graph takes it (actingReader, requestReader),
// which its caller resolves rather than this, the reader the rows' scopes name where their read
// named one (askV2Read.scopeFor). At a cut each loader reads what the records at the cut give,
// and the read names what they do not give once the rows are complete (asksV2AtTheCut).
func (s *server) completeAsksV2(ctx context.Context, r *http.Request, who model.Actor, rows []askV2, thread, single bool) error {
	if err := s.prepareAsksV2(ctx, who, rows, single); err != nil {
		return err
	}
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	if thread {
		ids := make([]string, len(rows))
		for index := range rows {
			ids[index] = rows[index].ID
		}
		threads, err := s.loadAskThreads(ctx, who, ids, reader)
		if err != nil {
			return err
		}
		// loadAskThreads reads no answers (an Inbox row is an open ask), so they are merged here,
		// as an issue's ask list merges them (attachIssueAskThreads).
		answers, err := s.loadAskAnswersByAsk(ctx, s.deps.Store.Pool, ids)
		if err != nil {
			return err
		}
		for index := range rows {
			read := threads[rows[index].ID]
			read.Answers = askAnswerReads(answers[rows[index].ID], reader)
			rows[index].thread = &read
		}
	}
	if err := finishAsksV2(rows, reader); err != nil {
		return err
	}
	reader.resolve()
	answerThreadsV2(rows)
	return nil
}

// completeWrittenAskV2 fills in what the ask a write answers carries beyond what writtenAskRowsV2
// reads, as GET /api/v2/asks/{id} reads it with no include: its anchor's block position, its
// identity event's id, its address and its trees - never its thread, whose read ends with a
// listener call that may store the routes it read (loadAskReaches), so a write's read-back reaches
// no write of its own outside the transactions that marked the write's key
// (TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks). A write runs it once its
// transaction has committed: the position is the document service's to read and the trees are
// read off any transaction of the caller's, and neither fails the answer - an anchor read fails
// only with the request's context (anchorBlock), and a row with no ask.opened event, which the
// write itself appended, is the server's fault (finishAsksV2).
func (s *server) completeWrittenAskV2(ctx context.Context, r *http.Request, rows []askV2) (askWriteV2, error) {
	if err := s.anchorAsksV2(ctx, rows); err != nil {
		return askWriteV2{}, err
	}
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	if err := finishAsksV2(rows, reader); err != nil {
		return askWriteV2{}, err
	}
	reader.resolve()
	return rows[0].askWriteV2, nil
}

// prepareAsksV2 fills in the identity event, the inbound backlink count, the part ids and the
// rewrite a list of asks batches (loadAskReadDetails), and the anchor's block position on the read
// of one ask (single), which a read at a cut does not read: the block's place is the live
// document's, which the read at the cut leaves out where it can be one (asksV2AtTheCut), as GET
// /api/v1/asks/{id} at a cut reads no document for it (anchorAtTheCut).
func (s *server) prepareAsksV2(ctx context.Context, who model.Actor, rows []askV2, single bool) error {
	if err := loadAskReadDetails(ctx, s.deps.Store.Pool, who, askV2Pointers(rows)); err != nil {
		return err
	}
	if _, atCut := asof.CutFrom(ctx); single && !atCut {
		return s.anchorAsksV2(ctx, rows)
	}
	return nil
}

// askV2Pointers addresses each row's ask in place, which loadAskDetails or loadAskReadDetails
// fills.
func askV2Pointers(rows []askV2) []*model.Ask {
	pointers := make([]*model.Ask, len(rows))
	for index := range rows {
		pointers[index] = &rows[index].Ask
	}
	return pointers
}

// anchorAsksV2 fills in each row's anchor block position (anchorBlock).
func (s *server) anchorAsksV2(ctx context.Context, rows []askV2) error {
	for index := range rows {
		position, err := s.anchorBlock(ctx, rows[index].Ask.Anchor)
		if err != nil {
			return err
		}
		rows[index].AnchorPosition = position
	}
	return nil
}

// finishAsksV2 gives every row its identity event's id, its address and its trees, registered
// with reader for its caller to resolve. A row whose read found no opened event is the server's
// fault, never an answer without the id (dispatch://INFRA-4071/spec R6).
func finishAsksV2(rows []askV2, reader *displayTreeReader) error {
	for index := range rows {
		row := &rows[index]
		if row.Ask.OpenedEventID == nil {
			return fmt.Errorf("the /api/v2 read of ask %s found no ask.opened event id, which every ask row carries", row.ID)
		}
		row.OpenedEventID = *row.Ask.OpenedEventID
		row.Ref = askV2Ref(*row)
		// The row's shape is taken once the ask is final: loadAskDetails has just written the
		// part ids of its options and of its answer into the row these fields stand in front of.
		row.shape(reader)
		row.holdWording()
	}
	return nil
}

// askV2Ref is the dispatch:// address of the ask row holds, as a writer of an ask's address
// writes it (refs.AskRef): under its issue, or under the project document that owns it.
func askV2Ref(row askV2) string {
	ref := text.Ref{Kind: "ask", ID: row.ID}
	switch {
	case row.IssueKey != nil:
		ref.IssueKey = *row.IssueKey
	case row.Document != nil:
		ref.Project, ref.Document = row.Document.Project, row.Document.Slug
	}
	return refs.AskRef(ref)
}

// askV2ByID is the ask id names as askV2Rows reads it on q under read, whose mark, scope reader
// and write-back it keeps, or 404 ASK_NOT_FOUND.
func (s *server) askV2ByID(ctx context.Context, q queryer, id string, read askV2Read) ([]askV2, error) {
	read.order = "a.id"
	read.where("a.id = " + read.argument(id))
	rows, err := s.askV2Rows(ctx, q, read, nil)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, askNotFoundV2(id)
	}
	return rows, nil
}

// askNotFoundV2 is the 404 ASK_NOT_FOUND a /api/v2 route answers for an id no ask has.
func askNotFoundV2(id string) *apiError {
	return &apiError{code: apicode.AskNotFound, message: "no ask has the id " + id}
}

// readAskV2 reads the ask id names as GET /api/v2/asks/{id} answers it, with include's members,
// as who (completeAsksV2), naming the document its texts resolve against for who. At a cut, the
// ask is at its newest state event at or before the cut, its members at the top of the answer
// and its thread at /thread, each leaving out what the records at the cut do not give
// (asksV2AtTheCut).
func (s *server) readAskV2(ctx context.Context, r *http.Request, who model.Actor, id string, include askV2Include) (askV2, error) {
	rows, err := s.askV2ByID(ctx, s.deps.Store.Pool, id, askV2Read{markOf: include.markOf, scopeFor: &who})
	if err != nil {
		return askV2{}, err
	}
	if err := s.completeAsksV2(ctx, r, who, rows, include.thread, true); err != nil {
		return askV2{}, err
	}
	if err := s.asksV2AtTheCut(ctx, rows, func(int) string { return "" }, true, wantsDisplayTrees(r)); err != nil {
		return askV2{}, err
	}
	return rows[0], nil
}

// writtenAskRowsV2 reads on q what the answer of a write of the ask id names reads from the
// tables: its row (askV2ByID, as a write-back that makes no priority walk) and what a list of asks
// batches beside it (loadAskDetails), its inbound backlink count as who counts it, for
// completeWrittenAskV2 to complete. A write of the ask reads them on its own transaction before it
// commits (writtenAskV2), so a read that fails rolls the write back.
func (s *server) writtenAskRowsV2(ctx context.Context, q queryer, who model.Actor, id string) ([]askV2, error) {
	rows, err := s.askV2ByID(ctx, q, id, askV2Read{writeBack: true})
	if err != nil {
		return nil, err
	}
	if err := loadAskDetails(ctx, q, who, askV2Pointers(rows)); err != nil {
		return nil, err
	}
	return rows, nil
}

// writtenAskV2 is the ask a /api/v2 write answers, read in steps: readBack, the write's
// askReadBack, reads its tables on q (writtenAskRowsV2): the write's transaction, before it
// commits, or the pool for writeUnchanged's no-op. answer then completes the row, after the write
// commits, or at once for writeUnchanged's no-op (completeWrittenAskV2). reader is the caller's
// credential (requestReader), which newWrittenAskV2 resolves when the route makes one, since q
// holds no request.
type writtenAskV2 struct {
	server *server
	reader model.Actor
	rows   []askV2
}

// newWrittenAskV2 is the writtenAskV2 of a /api/v2 request that answers an ask, read as the
// request's caller.
func (s *server) newWrittenAskV2(r *http.Request) *writtenAskV2 {
	return &writtenAskV2{server: s, reader: s.requestReader(r)}
}

// readBack reads the rows of the ask id names on q: the write's transaction, or the pool for
// writeUnchanged's no-op. It reads them as the caller (reader), so the ask's inbound backlink
// count is the caller's: a write, the no-op that answers in its place (writeUnchanged) and GET
// /api/v2/asks/{id} count as the one person whose request they answer, and a route answers one
// count of an ask whether it wrote or not.
func (written *writtenAskV2) readBack(ctx context.Context, q queryer, id string) (err error) {
	written.rows, err = written.server.writtenAskRowsV2(ctx, q, written.reader, id)
	return err
}

// answer is the ask the write answers, after the write commits, or at once for writeUnchanged's
// no-op.
func (written *writtenAskV2) answer(r *http.Request) (askWriteV2, error) {
	return written.server.completeWrittenAskV2(r.Context(), r, written.rows)
}

// write answers the write with its ask row (answer), at status.
func (written *writtenAskV2) write(w http.ResponseWriter, r *http.Request, status int) {
	row, err := written.answer(r)
	if err != nil {
		written.server.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, status, row)
}

// writeUnchanged answers a request that wrote nothing to the ask id names - a state the caller
// set already (putChangesNothing) - with the ask as a write of it answers it, read back as the
// same caller on the pool, at status. A request that writes reads its answer on its own
// transaction instead (readBack).
func (written *writtenAskV2) writeUnchanged(w http.ResponseWriter, r *http.Request, status int, id string) {
	if err := written.readBack(r.Context(), written.server.deps.Store.Pool, id); err != nil {
		written.server.writeHandlerError(w, r, err)
		return
	}
	written.write(w, r, status)
}

// requireAskV2 answers whether the ask id names exists, and where it does not writes 404
// ASK_NOT_FOUND (askNotFoundV2, requireHeldV2).
func (s *server) requireAskV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "ask", `select exists (select 1 from asks where id = $1)`, askNotFoundV2(id))
}

// requireIssueV2 answers whether the issue key names exists, and where it does not writes 404
// ISSUE_NOT_FOUND (dispatch://INFRA-4071/spec R7).
func (s *server) requireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	var held bool
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select exists (select 1 from issues where key = $1)`, key).Scan(&held); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read whether the issue exists: %w", err))
		return false
	}
	if !held {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
	}
	return held
}

// askListOrder is the ORDER BY of a sort of GET /api/v2/asks. priority is the Inbox's order
// (listInbox), in every state: the priority the ask's issue resolves to (refs.IssuePriorityResolved,
// over askV2Rows' walk), none last, then whose turn it is, a person's before an agent's ('human'
// sorts after 'agent', so descending), then the latest activity, newest first; a sort descending
// after a - reverses every key of it.
func askListOrder(sort querySort) string {
	switch {
	case sort.Field == "created_at" && sort.Descending:
		return "a.created_at desc, a.id desc"
	case sort.Field == "created_at":
		return "a.created_at asc, a.id asc"
	case sort.Descending:
		return refs.IssuePriorityResolved + " desc nulls first, waiting_on asc, coalesce(lr.created_at, a.created_at) asc, a.id asc"
	}
	return refs.IssuePriorityResolved + " asc nulls last, waiting_on desc, coalesce(lr.created_at, a.created_at) desc, a.id desc"
}

// askStateCondition is the condition of an ask list's state, the state written in as a literal. A
// state is the ask's node's (asks.NodeStateOf), which every row the list shows carries
// (scanAskRead), so a list by state is picked by the state it shows (R3), as the owner lists of
// /api/v1 pick it. Only the open list across projects keeps the partial index of open asks
// (asks_open) usable, since a generic plan reads its row's state as that literal: an open ask
// there is one whose row and node are both open (askOpenOf), so the index picks the candidates by
// the row's state, and whose issue is open too, as the Inbox and GET /api/v1/asks/open read it;
// acrossProjects says which list it is. Every other list filters on the node's state alone, which
// no index of asks holds, as the same lists of /api/v1 do.
func askStateCondition(state string, acrossProjects bool) string {
	switch state {
	case "open":
		if acrossProjects {
			return askOpenOf("a") + " and (i.key is null or i.closed_at is null)"
		}
		return asks.NodeStateOf("a") + " = '" + asks.StateOpen + "'"
	case "answered":
		return asks.NodeStateOf("a") + " = '" + asks.StateAnswered + "'"
	case "resolved":
		return asks.NodeStateOf("a") + " = '" + asks.StateResolved + "'"
	}
	return ""
}

// askSource reads source=<kind>:<id> into the kind and id of a reference source, the kinds
// refs.ScopeOf reads (questionSourceKinds), the id a whole uuid or an id written short
// (mentions.IsIDPrefix): any other value names no source, and is refused as a malformed query.
func askSource(source string) (kind, id string, err error) {
	kind, id, found := strings.Cut(source, ":")
	id = strings.TrimSpace(id)
	_, notUUID := uuid.Parse(id)
	if !found || !slices.Contains(questionSourceKinds, kind) || (notUUID != nil && !mentions.IsIDPrefix(id)) {
		return "", "", errorf(apicode.InvalidQuery,
			"source is <kind>:<id>, the kind one of %s and the id a whole uuid or a prefix of one", strings.Join(questionSourceKinds, ", "))
	}
	return kind, id, nil
}

// listAsksV2 answers GET /api/v2/asks: the asks the filters keep, across projects, one page of
// them and the counts beside it, read in one snapshot; with a source, the question map of that
// source's document, one row per question block, paged in memory, since one document's questions
// are few.
//
// At a cut it reads the open asks as GET /api/v1/asks/open and the Inbox read them at the cut
// (the elements a cut refuses are refused before it runs, refuseCutElements): its as_of is the
// cut, a waiting_on keeps only the asks whose person the records at the cut give, as the Inbox's
// ?assignee= does (listInbox), and each row leaves out what the records at the cut do not give of
// it and of its thread (asksV2AtTheCut).
func (s *server) listAsksV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	who := actor.Recorded()
	query := v2Query[askListV2Query](r)
	cut, atCut := asof.CutFrom(r.Context())
	include, ok := s.askIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := askV2Read{order: askListOrder(query.Sort), markOf: include.markOf}
	state := query.State
	var questions *referenceQuestions
	if query.Source != "" {
		kind, id, err := askSource(query.Source)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer, ok := s.readQuestionMap(w, r, who, kind, id, human)
		if !ok {
			return
		}
		questions = &answer
		ids := make([]string, 0, len(answer.Questions))
		for _, question := range answer.Questions {
			if !slices.Contains(ids, question.Ask) {
				ids = append(ids, question.Ask)
			}
		}
		read.where("a.id = any(" + read.argument(ids) + "::uuid[])")
		state = cmp.Or(state, "all")
	}
	if condition := askStateCondition(cmp.Or(state, "open"), true); condition != "" {
		read.where(condition)
	}
	if len(query.Project) > 0 {
		read.where("coalesce(i.project_key, ar.project_key) = any(" + read.argument(query.Project) + "::text[])")
	}
	// The person each ask waits on, three steps resolved as it is read (askedOfPersonExpression),
	// as the Inbox's ?assignee= reads it (inboxAssigneeFilter); every login is resolved before the
	// snapshot below opens, since the pool gives a caller holding a connection no second one.
	switch waitingOn := query.WaitingOn; {
	case waitingOn.None:
		read.where(askedOfPersonExpression + " is null")
	case waitingOn.Value == "":
	case waitingOn.Value == "me":
		person, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		read.where(askedOfPersonExpression + " = " + read.argument(person.ID))
	default:
		login, err := s.allowedLogin(r.Context(), waitingOn.Value)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		read.where(askedOfPersonExpression + " = " + read.argument(login))
	}
	// At a cut an ask with no person may rest on a project default that the records at the cut do
	// not give (askFieldsAtTheCut): its person is unknown, neither the filter's person nor nobody,
	// so it is in no waiting_on answer, waiting_on=none included, as it is in no ?assignee= answer of
	// the Inbox at a cut. A waiting_on that names a person keeps it out already, since no login
	// equals a null person; waiting_on=none is held to it here.
	if atCut && query.WaitingOn.None {
		read.where(askedOfPersonExpression + " is not null")
	}
	if query.AuthorSession != "" {
		read.where("a.author->>'kind' = 'session' and a.author->>'id' = " + read.argument(query.AuthorSession))
	}
	if query.From != nil {
		read.where("a.created_at >= " + read.argument(*query.From))
	}
	if query.To != nil {
		read.where("a.created_at < " + read.argument(*query.To))
	}

	read.scopeFor = &who
	answer := askListV2{}
	var rows []askV2
	var asOf time.Time
	err = pgx.BeginTxFunc(r.Context(), s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// At a cut the answer stands at the cut, as GET /api/v1/asks/open's does: its as_of is the
		// cut.
		if atCut {
			asOf = cut.Time()
		} else if err := tx.QueryRow(r.Context(), `select statement_timestamp()`).Scan(&asOf); err != nil {
			return fmt.Errorf("read the asks' snapshot time: %w", err)
		}
		if questions != nil {
			var err error
			rows, err = s.askV2Rows(r.Context(), tx, read, nil)
			return err
		}
		// An open ask is counted by the state its row shows, its node's (asks.NodeStateOf), as the
		// rows of a question map count it below.
		if err := tx.QueryRow(r.Context(), `select count(*),
				count(*) filter (where `+asks.NodeStateOf("a")+` = 'open' and `+waitingOnExpression+` = 'human'),
				count(*) filter (where `+asks.NodeStateOf("a")+` = 'open' and `+waitingOnExpression+` = 'agent')
			`+askReadFrom+`
			where `+read.clause(), read.arguments...).Scan(&answer.Count, &answer.WaitingOnHuman, &answer.WaitingOnAgent); err != nil {
			return fmt.Errorf("count the asks: %w", err)
		}
		// A page that holds no ask, none kept or an offset at or past the last, is answered without
		// the page's read.
		if answer.Count == 0 || query.Offset >= answer.Count {
			rows = []askV2{}
			return nil
		}
		var err error
		rows, err = s.askV2Rows(r.Context(), tx, read, &query.pageQuery)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.completeAsksV2(r.Context(), r, who, rows, include.thread, false); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.AsOf = timestampValue(asOf)
	if questions == nil {
		if err := s.asksV2AtTheCut(r.Context(), rows, elementsOf("/items"), false, wantsDisplayTrees(r)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer.page = newPage(rows, answer.Count, query.pageQuery)
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	// One row per question block, in the order the asks were read and each ask's blocks in block
	// order (the question map's), so a copy of an ask in a second block is a row of its own.
	blocks := map[string][]string{}
	for _, question := range questions.Questions {
		blocks[question.Ask] = append(blocks[question.Ask], question.BlockID)
	}
	items := []askV2{}
	for _, row := range rows {
		for _, block := range blocks[row.ID] {
			item := row
			item.QuestionBlockID = block
			items = append(items, item)
			if item.State == "open" {
				switch item.WaitingOn {
				case "human":
					answer.WaitingOnHuman++
				case "agent":
					answer.WaitingOnAgent++
				}
			}
		}
	}
	answer.page = pageOf(items, query.pageQuery)
	answer.Count = answer.Total
	answer.Document = &questions.Document
	WriteJSON(w, http.StatusOK, answer)
}

// getAskV2 answers GET /api/v2/asks/{id}: the one ask, its thread with include=thread. At a cut
// it reads them as GET /api/v1/asks/{id} reads them at the cut (readAskV2); an ask made after the
// cut is 404 ASK_NOT_FOUND.
func (s *server) getAskV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !s.requireAskV2(w, r, id) {
		return
	}
	include, ok := s.askIncludeOf(w, r, v2Query[askReadV2Query](r).Include)
	if !ok {
		return
	}
	row, err := s.readAskV2(r.Context(), r, who, id, include)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, row)
}

// editAskV2 answers PATCH /api/v2/asks/{id}: a reword (rewordAsk, PATCH /api/v1/asks/{id}'s
// work) or a hand-on (handAskOn, PUT /api/v1/asks/{id}/asked-of's), which the row's authority
// holds to the person scope, answered with the ask read on the write's transaction
// (writtenAskV2).
func (s *server) editAskV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireAskV2(w, r, id) {
		return
	}
	input := v2Body[editAskV2Input](r)
	written := s.newWrittenAskV2(r)
	reword := input.Question != nil || input.Options != nil || input.Multiple != nil || input.Urgency != nil
	switch {
	case input.AskedOf != nil && reword:
		// Two writes of two transactions under one key could leave the first standing where the
		// second is refused, so a request makes one of them.
		writeError(w, r, apicode.InvalidAsk, "a PATCH of an ask rewords it or hands it on (asked_of), not both; send them as two requests")
		return
	case input.AskedOf != nil:
		actor, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		if _, ok := s.handAskOn(w, r, actor, id, *input.AskedOf, written.readBack); !ok {
			return
		}
	default:
		if _, ok := s.rewordAsk(w, r, input.editAskInput, written.readBack); !ok {
			return
		}
	}
	written.write(w, r, http.StatusOK)
}

// putAskStateV2 answers PUT /api/v2/asks/{id}/state: each state's arm runs its /api/v1 route's
// work through the transition engine (closeAsk), once the no-op rule of
// dispatch://INFRA-4071/spec R8 has found the body is a change, answered with the ask read on the
// write's transaction (writtenAskV2). An equal state from the caller who set it answers the ask
// and writes nothing (putChangesNothing): the answer by the person who gave it, the resolution or
// the decline by the actor who wrote it. An approval request's answer from a credential that does
// not hold approve is refused before that compare (approvalAnswerRefusal).
func (s *server) putAskStateV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireAskV2(w, r, id) {
		return
	}
	ask, err := s.loadAsk(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	written := s.newWrittenAskV2(r)
	switch body := v2BodyArm(r).(type) {
	case answerAskStateInput:
		actor, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		if ask.State == "answered" && ask.Answer != nil {
			warnLoneCRActSession(r, actor, body.Actor)
			// Before the compare, as recordAnswer holds every answer to it: an answer actor may not
			// make is refused, never answered as it stands by a no-op, and an approve-only token's
			// answer of an ask that is no approval request is 403 APPROVE_ONLY_TOKEN. A request that
			// carries an Idempotency-Key was refused before this, ahead of its key
			// (gateApproveOnlyAskAnswer); this is the same rule for the request that carries none.
			if err := approveOnlyAnswerRefusal(approveOnlyRequest(r), ask.Kind); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if err := approvalAnswerRefusal(ask, actor); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			sent, current := body, body
			if sent.Text != nil {
				lined := pmdoc.LineFeeds(*sent.Text)
				sent.Text = &lined
			}
			current.Selected, current.Text = ask.Answer.Selected, ask.Answer.Text
			if putChangesNothing(sent, current, setBy(model.CanonicalLogin(ask.Answer.User)), actor.ID) {
				written.writeUnchanged(w, r, http.StatusOK, id)
				return
			}
		}
		if _, ok := s.recordAnswer(w, r, actor, body.answerAskInput, written.readBack); !ok {
			return
		}
	case resolveAskStateInput:
		actor, ok := s.requireActor(w, r, body.Actor)
		if !ok {
			return
		}
		if resolution := ask.Resolution; ask.State == "resolved" && resolution != nil && resolution.Kind == body.State {
			// The reasons compared with line feeds alone: the sent one as recordResolution stores
			// it, trimmed, and the stored one as every reader of it reads it, so a reason an
			// earlier write stored with its carriage returns is still the reason sent again.
			sent, current := body, body
			sent.Reason, current.Reason = strings.TrimSpace(pmdoc.LineFeeds(sent.Reason)), pmdoc.LineFeeds(resolution.Reason)
			if putChangesNothing(sent, current, setBy(actorIdentity(resolution.Actor)), actorIdentity(actor)) {
				written.writeUnchanged(w, r, http.StatusOK, id)
				return
			}
		}
		if _, ok := s.recordResolution(w, r, actor, body.State, body.Reason, written.readBack); !ok {
			return
		}
	case declineAskStateInput:
		actor, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		if resolution := ask.Resolution; ask.State == "resolved" && resolution != nil && resolution.Kind == model.AskResolutionDeclined {
			warnLoneCRActSession(r, actor, body.Actor)
			// The notes compared with line feeds alone: the sent one as recordDecline stores it,
			// trimmed, and the stored one as every reader of it reads it, so a note an earlier
			// write stored with its carriage returns is still the note sent again.
			note := ""
			if body.Reason != nil {
				note = strings.TrimSpace(pmdoc.LineFeeds(*body.Reason))
			}
			stored := pmdoc.LineFeeds(resolution.Reason)
			sent, current := body, body
			sent.Reason, current.Reason = &note, &stored
			if putChangesNothing(sent, current, setBy(actorIdentity(resolution.Actor)), actorIdentity(actor)) {
				written.writeUnchanged(w, r, http.StatusOK, id)
				return
			}
		}
		if _, ok := s.recordDecline(w, r, actor, declineAskInput{Note: body.Reason, Actor: body.Actor}, written.readBack); !ok {
			return
		}
	default:
		s.writeHandlerError(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of an ask is", r.URL.Path, body))
		return
	}
	written.write(w, r, http.StatusOK)
}

// actorIdentity is the writer an actor names, as putChangesNothing compares a setter with a
// caller: a person by their canonical login, a session by its id, each under its kind.
func actorIdentity(actor model.Actor) string {
	if actor.Kind == "user" {
		return "user:" + model.CanonicalLogin(actor.ID)
	}
	return actor.Kind + ":" + actor.ID
}

// changeAskFollowerV2 is the follower write the /api/v2 follower routes make, as /api/v1's
// (changeAskFollower) make it, once the path's ask is held to exist (followerFrontV2): the session
// named in the path (followerPathSession) put on or taken off the ask's followers, recorded as who
// the credential acts for, with readBack, where it is given, reading what the route answers of the
// ask and the session on the write's own transaction before it commits (writeAskFollower). It
// writes a refusal itself and answers false.
func (s *server) changeAskFollowerV2(
	w http.ResponseWriter, r *http.Request, follow bool, readBack func(ctx context.Context, q queryer, askID, sessionID string) error,
) bool {
	actor, askID, sessionID, ok := s.followerFrontV2(w, r, s.requireAskV2)
	if !ok {
		return false
	}
	var back func(ctx context.Context, q queryer) error
	if readBack != nil {
		back = func(ctx context.Context, q queryer) error { return readBack(ctx, q, askID, sessionID) }
	}
	return s.writeAskFollower(w, r, actor, askID, sessionID, follow, back)
}

// followerFrontV2 is the front of every /api/v2 follower write, an ask's and a comment thread's,
// in this order: the credential, a path {id} that held does not find (requireAskV2,
// requireCommentV2, each 404 under its object's code), a blank session (400 FOLLOWER_INPUT), and
// who the credential acts for, from the body the decoder read. It answers that actor, the path's
// id and the session, or writes a refusal itself and answers false.
func (s *server) followerFrontV2(
	w http.ResponseWriter, r *http.Request, held func(w http.ResponseWriter, r *http.Request, id string) bool,
) (actor model.Actor, id, sessionID string, ok bool) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, "", "", false
	}
	id = r.PathValue("id")
	if !held(w, r, id) {
		return model.Actor{}, "", "", false
	}
	sessionID, ok = followerPathSession(w, r)
	if !ok {
		return model.Actor{}, "", "", false
	}
	// A person at a browser writes as themselves (followerActor); every other credential acts
	// as the addressed session, or as a person on another, as its body and scopes say.
	actor = actor.Recorded()
	if !human {
		if actor, ok = s.askFollowerActor(w, r, actor, s.callerHoldsScope(r, model.ScopePerson), sessionID, v2Body[actorInput](r).Actor); !ok {
			return model.Actor{}, "", "", false
		}
	}
	return actor, id, sessionID, true
}

// followAskV2 answers PUT /api/v2/asks/{id}/followers/{session_id}: 200 with the follower, which
// /api/v1 answers 204, a follow of a session already following changing nothing
// (dispatch://INFRA-4071/spec R8: a follower records no setter, so any caller's equal PUT is a
// no-op). The follower is read on the follow's own transaction, before it commits (askReadBack).
func (s *server) followAskV2(w http.ResponseWriter, r *http.Request) {
	var answer model.AskFollower
	if !s.changeAskFollowerV2(w, r, true, func(ctx context.Context, q queryer, askID, sessionID string) error {
		followers, err := asks.Followers(ctx, q, askID)
		if err != nil {
			return err
		}
		for _, follower := range followers {
			if follower.SessionID == sessionID {
				answer = follower
				return nil
			}
		}
		return fmt.Errorf("a session follows ask %s, and its read of the followers finds no such row", askID)
	}) {
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// unfollowAskV2 answers DELETE /api/v2/asks/{id}/followers/{session_id}: 204.
func (s *server) unfollowAskV2(w http.ResponseWriter, r *http.Request) {
	if !s.changeAskFollowerV2(w, r, false, nil) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listIssueAsksV2 answers GET /api/v2/issues/{key}/asks: an issue's asks, oldest first, one page
// of them. At a cut it lists the asks GET /api/v1/issues/{key}/asks lists at the cut, an issue made
// after the cut being 404 ISSUE_NOT_FOUND (requireIssueV2), and each row leaves out what the
// records at the cut do not give of it and of its thread (asksV2AtTheCut).
func (s *server) listIssueAsksV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[issueAsksV2Query](r)
	include, ok := s.askIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := askV2Read{order: "a.created_at, a.id", markOf: include.markOf, scopeFor: &who}
	read.where("a.issue_key = " + read.argument(key))
	if condition := askStateCondition(query.State, false); condition != "" {
		read.where(condition)
	}
	// The count reads the ask's own columns alone, so it reads them through no join.
	var total int
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select count(*) from asks a where `+read.clause(), read.arguments...).Scan(&total); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("count the issue's asks: %w", err))
		return
	}
	rows, err := s.askV2Rows(r.Context(), s.deps.Store.Pool, read, &query.pageQuery)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.completeAsksV2(r.Context(), r, who, rows, include.thread, false); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.asksV2AtTheCut(r.Context(), rows, elementsOf("/items"), false, wantsDisplayTrees(r)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(rows, total, query.pageQuery))
}

// createIssueAskV2 answers POST /api/v2/issues/{key}/asks: the ask POST /api/v1/issues/{key}/asks
// opens (openAsk), answered as the ask row, read on the write's transaction (writtenAskV2), with
// the write's advice beside it.
func (s *server) createIssueAskV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	written := s.newWrittenAskV2(r)
	_, advice, suggestions, ok := s.openAsk(w, r, issueOwner(key), v2Body[createAskInput](r), written.readBack)
	if !ok {
		return
	}
	row, err := written.answer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, withSuggestions(row, advice, suggestions))
}
