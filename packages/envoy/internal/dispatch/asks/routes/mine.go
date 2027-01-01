package routes

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// AnswerAgreementInput marks an answer that a person agrees with, or takes the mark off.
type AnswerAgreementInput struct {
	AnswerEventID *int64 `json:"answer_event_id" required:"true"`
	Agreed        *bool  `json:"agreed" required:"true"`
}

// AnswerAgreement is a person's mark on an answer.
type AnswerAgreement struct {
	AskID         string                  `json:"ask_id"`
	AnswerEventID int64                   `json:"answer_event_id"`
	Agreed        bool                    `json:"agreed"`
	AgreedAt      *string                 `json:"agreed_at"`
	ThroughToken  *model.MyAgreementToken `json:"through_token,omitempty"`
}

// PutAgreement marks the answer of an ask for the person who asks, or takes the mark off.
func (h *Routes) PutAgreement(w http.ResponseWriter, r *http.Request) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	var input AnswerAgreementInput
	if !h.decode(w, r, &input) {
		return
	}
	if input.AnswerEventID == nil || *input.AnswerEventID <= 0 {
		h.refuse(w, r, apicode.InvalidBody, "answer_event_id is required: the event_id GET /api/v1/me/answers carries on the answer's row")
		return
	}
	if input.Agreed == nil {
		h.refuse(w, r, apicode.InvalidBody, "agreed is required: true marks the answer, and false takes the mark off")
		return
	}
	agreement, err := h.Asks.Agree(r.Context(), id, *input.AnswerEventID, *input.Agreed, person)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, AnswerAgreement{
		AskID: id, AnswerEventID: agreement.AnswerEventID, Agreed: agreement.Agreed, AgreedAt: apiform.TimestampPtr(agreement.At),
		ThroughToken: agreement.Token,
	})
}

func (h *Routes) personAndViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	person, ok := h.person(w, r)
	if !ok {
		return model.Actor{}, model.Viewer{}, false
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return model.Actor{}, model.Viewer{}, false
	}
	viewer, err := h.Kit.Viewer(r.Context(), caller.Actor)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	return person, viewer, true
}

