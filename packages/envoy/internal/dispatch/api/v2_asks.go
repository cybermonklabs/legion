package api

import (
	"cmp"
	"context"

	"fmt"
	"net/http"
	"slices"

	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"

	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

var (
	askWaitingOnMeAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartQueryForAPI, Name: "waiting_on"}, Value: "me", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
	askAskedOfAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "asked_of"}, Scopes: core.RouteScopeSet{model.ScopePerson},
	}
	askAnsweredAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: "answered", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
	askDeclinedAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: "declined", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
)

var (
	askBlockMissingRefusal = apicode.Refusal{Condition: apicode.AskBlockMissing, Code: apicode.TargetNotFound}
)

var (
	followerSessionBlankRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionBlank, Code: apicode.FollowerInput}
	followerSessionTokenRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionNotToken, Code: apicode.FollowerInput}
	followOfAnotherSessionRefusal = apicode.Refusal{Condition: apicode.FollowOfAnotherSession, Code: apicode.FollowerForbidden}
)

func v2AskIDs() *core.IdRoute { return &core.IdRoute{Kind: "ask", NotFound: apicode.AskNotFound} }

type askListV2Query struct {
	core.PageQuery `dispatch:"private"`
	State          string                   `query:"state" enum:"open,answered,resolved,all"`
	Project        []string                 `query:"project"`
	WaitingOn      core.QueryFilter[string] `query:"waiting_on"`
	AuthorSession  string                   `query:"author_session"`
	Source         string                   `query:"source"`
	From           *time.Time               `query:"from"`
	To             *time.Time               `query:"to"`
	Include        []string                 `query:"include,comma" enum:"thread,mark" renders:"thread"`
	Sort           core.QuerySort           `query:"sort" enum:"priority,created_at" default:"priority"`
}

type askListV2 struct {
	core.Page[core.AskV2] `dispatch:"private"`
	Count                 int     `json:"count"`
	WaitingOnHuman        int     `json:"waiting_on_human"`
	WaitingOnAgent        int     `json:"waiting_on_agent"`
	AsOf                  string  `json:"as_of"`
	Document              *string `json:"document,omitempty"`
}

type askReadV2Query struct {
	Include []string `query:"include,comma" enum:"thread,mark"`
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

func (s *server) readAskV2(r *http.Request, who model.Actor, id string, include core.AskV2Include) (core.AskV2, error) {
	answer, _, err := core.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (core.AskV2, error) {
		return s.readAskV2Under(r.WithContext(ctx), who, id, include)
	})
	return answer, err
}

func (s *server) readAskV2Under(r *http.Request, who model.Actor, id string, include core.AskV2Include) (core.AskV2, error) {
	ctx := r.Context()
	if core.HidesID(ctx, id) {
		return core.AskV2{}, core.AskNotFoundV2(id)
	}
	ids := []string{id}
	var first pgx.Batch
	var rows []core.AskV2
	scanRows := func(result pgx.Rows) error {
		var err error
		rows, err = core.ScanAskV2Rows(result, include.MarkOf != "", true)
		if err == nil && len(rows) == 0 {
			return core.AskNotFoundV2(id)
		}
		return err
	}
	read := core.AskV2Read{Order: "a.id", MarkOf: include.MarkOf, ScopeFor: &who}
	read.Where("a.id = " + read.Argument(id))
	statement, arguments := core.AskV2RowsQuery(read, nil)
	first.Queue(statement, arguments...).Query(scanRows)
	applyDetails := core.QueueAskDetailsByID(ctx, &first, who, ids)
	var thread singleAskThreadRows
	rewrites := map[string]model.TextRewrite{}
	if include.Thread {
		queueSingleAskThread(ctx, &first, id, &thread)
	} else {
		core.QueueAskRewrites(&first, ids, rewrites)
	}
	if err := s.Deps.Store.Pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		return core.AskV2{}, err
	}
	row := &rows[0]
	asks := []*model.Ask{&row.Ask}
	if err := applyDetails(asks); err != nil {
		return core.AskV2{}, err
	}
	core.ApplyAskRewrites(asks, rewrites)
	if include.Thread {
		row.Ask.Rewrite = thread.rewrite
	}
	if err := s.AnchorAsksV2(ctx, rows); err != nil {
		return core.AskV2{}, err
	}
	trees := core.WantsDisplayTrees(r)
	reader := s.ReadDisplayTrees(ctx, trees)
	if include.Thread {
		if err := s.completeSingleAskThread(ctx, who, row.ID, &thread, trees); err != nil {
			return core.AskV2{}, err
		}
		shaped := thread.shape(row.ID, reader)
		row.Thread = &shaped
	}
	if err := core.FinishAsksV2(rows, reader); err != nil {
		return core.AskV2{}, err
	}
	reader.Resolve()
	return *row, nil
}

