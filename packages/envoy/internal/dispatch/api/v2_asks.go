package api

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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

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

var (
	askInvalidRefusal      = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
	askBlockMissingRefusal = apicode.Refusal{Condition: apicode.AskBlockMissing, Code: apicode.TargetNotFound}
)

func askOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		undeclaredKeyRefusal, valuePastBoundRefusal, anchorInvalidRefusal, artifactNotDocumentRefusal,
		askInvalidRefusal, assigneeNotSignedInRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
	}...), more...)
}

var (
	followerSessionBlankRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionBlank, Code: apicode.FollowerInput}
	followerSessionTokenRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionNotToken, Code: apicode.FollowerInput}
	followOfAnotherSessionRefusal = apicode.Refusal{Condition: apicode.FollowOfAnotherSession, Code: apicode.FollowerForbidden}
)

const askRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names); include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

func v2AskIDs() *idRoute { return &idRoute{Kind: "ask", NotFound: apicode.AskNotFound} }

var v2AskList = listBounds{}

type askWriteV2 struct {
	shapedAsk
	People          []string            `json:"people,omitempty"`
	OpenedEventID   int64               `json:"opened_event_id"`
	Ref             string              `json:"ref"`
	Issue           *inboxIssue         `json:"issue"`
	Document        *inboxDocument      `json:"document"`
	Priority        *int                `json:"priority"`
	LastReply       *model.AskLastReply `json:"last_reply"`
	QuestionBlockID string              `json:"question_block_id,omitempty"`
	ScopeArtifactID string              `json:"scope_artifact_id,omitempty"`
}

type askV2 struct {
	askWriteV2
	Thread *askThread `json:"thread,omitempty"`
	Mark   *askMarkV2 `json:"mark,omitempty"`
}

type askMarkV2 struct {
	Kind         string  `json:"kind"`
	ID           string  `json:"id"`
	SnoozedUntil *string `json:"snoozed_until"`
}

type askListV2Query struct {
	pageQuery
	State         string              `query:"state" enum:"open,answered,resolved,all"`
	Project       []string            `query:"project"`
	WaitingOn     queryFilter[string] `query:"waiting_on"`
	AuthorSession string              `query:"author_session"`
	Source        string              `query:"source"`
	From          *time.Time          `query:"from"`
	To            *time.Time          `query:"to"`
	Include       []string            `query:"include,comma" enum:"thread,mark" renders:"thread"`
	Sort          querySort           `query:"sort" enum:"priority,created_at" default:"priority"`
}

type askListV2 struct {
	page[askV2]
	Count          int     `json:"count"`
	WaitingOnHuman int     `json:"waiting_on_human"`
	WaitingOnAgent int     `json:"waiting_on_agent"`
	AsOf           string  `json:"as_of"`
	Document       *string `json:"document,omitempty"`
}

type askReadV2Query struct {
	Include []string `query:"include,comma" enum:"thread,mark"`
}

type issueAsksV2Query struct {
	pageQuery
	State   string   `query:"state" enum:"all,open,answered,resolved" default:"all"`
	Include []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
}

type editAskV2Input struct {
	editAskInput
	AskedOf *string `json:"asked_of"`
}

type answerAskStateInput struct {
	State string `json:"state"`
	answerAskInput
}