// ListMyAgreements lists the marks of the person who asks, on /api/v1.
func (h *Routes) ListMyAgreements(w http.ResponseWriter, r *http.Request) {
	person, viewer, ok := h.personAndViewer(w, r)
	if !ok {
		return
	}
	limit, offset, err := ownhistory.Page(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	ids, err := namedAsks(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	marks, total, err := h.Asks.Reads.Agreements(r.Context(), model.CanonicalLogin(person.ID), viewer, ids, asks.Page{Limit: limit, Offset: offset})
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, model.MyAgreementsResponse{Rows: marks, Total: total, Limit: limit, Offset: offset})
}

func namedAsks(r *http.Request) ([]string, error) {
	values, named := r.URL.Query()["ask"]
	if !named {
		return nil, nil
	}
	if len(values) != 1 {
		return nil, apicode.Refuse(apicode.InvalidQuery, "ask is one comma list of ask ids")
	}
	items := strings.Split(values[0], ",")
	if len(items) > ownhistory.MaxLimit {
		return nil, apicode.Refuse(apicode.InvalidQuery, "ask names %d asks, and a read names at most %d", len(items), ownhistory.MaxLimit)
	}
	ids := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		parsed, err := uuid.Parse(strings.TrimSpace(item))
		if err != nil {
			return nil, apicode.Refuse(apicode.InvalidQuery, "ask names %q, which is no ask id", item)
		}
		if id := parsed.String(); !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// MyAnswersV2Query pages a person's own answers and filters by the recorded act.
type MyAnswersV2Query struct {
	ownhistory.V2Query
	Session *string `query:"session"`
	TokenID *string `query:"token_id"`
}

func (query MyAnswersV2Query) filters() (ownhistory.Filters, error) {
	filters, err := query.V2Query.Filters()
	return filters.WithRecordedAct(query.Session, query.TokenID), err
}

// ListMyAnswers lists what the person who asks answered and replied, on /api/v1.
func (h *Routes) ListMyAnswers(w http.ResponseWriter, r *http.Request) {
	person, viewer, ok := h.personAndViewer(w, r)
	if !ok {
		return
	}
	limit, offset, err := ownhistory.Page(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	filters, err := ownhistory.Parse(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	page := asks.Page{Limit: limit, Offset: offset}
	said, total, err := h.Asks.Reads.SaidBy(r.Context(), person, viewer, "", filters, page)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if err := h.hideUnseenAnswerSessions(r.Context(), viewer, said); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	answers := h.myAnswers(r, said, total, page)
	if len(answers.Rows) == 0 {
		answers.Total = 0
	}
	h.Kit.Answer(w, http.StatusOK, answers)
}

// ListMyAnswersV2 lists what the person who asks answered and replied, on /api/v2.
func (h *Routes) ListMyAnswersV2(w http.ResponseWriter, r *http.Request, query MyAnswersV2Query) {
	person, viewer, ok := h.personAndViewer(w, r)
	if !ok {
		return
	}
	filters, err := query.filters()
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	page := asks.Page(query.PageQuery)
	said, total, err := h.Asks.Reads.SaidBy(r.Context(), person, viewer, "", filters, page)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if err := h.hideUnseenAnswerSessions(r.Context(), viewer, said); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	answers := h.myAnswers(r, said, total, page)
	items := make([]displaymodel.MyAnswerV2, len(answers.Rows))
	for index, row := range answers.Rows {
		items[index] = displaymodel.MyAnswerV2{MyAnswerRow: row, AnswerEventID: row.EventID}
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(items, answers.Total, query.PageQuery))
}

// MyAskAnswerRow is an own-history row for a single ask, with its issue placement.
type MyAskAnswerRow displaymodel.MyAnswerRow

// MyAskAnswersV2Query pages the history of one ask and filters by the recorded act.
type MyAskAnswersV2Query struct {
	routing.PageQuery
	Session *string `query:"session"`
	TokenID *string `query:"token_id"`
}

// ListMyAskAnswersV2 lists what the caller answered and replied on the ask that the path names.
func (h *Routes) ListMyAskAnswersV2(w http.ResponseWriter, r *http.Request, query MyAskAnswersV2Query) {
	person, viewer, ok := h.personAndViewer(w, r)
	id := r.PathValue("id")
	if !ok || !h.Kit.RequireRead(w, r, NoAsk(id)) {
		return
	}
	if _, err := uuid.Parse(id); err != nil {
		h.Kit.Refuse(w, r, NoAsk(id))
		return
	}
	filters := (ownhistory.Filters{}).WithRecordedAct(query.Session, query.TokenID)
	page := asks.Page(query.PageQuery)
	said, total, err := h.Asks.Reads.SaidBy(r.Context(), person, viewer, id, filters, page)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if err := h.hideUnseenAnswerSessions(r.Context(), viewer, said); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	answers := h.myAnswers(r, said, total, page)
	items := make([]MyAskAnswerRow, len(answers.Rows))
	for index, row := range answers.Rows {
		items[index] = MyAskAnswerRow(row)
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(items, answers.Total, query.PageQuery))
}

func (h *Routes) hideUnseenAnswerSessions(ctx context.Context, viewer model.Viewer, said []asks.Said) error {
	var ids []string
	for _, one := range said {
		if one.Answer != nil && one.Answer.Act != nil && one.Answer.Act.Session != "" {
			ids = append(ids, one.Answer.Act.Session)
		}
		if one.Token != nil && one.Token.Session != "" {
			ids = append(ids, one.Token.Session)
		}
	}
	slices.Sort(ids)
	seen, err := h.Kit.VisibleSessions(ctx, viewer, slices.Compact(ids))
	if err != nil {
		return err
	}
	for _, one := range said {
		if one.Answer != nil && one.Answer.Act != nil {
			act := one.Answer.Act
			if act.Session != "" && !seen[act.Session] {
				act.Session = ""
				act.SessionProven = false
			}
		}
		if one.Token != nil && !seen[one.Token.Session] {
			one.Token.Session = ""
		}
	}
	return nil
}

func (h *Routes) myAnswers(r *http.Request, said []asks.Said, total int, page asks.Page) displaymodel.MyAnswersResponse {
	reader := h.Kit.Trees(r.Context(), texttrees.Wanted(r))
	response := displaymodel.MyAnswersResponse{Rows: make([]displaymodel.MyAnswerRow, len(said)), Total: total, Limit: page.Limit, Offset: page.Offset}
	for index, one := range said {
		fillMyAnswer(&response.Rows[index], one, reader)
	}
	reader.Resolve()
	return response
}

func fillMyAnswer(row *displaymodel.MyAnswerRow, said asks.Said, reader *texttrees.Reader) {
	row.At, row.Kind, row.AskID, row.Ref, row.Question, row.AskKind = said.At, said.Kind, said.AskID, said.Ref, said.Question, said.AskKind
	row.AskState, row.EditedAt, row.WaitingOnPerson = said.State, apiform.TimestampPtr(said.EditedAt), said.Person
	row.EventID, row.Current, row.ThroughToken = said.Event, said.Current, said.Token
	row.NamedDocument, row.Root = model.NamedDocumentOf(said.Scope), said.Root
	if issue := said.Issue; issue != nil {
		row.Owner.Issue, row.Project = &model.OpenAskIssue{Key: issue.Key, Title: issue.Title}, issue.Project
	}
	row.Owner.Document = said.Document
	reader.Text(&row.QuestionTree, row.Question)
	row.Answer = texttrees.NewAskAnswer(said.Answer, reader)
	if reply := said.Reply; reply != nil {
		row.Reply = &displaymodel.MyAnswerReply{
			ID: reply.ID, Body: reply.Body, EditedAt: reply.EditedAt, DeletedAt: reply.DeletedAt, DeletedBy: reply.DeletedBy,
			NamedDocument: model.NamedDocumentOf(reply.Scope),
		}
		reader.Body(&row.Reply.BodyTree, reply.Body)
	}
}