func missingAskV2(id string) error { return core.AskNotFoundV2(id) }

func (s *server) requireReadAskV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, missingAskV2(id), core.ProjectPathAskForAPI)
}

func queueIssueHeldV2(ctx context.Context, b *pgx.Batch, key string) error {
	if core.HidesIssue(ctx, key) {
		return core.IssueNotFoundV2(key)
	}
	b.Queue(core.IssueHeldQuery, key).QueryRow(func(row pgx.Row) error {
		var held bool
		if err := row.Scan(&held); err != nil {
			return fmt.Errorf("read whether the issue exists: %w", err)
		}
		if !held {
			return core.IssueNotFoundV2(key)
		}
		return nil
	})
	return nil
}

func askListOrder(sort core.QuerySort) string {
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

func askSource(source string) (kind, id string, err error) {
	kind, id, found := strings.Cut(source, ":")
	id = strings.TrimSpace(id)
	_, notUUID := uuid.Parse(id)
	if !found || !slices.Contains(core.QuestionSourceKinds, kind) || (notUUID != nil && !mentions.IsIDPrefix(id)) {
		return "", "", core.Errorf(apicode.InvalidQuery,
			"source is <kind>:<id>, the kind one of %s and the id a whole uuid or a prefix of one", strings.Join(core.QuestionSourceKinds, ", "))
	}
	return kind, id, nil
}

const askSnapshotV2Query = `select statement_timestamp()`

func (s *server) listAsksV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[askListV2Query](r)
	include, ok := s.AskIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := core.AskV2Read{Order: askListOrder(query.Sort), MarkOf: include.MarkOf}
	state := query.State
	var sourceKind, sourceID string
	if query.Source != "" {
		kind, id, err := askSource(query.Source)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		whole, ok := s.QuestionSourceID(w, r, actor, kind, id, human)
		if !ok {
			return
		}
		sourceKind, sourceID = kind, whole
		state = cmp.Or(state, "all")
	}
	if condition := core.AskStateCondition(cmp.Or(state, "open"), true); condition != "" {
		read.Where(condition)
	}
	if len(query.Project) > 0 {
		read.Where(inboxsql.AskOwnerProject + " = any(" + read.Argument(query.Project) + "::text[])")
	}
	switch waitingOn := query.WaitingOn; {
	case waitingOn.None:
		read.Where(inboxsql.AskedOfPersonExpression + " is null")
	case waitingOn.Value == "":
	case waitingOn.Value == "me":
		person, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return
		}
		read.Where(inboxsql.AskedOfPersonExpression + " = " + read.Argument(person.ID))
	default:
		login, err := core.AllowedLogin(r.Context(), s.Deps.Store.Pool, waitingOn.Value)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		read.Where(inboxsql.AskedOfPersonExpression + " = " + read.Argument(login))
	}
	if query.AuthorSession != "" {
		read.Where("a.author->>'kind' = 'session' and a.author->>'id' = " + read.Argument(query.AuthorSession))
	}
	if query.From != nil {
		read.Where("a.created_at >= " + read.Argument(*query.From))
	}
	if query.To != nil {
		read.Where("a.created_at < " + read.Argument(*query.To))
	}

	answer, _, err := core.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (askListV2, error) {
		return s.readAskListV2(r.WithContext(ctx), actor, read, query, include, sourceKind, sourceID)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readAskListV2(r *http.Request, actor model.Actor, read core.AskV2Read, query askListV2Query, include core.AskV2Include, sourceKind, sourceID string) (askListV2, error) {
	who := actor.Recorded()
	read.Conditions = slices.Clone(read.Conditions)
	read.Arguments = slices.Clone(read.Arguments)
	read.ScopeFor = &who
	answer := askListV2{}
	var questions *core.ReferenceQuestions
	var rows []core.AskV2
	var threads *core.ListedAskThreadRows
	var asOf time.Time
	ctx, trees := r.Context(), core.WantsDisplayTrees(r)
	err := pgx.BeginTxFunc(ctx, s.Deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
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
			read.Where("a.id = any(" + read.Argument(ids) + "::uuid[])")
			read.Where(inboxsql.InboxAskVisible(read.Argument(string(access.VisibilityArgument(viewer)))))
		} else {
			credential, err := access.CredentialArgument(actor)
			if err != nil {
				return err
			}
			read.Where(inboxsql.InboxAskVisible(access.ResolveArgumentSQL(read.Argument(string(credential)))))
			b.Queue(askSnapshotV2Query).QueryRow(readSnapshotTime)
		}
		var page *core.PageQuery
		if questions == nil {
			page = &query.PageQuery
			b.Queue(read.CountsQuery(), read.Arguments...).QueryRow(func(row pgx.Row) error {
				if err := row.Scan(&answer.Count, &answer.WaitingOnHuman, &answer.WaitingOnAgent); err != nil {
					return fmt.Errorf("count the asks: %w", err)
				}
				return nil
			})
		}
		core.QueueAskV2Rows(&b, read, page, &rows)
		if err := s.SendStage(ctx, tx, &b).Close(); err != nil {
			return err
		}
		var err error
		threads, err = s.ReadAsksV2Details(ctx, tx, who, rows, include.Thread, trees)
		return err
	})
	if err != nil && !threads.RouteLookup().Failed() {
		return askListV2{}, err
	}
	threads.RouteLookup().Resolve(ctx, s.Server)
	if err := s.FinishAsksV2Read(ctx, rows, threads, trees); err != nil {
		return askListV2{}, err
	}
	answer.AsOf = core.TimestampValue(asOf)
	if questions == nil {
		answer.Page = core.NewPage(rows, answer.Count, query.PageQuery)
		return answer, nil
	}
	blocks := map[string][]string{}
	for _, question := range questions.Questions {
		blocks[question.Ask] = append(blocks[question.Ask], question.BlockID)
	}
	items := []core.AskV2{}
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
	answer.Page = core.PageOf(items, query.PageQuery)
	answer.Count = answer.Total
	answer.Document = &questions.Document
	return answer, nil
}

