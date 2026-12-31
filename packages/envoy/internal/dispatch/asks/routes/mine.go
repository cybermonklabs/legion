package routes

import (
	"errors"
	"net/http"
	"strings"
	"time"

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

// AskSnoozeInput says until when a person puts an ask off.
type AskSnoozeInput struct {
	SnoozedUntil *string `json:"snoozed_until" required:"true"`
}

// UserAskSnooze says until when a person put an ask off.
type UserAskSnooze struct {
	SnoozedUntil string `json:"snoozed_until"`
}

// PutSnooze puts an ask off for the person who asks.
func (h *Routes) PutSnooze(w http.ResponseWriter, r *http.Request) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	var input AskSnoozeInput
	if !h.decode(w, r, &input) {
		return
	}
	if input.SnoozedUntil == nil {
		h.refuse(w, r, apicode.SnoozeInput, "snoozed_until is required")
		return
	}
	until, err := time.Parse(time.RFC3339, *input.SnoozedUntil)
	if err != nil {
		h.refuse(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp")
		return
	}
	stored, events, err := h.Asks.Snooze(r.Context(), id, &until, person)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Wrote(r.Context(), id, nil, events...)
	h.Kit.Answer(w, http.StatusOK, UserAskSnooze{SnoozedUntil: apiform.Timestamp(stored)})
}

// DeleteSnooze takes back that the person who asks put an ask off.
func (h *Routes) DeleteSnooze(w http.ResponseWriter, r *http.Request) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	_, events, err := h.Asks.Snooze(r.Context(), id, nil, person)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Wrote(r.Context(), id, nil, events...)
	w.WriteHeader(http.StatusNoContent)
}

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

// PutAgreement marks the answer of an ask for the person who asks, or takes the mark off, on /api/v1.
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
	h.putAgreement(w, r, person, id, input, "the event_id GET /api/v1/me/answers carries on the answer's row",
		apicode.Refuse(apicode.NotFound, "no ask %s", id))
}

// PutAgreementV2 marks the answer of an ask for the person who asks, or takes the mark off, on /api/v2.
func (h *Routes) PutAgreementV2(w http.ResponseWriter, r *http.Request, input AnswerAgreementInput) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id, ok := h.readableAsk(w, r)
	if !ok {
		return
	}
	h.putAgreement(w, r, person, id, input, "the answer_event_id GET /api/v2/me/answers carries on the answer's row", NoAsk(id))
}

func (h *Routes) putAgreement(w http.ResponseWriter, r *http.Request, person model.Actor, id string, input AnswerAgreementInput, namedBy string, missing error) {
	if input.AnswerEventID == nil || *input.AnswerEventID <= 0 {
		h.refuse(w, r, apicode.InvalidBody, "answer_event_id is required: "+namedBy)
		return
	}
	if input.Agreed == nil {
		h.refuse(w, r, apicode.InvalidBody, "agreed is required: true marks the answer, and false takes the mark off")
		return
	}
	agreement, err := h.Asks.Agree(r.Context(), id, *input.AnswerEventID, namedBy, *input.Agreed, person)
	if errors.Is(err, asks.ErrNone) {
		err = missing
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, AnswerAgreement{
		AskID: id, AnswerEventID: *input.AnswerEventID, Agreed: agreement.Agreed, AgreedAt: apiform.TimestampPtr(agreement.At),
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
	person, ok := h.person(w, r)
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
	marks, total, err := h.Asks.Reads.Agreements(r.Context(), model.CanonicalLogin(person.ID), *model.ServerViewer, ids, asks.Page{Limit: limit, Offset: offset})
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if len(marks) == 0 {
		total = 0
	}
	h.Kit.Answer(w, http.StatusOK, model.MyAgreementsResponse{Rows: marks, Total: total, Limit: limit, Offset: offset})
}

// MyAgreementsV2Query names a page of a person's own marks on answers.
type MyAgreementsV2Query struct {
	routing.PageQuery
	Ask []string `query:"ask,comma"`
}

// ListMyAgreementsV2 lists the marks of the person who asks, on /api/v2.
func (h *Routes) ListMyAgreementsV2(w http.ResponseWriter, r *http.Request, query MyAgreementsV2Query) {
	person, viewer, ok := h.personAndViewer(w, r)
	if !ok {
		return
	}
	ids, err := askIDsOf(query.Ask)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	marks, total, err := h.Asks.Reads.Agreements(r.Context(), model.CanonicalLogin(person.ID), viewer, ids, asks.Page(query.PageQuery))
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(marks, total, query.PageQuery))
}

func namedAsks(r *http.Request) ([]string, error) {
	values, named := r.URL.Query()["ask"]
	if !named {
		return nil, nil
	}
	if len(values) != 1 {
		return nil, apicode.Refuse(apicode.InvalidQuery, "ask is one comma list of ask ids")
	}
	return askIDsOf(strings.Split(values[0], ","))
}

func askIDsOf(items []string) ([]string, error) {
	if items == nil {
		return nil, nil
	}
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

// MyAnswersV2Query names a page of a person's own answers.
type MyAnswersV2Query struct {
	routing.PageQuery
}

// ListMyAnswers lists what the person who asks answered and replied, on /api/v1.
func (h *Routes) ListMyAnswers(w http.ResponseWriter, r *http.Request) {
	person, ok := h.person(w, r)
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
	said, total, err := h.Asks.Reads.SaidByUnchecked(r.Context(), person, filters, page)
	if err == nil {
		err = h.Asks.Reads.ScopeTokens(r.Context(), person, said)
	}
	if err != nil {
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
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	page := asks.Page(query.PageQuery)
	said, total, err := h.Asks.Reads.SaidByUnchecked(r.Context(), person, ownhistory.Filters{}, page)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	answers := h.myAnswers(r, said, total, page)
	items := make([]displaymodel.MyAnswerItem, len(answers.Rows))
	for index := range answers.Rows {
		items[index] = answers.Rows[index].MyAnswerItem
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(items, answers.Total, query.PageQuery))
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