type resolveAskStateInput struct {
	State  string       `json:"state"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

type declineAskStateInput struct {
	State  string       `json:"state"`
	Reason *string      `json:"reason"`
	Actor  *model.Actor `json:"actor"`
}

type askV2Include struct {
	thread bool
	markOf string
}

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

type askV2Read struct {
	conditions []string
	arguments  []any
	order      string
	markOf     string
}

func (read *askV2Read) argument(value any) string {
	read.arguments = append(read.arguments, value)
	return "$" + strconv.Itoa(len(read.arguments))
}

func (read *askV2Read) where(condition string) {
	read.conditions = append(read.conditions, condition)
}

func (read askV2Read) clause() string {
	if len(read.conditions) == 0 {
		return "true"
	}
	return strings.Join(read.conditions, " and ")
}

var askV2Columns = `, i.key, i.title, i.assignee, i.priority, ar.project_key, ar.slug, ar.name, ` + askScopeColumn

func askV2RowsQuery(read askV2Read, page *pageQuery) (string, []any) {
	read.arguments = slices.Clone(read.arguments)
	snooze, snoozeJoin := `null::timestamptz`, ``
	if read.markOf != "" {
		snooze = `sn.snoozed_until`
		snoozeJoin = `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = ` + read.argument(read.markOf)
	}
	statement := `select ` + inboxsql.AskReadColumns + askV2Columns + `, ` + snooze + `
		` + inboxsql.AskReadFrom + askScopeJoin + snoozeJoin + `
		where ` + read.clause() + `
		order by ` + read.order
	if page != nil {
		statement += ` limit ` + read.argument(page.Limit) + ` offset ` + read.argument(page.Offset)
	}
	return statement, read.arguments
}

// askV2Rows reads the rows read lists, in its order, one page of them where page is given and
// every one where it is nil. A row is the ask as askReadColumns reads it with what askV2Columns
// adds, and the caller's snooze where read carries a mark; completeAsksV2 fills in the rest.
func (s *server) askV2Rows(ctx context.Context, q queryer, read askV2Read, page *pageQuery) ([]askV2, error) {
	statement, args := askV2RowsQuery(read, page)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the asks: %w", err)
	}
	return scanAskV2Rows(rows, read.markOf != "")
}

func queueAskV2Rows(b *pgx.Batch, read askV2Read, page *pageQuery, listed *[]askV2) {
	statement, args := askV2RowsQuery(read, page)
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		var err error
		*listed, err = scanAskV2Rows(rows, read.markOf != "")
		return err
	})
}

func scanAskV2Rows(rows pgx.Rows, marked bool) ([]askV2, error) {
	defer rows.Close()
	listed := []askV2{}
	for rows.Next() {
		var row askV2
		var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName, scope *string
		var snoozedUntil *time.Time
		ask, reply, err := scanAskRead(rows, &issueKey, &issueTitle, &issueAssignee, &row.Priority,
			&documentProject, &documentSlug, &documentName, &scope, &snoozedUntil)
		if err != nil {
			return nil, err
		}
		row.Ask, row.LastReply, row.ScopeArtifactID = ask, reply, deref(scope)
		if issueKey != nil {
			row.Issue = &inboxIssue{Key: *issueKey, Title: *issueTitle, Assignee: issueAssignee}
		}
		if documentProject != nil {
			row.Document = &inboxDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
		}
		if marked {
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

func (s *server) completeAsksV2(ctx context.Context, r *http.Request, who model.Actor, rows []askV2, thread bool) error {
	trees := wantsDisplayTrees(r)
	threads, err := s.readAsksV2Details(ctx, nil, who, rows, thread, trees)
	if err != nil {
		return err
	}
	return s.finishAsksV2Read(ctx, rows, threads, trees)
}

// readAsksV2Details reads the rows' details and, where thread is set, their threads
// (readAskListDetails).
func (s *server) readAsksV2Details(ctx context.Context, tx pgx.Tx, who model.Actor, rows []askV2, thread, trees bool) (*listedAskThreadRows, error) {
	var threads *listedAskThreadRows
	if thread {
		threads = &listedAskThreadRows{includeAnswers: true}
	}
	return threads, s.readAskListDetails(ctx, tx, who, askV2Pointers(rows), threads, trees)
}

func (s *server) finishAsksV2Read(ctx context.Context, rows []askV2, threads *listedAskThreadRows, trees bool) error {
	reader := s.readDisplayTrees(ctx, trees)
	if threads != nil {
		for index := range rows {
			shaped := threads.shape(rows[index].ID, reader)
			rows[index].Thread = &shaped
		}
	}
	if err := finishAsksV2(rows, reader); err != nil {
		return err
	}
	reader.resolve()
	return nil
}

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

func askV2Pointers(rows []askV2) []*model.Ask {
	pointers := make([]*model.Ask, len(rows))
	for index := range rows {
		pointers[index] = &rows[index].Ask
	}
	return pointers
}

func (s *server) anchorAsksV2(ctx context.Context, rows []askV2) error {
	for index := range rows {
		position, err := s.anchorBlock(ctx, rows[index].Anchor)
		if err != nil {
			return err
		}
		rows[index].AnchorPosition = position
	}
	return nil
}

func finishAsksV2(rows []askV2, reader *displayTreeReader) error {
	for index := range rows {
		row := &rows[index]
		if row.Ask.OpenedEventID == nil {
			return fmt.Errorf("the /api/v2 read of ask %s found no ask.opened event id, which every ask row carries", row.ID)
		}
		row.OpenedEventID = *row.Ask.OpenedEventID
		row.Ref = askV2Ref(*row)
		row.shape(reader)
	}
	return nil
}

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

var (
	askV2ByIDRead = `select ` + inboxsql.AskReadColumns + askV2Columns + `, null::timestamptz
		` + inboxsql.AskReadFrom + askScopeJoin + `
		where a.id = $1
		order by a.id`
	askV2MarkedByIDRead = `select ` + inboxsql.AskReadColumns + askV2Columns + `, sn.snoozed_until
		` + inboxsql.AskReadFrom + askScopeJoin + `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $2
		where a.id = $1
		order by a.id`
)

func (s *server) askV2ByID(ctx context.Context, q queryer, id string) ([]askV2, error) {
	held, err := q.Query(ctx, askV2ByIDRead, id)
	if err != nil {
		return nil, fmt.Errorf("read the asks: %w", err)
	}
	rows, err := scanAskV2Rows(held, false)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, askNotFoundV2(id)
	}
	return rows, nil
}

func askNotFoundV2(id string) *apiError {
	return &apiError{code: apicode.AskNotFound, message: "no ask has the id " + id}
}

func (s *server) readAskV2(r *http.Request, who model.Actor, id string, include askV2Include) (askV2, error) {
	ctx := r.Context()
	if hidesID(ctx, id) {
		return askV2{}, askNotFoundV2(id)
	}
	ids := []string{id}
	var first pgx.Batch
	var rows []askV2
	scanRows := func(result pgx.Rows) error {
		var err error
		rows, err = scanAskV2Rows(result, include.markOf != "")
		if err == nil && len(rows) == 0 {
			return askNotFoundV2(id)
		}
		return err
	}
	if include.markOf == "" {
		first.Queue(askV2ByIDRead, id).Query(scanRows)
	} else {
		first.Queue(askV2MarkedByIDRead, id, include.markOf).Query(scanRows)
	}
	applyDetails := queueAskDetailsByID(ctx, &first, who, ids)
	var thread singleAskThreadRows
	rewrites := map[string]model.TextRewrite{}
	if include.thread {
		queueSingleAskThread(ctx, &first, id, &thread)
	} else {
		queueAskRewrites(&first, ids, rewrites)
	}
	if err := s.deps.Store.Pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		return askV2{}, err
	}
	row := &rows[0]
	asks := []*model.Ask{&row.Ask}
	if err := applyDetails(asks); err != nil {
		return askV2{}, err
	}
	applyAskRewrites(asks, rewrites)
	if include.thread {
		row.Ask.Rewrite = thread.rewrite
	}
	if err := s.anchorAsksV2(ctx, rows); err != nil {
		return askV2{}, err
	}
	trees := wantsDisplayTrees(r)
	reader := s.readDisplayTrees(ctx, trees)
	if include.thread {
		if err := s.completeSingleAskThread(ctx, who, row.ID, &thread, trees); err != nil {
			return askV2{}, err
		}
		shaped := thread.shape(row.ID, reader)
		row.Thread = &shaped
	}
	if err := finishAsksV2(rows, reader); err != nil {
		return askV2{}, err
	}
	reader.resolve()
	return *row, nil
}

func (s *server) writtenAskRowsV2(ctx context.Context, q queryer, who model.Actor, id string) ([]askV2, error) {
	rows, err := s.askV2ByID(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := loadAskDetails(ctx, q, who, askV2Pointers(rows)); err != nil {
		return nil, err
	}
	return rows, nil
}

type writtenAskV2 struct {
	server *server
	reader model.Actor
	rows   []askV2
	people []string
}

func (s *server) newWrittenAskV2(r *http.Request) *writtenAskV2 {
	return &writtenAskV2{server: s, reader: s.requestReader(r)}
}

func (written *writtenAskV2) readBack(ctx context.Context, q queryer, id string) (err error) {
	written.rows, err = written.server.writtenAskRowsV2(ctx, q, written.reader, id)
	return err
}

func (written *writtenAskV2) answer(r *http.Request) (askWriteV2, error) {
	row, err := written.server.completeWrittenAskV2(r.Context(), r, written.rows)
	row.People = written.people
	return row, err
}

func (written *writtenAskV2) write(w http.ResponseWriter, r *http.Request, status int) {
	row, err := written.answer(r)
	if err != nil {
		written.server.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, status, row)
}

func (written *writtenAskV2) writeUnchanged(w http.ResponseWriter, r *http.Request, status int, id string) {
	if err := written.readBack(r.Context(), written.server.deps.Store.Pool, id); err != nil {
		written.server.writeHandlerError(w, r, err)
		return
	}
	written.write(w, r, status)
}

const askHeldV2Query = `select exists (select 1 from asks where id = $1)`
const issueHeldV2Query = `select exists (select 1 from issues where key = $1)`

func (s *server) requireAskV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "ask", askHeldV2Query, askNotFoundV2(id))
}

func (s *server) requireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	var held bool
	if !hidesIssue(r.Context(), key) {
		if err := s.deps.Store.Pool.QueryRow(r.Context(), issueHeldV2Query, key).Scan(&held); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read whether the issue exists: %w", err))
			return false
		}
	}
	if !held {
		s.writeHandlerError(w, r, issueNotFoundV2(key))
	}
	return held
}

// queueIssueHeldV2 is requireIssueV2 for a batch: it queues the read of whether issue key exists,
// whose callback refuses a missing one with ISSUE_NOT_FOUND (issueNotFoundV2) before any later
// result of its stage applies. An issue the request's caller does not read (hidesIssue) is
// refused at once and queues nothing, so the batch b never names it.
func queueIssueHeldV2(ctx context.Context, b *pgx.Batch, key string) error {
	if hidesIssue(ctx, key) {
		return issueNotFoundV2(key)
	}
	b.Queue(issueHeldV2Query, key).QueryRow(func(row pgx.Row) error {
		var held bool
		if err := row.Scan(&held); err != nil {
			return fmt.Errorf("read whether the issue exists: %w", err)
		}
		if !held {
			return issueNotFoundV2(key)
		}
		return nil
	})
	return nil
}

func issueNotFoundV2(key string) error {
	return errorf(apicode.IssueNotFound, "no issue %s", key)
}

func askListOrder(sort querySort) string {
	switch {
	case sort.Field == "created_at" && sort.Descending:
		return "a.created_at desc, a.id desc"
	case sort.Field == "created_at":
		return "a.created_at asc, a.id asc"
	case sort.Descending:
		return "i.priority desc nulls first, waiting_on asc, coalesce(lr.created_at, a.created_at) asc, a.id asc"
	}
	return "i.priority asc nulls last, waiting_on desc, coalesce(lr.created_at, a.created_at) desc, a.id desc"
}

func askStateCondition(state string, acrossProjects bool) string {
	switch state {
	case "open":
		if acrossProjects {
			return inboxsql.AskOpenOf("a") + " and (i.key is null or i.closed_at is null)"
		}
		return asks.NodeStateOf("a") + " = '" + asks.StateOpen + "'"
	case "answered":
		return asks.NodeStateOf("a") + " = '" + asks.StateAnswered + "'"
	case "resolved":
		return asks.NodeStateOf("a") + " = '" + asks.StateResolved + "'"
	}
	return ""
}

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

const askSnapshotV2Query = `select statement_timestamp()`

// countsQuery counts the asks read lists, and the open ones by whose turn it is, by the state
// each row shows, its node's (asks.NodeStateOf), as the rows of a question map count it.
func (read askV2Read) countsQuery() string {
	return `select count(*),
				count(*) filter (where ` + asks.NodeStateOf("a") + ` = 'open' and ` + inboxsql.WaitingOnExpression + ` = 'human'),
				count(*) filter (where ` + asks.NodeStateOf("a") + ` = 'open' and ` + inboxsql.WaitingOnExpression + ` = 'agent')
			` + inboxsql.AskReadFrom + `
			where ` + read.clause()
}

func (read askV2Read) ownerCountQuery() string {
	return `select count(*) from asks a where ` + read.clause()
}

func (s *server) listAsksV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	who := actor.Recorded()
	query := v2Query[askListV2Query](r)
	include, ok := s.askIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := askV2Read{order: askListOrder(query.Sort), markOf: include.markOf}
	state := query.State
	var sourceKind, sourceID string
	if query.Source != "" {
		kind, id, err := askSource(query.Source)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		whole, ok := s.questionSourceID(w, r, actor, kind, id, human)
		if !ok {
			return
		}
		sourceKind, sourceID = kind, whole
		state = cmp.Or(state, "all")
	}
	if condition := askStateCondition(cmp.Or(state, "open"), true); condition != "" {
		read.where(condition)
	}
	if len(query.Project) > 0 {
		read.where(inboxsql.AskOwnerProject + " = any(" + read.argument(query.Project) + "::text[])")
	}
	switch waitingOn := query.WaitingOn; {
	case waitingOn.None:
		read.where(inboxsql.AskedOfPersonExpression + " is null")
	case waitingOn.Value == "":
	case waitingOn.Value == "me":
		person, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		read.where(inboxsql.AskedOfPersonExpression + " = " + read.argument(person.ID))
	default:
		login, err := s.allowedLogin(r.Context(), waitingOn.Value)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		read.where(inboxsql.AskedOfPersonExpression + " = " + read.argument(login))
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

	answer := askListV2{}
	var questions *referenceQuestions
	var rows []askV2
	var threads *listedAskThreadRows
	var asOf time.Time
	ctx, trees := r.Context(), wantsDisplayTrees(r)
	// The rows, their details and their threads are read in one snapshot, so a reply written once
	// a project turned private is not read under an ask listed while it was public. The routes'
	// reach is read once that snapshot has ended (listedAskThreadRows.resolveRoutes).
	err = pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var b pgx.Batch
		readSnapshotTime := func(row pgx.Row) error {
			if err := row.Scan(&asOf); err != nil {
				return fmt.Errorf("read the asks' snapshot time: %w", err)
			}
			return nil
		}
		if sourceKind != "" {
			if err := readSnapshotTime(tx.QueryRow(ctx, askSnapshotV2Query)); err != nil {
				return err
			}
			viewer, err := access.Resolve(ctx, tx, actor)
			if err != nil {
				return err
			}
			mapped, err := s.readQuestionMap(ctx, tx, viewer, who, sourceKind, sourceID)
			if err != nil {
				return err
			}
			questions = &mapped
			ids := make([]string, 0, len(mapped.Questions))
			for _, question := range mapped.Questions {
				if !slices.Contains(ids, question.Ask) {
					ids = append(ids, question.Ask)
				}
			}
			read.where("a.id = any(" + read.argument(ids) + "::uuid[])")
			// As text: the batch binds a []byte as bytea (store.Pool.SendTxBatchInOneTrip).
			read.where(inboxsql.InboxAskVisible(read.argument(string(access.VisibilityArgument(viewer)))))
		} else {
			// The counts and rows statements resolve the credential themselves, in the
			// transaction's snapshot, so the visibility costs no exchange of its own.
			credential, err := access.CredentialArgument(actor)
			if err != nil {
				return err
			}
			read.where(inboxsql.InboxAskVisible(access.ResolveArgumentSQL(read.argument(string(credential)))))
			b.Queue(askSnapshotV2Query).QueryRow(readSnapshotTime)
		}
		var page *pageQuery
		if questions == nil {
			page = &query.pageQuery
			// Count by the state the row shows, as the question-map loop does below.
			b.Queue(read.countsQuery(), read.arguments...).QueryRow(func(row pgx.Row) error {
				if err := row.Scan(&answer.Count, &answer.WaitingOnHuman, &answer.WaitingOnAgent); err != nil {
					return fmt.Errorf("count the asks: %w", err)
				}
				return nil
			})
		}
		queueAskV2Rows(&b, read, page, &rows)
		if err := s.sendStage(ctx, tx, &b).Close(); err != nil {
			return err
		}
		var err error
		threads, err = s.readAsksV2Details(ctx, tx, who, rows, include.thread, trees)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	threads.resolveRoutes(s.askRouteReachReader(ctx))
	if err := s.finishAsksV2Read(ctx, rows, threads, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.AsOf = timestampValue(asOf)
	if questions == nil {
		answer.page = newPage(rows, answer.Count, query.pageQuery)
		WriteJSON(w, http.StatusOK, answer)
		return
	}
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

func (s *server) getAskV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		s.writeHandlerError(w, r, askNotFoundV2(id))
		return
	}
	includes := v2Query[askReadV2Query](r).Include
	// The mark form checks the root before resolving the person whose mark it reads.
	heldChecked := slices.Contains(includes, "mark")
	if heldChecked && !s.requireAskV2(w, r, id) {
		return
	}
	include, ok := s.askIncludeOf(w, r, includes)
	if !ok {
		return
	}
	row, err := s.readAskV2(r, who, id, include)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, row)
}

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
			// person's own answer is no 200 (refusePersonPodDecision).
			if refusePersonPodDecision(w, r, "an answer") {
				return
			}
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
		if _, ok := s.recordAnswer(w, r, actor, body.answerAskInput, written.readBack, &written.people); !ok {
			return
		}
	case resolveAskStateInput:
		actor, ok := s.requireActor(w, r, body.Actor)
		if !ok {
			return
		}
		if actor, ok = s.askCloser(w, r, actor, body.Actor, func() (model.Actor, error) { return ask.Author, nil }); !ok {
			return
		}
		if resolution := ask.Resolution; ask.State == "resolved" && resolution != nil && resolution.Kind == body.State {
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
			// repeat of the person's own decline is no 200 (refusePersonPodDecision).
			if refusePersonPodDecision(w, r, "a decline") {
				return
			}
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

func actorIdentity(actor model.Actor) string {
	if actor.Kind == "user" {
		return "user:" + model.CanonicalLogin(actor.ID)
	}
	return actor.Kind + ":" + actor.ID
}

func (s *server) changeAskFollowerV2(
	w http.ResponseWriter, r *http.Request, follow bool, readBack func(ctx context.Context, q queryer, askID, sessionID string) error,
) bool {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	askID := r.PathValue("id")
	if !s.requireAskV2(w, r, askID) {
		return false
	}
	sessionID, ok := followerPathSession(w, r, follow)
	if !ok {
		return false
	}
	actor = actor.Recorded()
	if !human {
		if actor, ok = s.askFollowerActor(w, r, actor, s.callerHoldsScope(r, model.ScopePerson), sessionID, v2Body[actorInput](r).Actor); !ok {
			return false
		}
	}
	var back func(ctx context.Context, q queryer) error
	if readBack != nil {
		back = func(ctx context.Context, q queryer) error { return readBack(ctx, q, askID, sessionID) }
	}
	return s.writeAskFollower(w, r, actor, askID, sessionID, follow, back)
}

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

func (s *server) unfollowAskV2(w http.ResponseWriter, r *http.Request) {
	if !s.changeAskFollowerV2(w, r, false, nil) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listIssueAsksV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := v2Query[issueAsksV2Query](r)
	// Refuse a missing issue before checking for the person a mark requires.
	heldChecked := slices.Contains(query.Include, "mark")
	if heldChecked && !s.requireIssueV2(w, r, key) {
		return
	}
	include, ok := s.askIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := askV2Read{order: "a.created_at, a.id", markOf: include.markOf}
	read.where("a.issue_key = " + read.argument(key))
	if condition := askStateCondition(query.State, false); condition != "" {
		read.where(condition)
	}
	var b pgx.Batch
	if !heldChecked {
		if err := queueIssueHeldV2(r.Context(), &b, key); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	var total int
	b.Queue(read.ownerCountQuery(), read.arguments...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&total); err != nil {
			return fmt.Errorf("count the issue's asks: %w", err)
		}
		return nil
	})
	var rows []askV2
	queueAskV2Rows(&b, read, &query.pageQuery, &rows)
	if err := s.deps.Store.Pool.SendBatchInOneTrip(r.Context(), &b).Close(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.completeAsksV2(r.Context(), r, who, rows, include.thread); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(rows, total, query.pageQuery))
}

func (s *server) createIssueAskV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	written := s.newWrittenAskV2(r)
	_, advice, suggestions, ok := s.openAsk(w, r, issueOwner(key), v2Body[createAskInput](r), written.readBack, &written.people)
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