func (s *server) getAskV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		s.WriteHandlerError(w, r, core.AskNotFoundV2(id))
		return
	}
	includes := core.V2Query[askReadV2Query](r).Include
	heldChecked := slices.Contains(includes, "mark")
	if heldChecked && !s.RequireAskV2(w, r, id) {
		return
	}
	include, ok := s.AskIncludeOf(w, r, includes)
	if !ok {
		return
	}
	row, err := s.readAskV2(r, who, id, include)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, row)
}

func (s *server) editAskV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireReadAskV2(w, r, id) {
		return
	}
	input := core.V2Body[editAskV2Input](r)
	written := s.NewWrittenAskV2(r)
	if err := askEditShapeRefusal(input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch {
	case input.AskedOf != nil:
		actor, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return
		}
		if _, ok := s.handAskOn(w, r, actor, id, *input.AskedOf, written.ReadBack); !ok {
			return
		}
	default:
		if _, ok := s.rewordAsk(w, r, input.editAskInput, written.ReadBack); !ok {
			return
		}
	}
	written.Write(w, r, http.StatusOK)
}

func askEditShapeRefusal(input editAskV2Input) error {
	reword := input.Question != nil || input.Options != nil || input.Multiple != nil || input.Urgency != nil
	if input.AskedOf != nil && reword {
		return core.Errorf(apicode.InvalidAsk, "a PATCH of an ask rewords it or hands it on (asked_of), not both; send them as two requests")
	}
	return nil
}

