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
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	"\"\" for an ask no address names), resolved_priority (the issue's own priority or that of the nearest " +
	"ancestor with one) and priority_from (that ancestor's key when visible to the caller). Both fields are " +
	"null on project document asks. include=thread adds its thread and include=mark (the person scope) " +
	"adds the caller's mark on it."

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
	ResolvedPriority *int                            `json:"resolved_priority"`
	PriorityFrom     *string                         `json:"priority_from"`
	Thread           *askThread                      `json:"thread,omitempty"`
	Mark             *askMarkV2                      `json:"mark,omitempty"`
	ApprovalGate     []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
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
	scopeFor   *model.Actor
	viewer     string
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

func (s *server) askV2Rows(ctx context.Context, q queryer, read askV2Read, page *pageQuery) ([]askV2, error) {
	read.arguments = slices.Clone(read.arguments)
	conditions := read.clause()
	walk, priority, priorityJoin := ``, `null::int, null::text`, ``
	if read.scopeFor != nil {
		viewer, viewerCTE := read.viewer, ""
		if viewer == "" {
			credential, err := access.CredentialArgument(*read.scopeFor)
			if err != nil {
				return nil, fmt.Errorf("bind the credential for the ask's priority source: %w", err)
			}
			viewerCTE = `ask_priority_viewer as materialized (select ` +
				access.ResolveArgumentSQL(read.argument(credential)) + ` as arg), `
			viewer = `(select arg from ask_priority_viewer)`
		}
		walk = `with recursive ` + viewerCTE + `subjects as (
			select distinct i.key
			from asks a` + inboxsql.AskedOfPersonJoins + `
			where ` + conditions + ` and i.key is not null
		), ` + refs.IssuePriorityTerms + `
		`
		priority = refs.IssuePriorityResolved + `, ` + visibleIssueKeyColumn(refs.IssuePrioritySource, viewer)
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
	paging := ``
	if page != nil {
		paging = ` limit ` + read.argument(page.Limit) + ` offset ` + read.argument(page.Offset)
	}
	rows, err := q.Query(ctx, walk+`select `+inboxsql.AskReadColumns+askV2Columns+`, `+priority+`, `+snooze+scope+`
		`+inboxsql.AskReadFrom+askScopeJoin+priorityJoin+snoozeJoin+`
		where `+conditions+`
		order by `+read.order+paging, read.arguments...)
	if err != nil {
		return nil, fmt.Errorf("read the asks: %w", err)
	}
	return scanAskV2Rows(rows, read.markOf != "", read.scopeFor != nil)
}

func scanAskV2Rows(rows pgx.Rows, marked, scoped bool) ([]askV2, error) {
	defer rows.Close()
	listed := []askV2{}
	var row askV2
	var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName, scopeArtifact, askScope *string
	var snoozedUntil *time.Time
	extra := []any{&issueKey, &issueTitle, &issueAssignee, &row.Priority,
		&documentProject, &documentSlug, &documentName, &scopeArtifact, &row.ResolvedPriority, &row.PriorityFrom, &snoozedUntil}
	if scoped {
		extra = append(extra, &askScope)
	}
	for rows.Next() {
		row = askV2{}
		ask, reply, err := scanAskRead(rows, extra...)
		if err != nil {
			return nil, err
		}
		if scoped {
			ask.Scope = model.ScopeNamed(askScope)
		}
		row.Ask, row.LastReply, row.ScopeArtifactID = ask, reply, deref(scopeArtifact)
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

func (s *server) completeAsksV2(ctx context.Context, r *http.Request, who model.Actor, rows []askV2, thread, single bool) error {
	q := s.deps.Store.Pool
	if err := loadAskReadDetails(ctx, q, who, askV2Pointers(rows)); err != nil {
		return err
	}
	if single {
		if err := s.anchorAsksV2(ctx, rows); err != nil {
			return err
		}
	}
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	if thread {
		if err := s.readAsksV2Threads(ctx, q, who, rows, reader); err != nil {
			return err
		}
	}
	return s.finishAsksV2Read(ctx, rows, reader)
}

func (s *server) readAsksV2Threads(ctx context.Context, q queryer, who model.Actor, rows []askV2, reader *displayTreeReader) error {
	ids := make([]string, len(rows))
	for index := range rows {
		ids[index] = rows[index].ID
	}
	threads, err := s.readAskThreads(ctx, q, who, ids, reader)
	if err != nil {
		return err
	}
	answers, err := s.loadAskAnswersByAsk(ctx, q, ids)
	if err != nil {
		return err
	}
	for index := range rows {
		read := threads[rows[index].ID]
		read.Answers = askAnswerReads(answers[rows[index].ID], reader)
		rows[index].Thread = &read
	}
	return nil
}

func (s *server) finishAsksV2Read(ctx context.Context, rows []askV2, reader *displayTreeReader) error {
	resolveRoute := s.askRouteReachReader(ctx)
	for index := range rows {
		if thread := rows[index].Thread; thread != nil {
			resolveRoute(&thread.askReach)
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

func (s *server) askV2ByID(ctx context.Context, q queryer, id, markOf string, scopeFor *model.Actor) ([]askV2, error) {
	read := askV2Read{order: "a.id", markOf: markOf, scopeFor: scopeFor}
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

func askNotFoundV2(id string) *apiError {
	return &apiError{code: apicode.AskNotFound, message: "no ask has the id " + id}
}

func (s *server) readAskV2(ctx context.Context, r *http.Request, who model.Actor, id string, include askV2Include) (askV2, error) {
	rows, err := s.askV2ByID(ctx, s.deps.Store.Pool, id, include.markOf, &who)
	if err != nil {
		return askV2{}, err
	}
	if err := s.completeAsksV2(ctx, r, who, rows, include.thread, true); err != nil {
		return askV2{}, err
	}
	return rows[0], nil
}

func (s *server) writtenAskRowsV2(ctx context.Context, q queryer, who model.Actor, id string) ([]askV2, error) {
	rows, err := s.askV2ByID(ctx, q, id, "", nil)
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

func (s *server) requireAskV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "ask", `select exists (select 1 from asks where id = $1)`, askNotFoundV2(id))
}

func (s *server) requireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	var held bool
	if !hidesIssue(r.Context(), key) {
		if err := s.deps.Store.Pool.QueryRow(r.Context(), `select exists (select 1 from issues where key = $1)`, key).Scan(&held); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read whether the issue exists: %w", err))
			return false
		}
	}
	if !held {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
	}
	return held
}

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

	read.scopeFor = &who
	answer := askListV2{}
	var questions *referenceQuestions
	var rows []askV2
	var asOf time.Time
	ctx := r.Context()
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	err = pgx.BeginTxFunc(r.Context(), s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `select statement_timestamp()`).Scan(&asOf); err != nil {
			return fmt.Errorf("read the asks' snapshot time: %w", err)
		}
		viewer, err := access.Resolve(r.Context(), tx, actor)
		if err != nil {
			return err
		}
		if sourceKind != "" {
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
		}
		read.viewer = read.argument(access.VisibilityArgument(viewer))
		read.where(inboxsql.InboxAskVisible(read.viewer))
		var page *pageQuery
		if questions == nil {
			if err := tx.QueryRow(ctx, `select count(*),
					count(*) filter (where `+asks.NodeStateOf("a")+` = 'open' and `+inboxsql.WaitingOnExpression+` = 'human'),
					count(*) filter (where `+asks.NodeStateOf("a")+` = 'open' and `+inboxsql.WaitingOnExpression+` = 'agent')
				`+inboxsql.AskReadFrom+`
				where `+read.clause(), read.arguments...).Scan(&answer.Count, &answer.WaitingOnHuman, &answer.WaitingOnAgent); err != nil {
				return fmt.Errorf("count the asks: %w", err)
			}
			page = &query.pageQuery
		}
		rows, err = s.askV2Rows(ctx, tx, read, page)
		if err != nil {
			return err
		}
		issueKeys := make([]string, 0, len(rows))
		for _, row := range rows {
			if row.Issue != nil {
				issueKeys = append(issueKeys, row.Issue.Key)
			}
		}
		batch := &pgx.Batch{}
		applyAskDetails := queueAskReadDetails(ctx, batch, who, askV2Pointers(rows))
		gates := queueApprovalGates(ctx, batch, issueKeys)
		if batch.Len() != 0 {
			if err := tx.SendBatch(ctx, batch).Close(); err != nil {
				return err
			}
		}
		if err := applyAskDetails(); err != nil {
			return err
		}
		for _, gate := range gates {
			registerApprovalGateTrees(reader, gate)
		}
		for index := range rows {
			if issue := rows[index].Issue; issue != nil {
				rows[index].ApprovalGate = gates[issue.Key]
			}
		}
		if include.thread {
			return s.readAsksV2Threads(ctx, tx, who, rows, reader)
		}
		return nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.finishAsksV2Read(ctx, rows, reader); err != nil {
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