func (s *server) putAskStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireReadAskV2(w, r, id) {
		return
	}
	ask, err := s.loadAsk(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	written := s.NewWrittenAskV2(r)
	switch body := core.V2BodyArm(r).(type) {
	case answerAskStateInput:
		actor, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return
		}
		if ask.State == "answered" && ask.Answer != nil {
			core.WarnLoneCRActSession(r, actor, body.Actor)
			credential, ok := s.AdmittedCredential(w, r)
			if !ok {
				return
			}
			if s.refusePersonPodDecision(w, r, "an answer") {
				return
			}
			if err := approveOnlyAnswerRefusal(credential.ApproveOnly, ask.Kind); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if err := approvalAnswerRefusal(ask, actor); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if answerChangesNothing(ask, body, actor) {
				written.WriteUnchanged(w, r, http.StatusOK, id)
				return
			}
		}
		if _, ok := s.recordAnswer(w, r, actor, body.answerAskInput, written.ReadBack, &written.People); !ok {
			return
		}
	case resolveAskStateInput:
		actor, ok := s.RequireActor(w, r, body.Actor)
		if !ok {
			return
		}
		if actor, ok = s.askCloser(w, r, actor, body.Actor, func() (model.Actor, error) { return ask.Author, nil }); !ok {
			return
		}
		if resolveChangesNothing(ask, body, actor) {
			written.WriteUnchanged(w, r, http.StatusOK, id)
			return
		}
		if _, ok := s.recordResolution(w, r, actor, body.State, body.Reason, written.ReadBack); !ok {
			return
		}
	case declineAskStateInput:
		actor, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return
		}
		if resolution := ask.Resolution; ask.State == "resolved" && resolution != nil && resolution.Kind == model.AskResolutionDeclined {
			core.WarnLoneCRActSession(r, actor, body.Actor)
			// repeat of the person's own decline is no 200 (refusePersonPodDecision).
			if s.refusePersonPodDecision(w, r, "a decline") {
				return
			}
			if declineChangesNothing(ask, body, actor) {
				written.WriteUnchanged(w, r, http.StatusOK, id)
				return
			}
		}
		if _, ok := s.recordDecline(w, r, actor, declineAskInput{Note: body.Reason, Actor: body.Actor}, written.ReadBack); !ok {
			return
		}
	default:
		s.WriteHandlerError(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of an ask is", r.URL.Path, body))
		return
	}
	written.Write(w, r, http.StatusOK)
}

func answerChangesNothing(ask model.Ask, body answerAskStateInput, actor model.Actor) bool {
	sent, current := body, body
	if sent.Text != nil {
		lined := pmdoc.LineFeeds(*sent.Text)
		sent.Text = &lined
	}
	current.Selected, current.Text = ask.Answer.Selected, ask.Answer.Text
	return core.PutChangesNothing(sent, current, core.SetBy(model.CanonicalLogin(ask.Answer.User)), actor.ID)
}

func resolveChangesNothing(ask model.Ask, body resolveAskStateInput, actor model.Actor) bool {
	resolution := ask.Resolution
	if ask.State != "resolved" || resolution == nil || resolution.Kind != body.State {
		return false
	}
	sent, current := body, body
	sent.Reason, current.Reason = strings.TrimSpace(pmdoc.LineFeeds(sent.Reason)), pmdoc.LineFeeds(resolution.Reason)
	return core.PutChangesNothing(sent, current, core.SetBy(core.ActorIdentity(resolution.Actor)), core.ActorIdentity(actor))
}

func declineChangesNothing(ask model.Ask, body declineAskStateInput, actor model.Actor) bool {
	resolution := ask.Resolution
	if ask.State != "resolved" || resolution == nil || resolution.Kind != model.AskResolutionDeclined {
		return false
	}
	note := declineNote(body.Reason)
	stored := pmdoc.LineFeeds(resolution.Reason)
	sent, current := body, body
	sent.Reason, current.Reason = &note, &stored
	return core.PutChangesNothing(sent, current, core.SetBy(core.ActorIdentity(resolution.Actor)), core.ActorIdentity(actor))
}

func (s *server) changeAskFollowerV2(
	w http.ResponseWriter, r *http.Request, follow bool, readBack func(ctx context.Context, q core.Queryer, askID, sessionID string) error,
) bool {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	askID := r.PathValue("id")
	if !s.RequireAskV2(w, r, askID) {
		return false
	}
	sessionID, ok := s.FollowerPathSession(w, r, follow)
	if !ok {
		return false
	}
	actor = actor.Recorded()
	if !human {
		if actor, ok = s.AskFollowerActor(w, r, actor, s.CallerHoldsScope(r, model.ScopePerson), sessionID, core.V2Body[core.ActorInput](r).Actor); !ok {
			return false
		}
	}
	var back func(ctx context.Context, q core.Queryer) error
	if readBack != nil {
		back = func(ctx context.Context, q core.Queryer) error { return readBack(ctx, q, askID, sessionID) }
	}
	return s.writeAskFollower(w, r, actor, askID, sessionID, follow, back)
}

func (s *server) followAskV2(w http.ResponseWriter, r *http.Request) {
	var answer model.AskFollower
	if !s.changeAskFollowerV2(w, r, true, func(ctx context.Context, q core.Queryer, askID, sessionID string) error {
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
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) unfollowAskV2(w http.ResponseWriter, r *http.Request) {
	if !s.changeAskFollowerV2(w, r, false, nil) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listIssueAsksV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := core.V2Query[core.IssueAsksV2Query](r)
	heldChecked := slices.Contains(query.Include, "mark")
	if heldChecked && !s.RequireIssueV2(w, r, key) {
		return
	}
	include, ok := s.AskIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := core.AskV2Read{Order: "a.created_at, a.id", MarkOf: include.MarkOf, ScopeFor: &who}
	read.Where("a.issue_key = " + read.Argument(key))
	if condition := core.AskStateCondition(query.State, false); condition != "" {
		read.Where(condition)
	}
	var b pgx.Batch
	if !heldChecked {
		if err := queueIssueHeldV2(r.Context(), &b, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var total int
	b.Queue(read.OwnerCountQuery(), read.Arguments...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&total); err != nil {
			return fmt.Errorf("count the issue's asks: %w", err)
		}
		return nil
	})
	var rows []core.AskV2
	core.QueueAskV2Rows(&b, read, &query.PageQuery, &rows)
	if err := s.Deps.Store.Pool.SendBatchInOneTrip(r.Context(), &b).Close(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.CompleteAsksV2(r.Context(), r, who, rows, include.Thread); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(rows, total, query.PageQuery))
}

func (s *server) createIssueAskV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	written := s.NewWrittenAskV2(r)
	_, advice, suggestions, ok := s.OpenAsk(w, r, core.IssueOwner(key), core.V2Body[core.CreateAskInput](r), written.ReadBack, &written.People)
	if !ok {
		return
	}
	row, err := written.Answer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, core.WithSuggestions(row, advice, suggestions))
}
