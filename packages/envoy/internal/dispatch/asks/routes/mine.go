package routes

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		AskID: id, AnswerEventID: *input.AnswerEventID, Agreed: agreement.Agreed, AgreedAt: apiform.TimestampPtr(agreement.At),
		ThroughToken: agreement.Token,
	})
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
	marks, total, err := h.Asks.Reads.Agreements(r.Context(), model.CanonicalLogin(person.ID), ids, asks.Page{Limit: limit, Offset: offset})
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
	answers, err := h.myAnswers(r, person, asks.Page{Limit: limit, Offset: offset}, filters)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if len(answers.Rows) == 0 {
		answers.Total = 0
	}
	h.Kit.Answer(w, http.StatusOK, answers)
}

// MyAnswerItemV2 is either an answer or a reply in the caller's answer history.
type MyAnswerItemV2 struct {
	Kind string `json:"kind"`
	arm  any
}

func (item MyAnswerItemV2) MarshalJSON() ([]byte, error) {
	return json.Marshal(item.arm)
}

// MyAnswerV2 carries the answer and the caller's mark on it, if any.
type MyAnswerV2 struct {
	displaymodel.MyAnswerAsk
	Answer  displaymodel.AskAnswerWithTree `json:"answer"`
	Current bool                           `json:"current"`
	model.NamedDocument
	EventID         int64                `json:"event_id"`
	ThroughToken    *model.MyAnswerToken `json:"through_token"`
	Agreement       *MyAgreementV2       `json:"agreement"`
	WaitingOnPerson *string              `json:"waiting_on_person"`
}

// MyReplyV2 carries a reply in the caller's answer history.
type MyReplyV2 struct {
	displaymodel.MyAnswerAsk
	Current bool                       `json:"current"`
	Reply   displaymodel.MyAnswerReply `json:"reply"`
	model.NamedDocument
	WaitingOnPerson *string `json:"waiting_on_person"`
}

// MyAgreementV2 gives the caller's mark and the first later answer when present.
type MyAgreementV2 struct {
	AgreedAt     time.Time                `json:"agreed_at"`
	Change       *model.MyAgreementChange `json:"change"`
	ThroughToken *model.MyAgreementToken  `json:"through_token"`
}

var myAnswerArms = map[string]any{"answer": MyAnswerV2{}, "reply": MyReplyV2{}}

// MyAnswerArms gives the schema type for each kind of answer history item.
func MyAnswerArms() map[string]any {
	return maps.Clone(myAnswerArms)
}

// ListMyAnswersV2 reads a page of visible answers, replies and agreement marks.
func (h *Routes) ListMyAnswersV2(w http.ResponseWriter, r *http.Request, query MyAnswersV2Query) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	credential, err := access.CredentialArgument(caller.Actor)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	ctx := r.Context()
	var said []asks.Said
	var marks []model.MyAgreementRow
	var total int
	if err := h.Asks.Reads.Snapshot(ctx, func(tx store.Tx) error {
		reads := h.Asks.Reads.InRead(tx)
		var err error
		said, total, err = reads.SaidBy(ctx, person, credential, asks.Page(query.PageQuery))
		if err != nil {
			return err
		}
		var events []int64
		for _, one := range said {
			if one.Event != nil {
				events = append(events, *one.Event)
			}
		}
		marks, err = reads.AgreementsForAnswers(ctx, model.CanonicalLogin(person.ID), events)
		return err
	}); err != nil {
		h.Kit.Refuse(w, r, fmt.Errorf("read my answers: %w", err))
		return
	}
	byEvent := make(map[int64]*MyAgreementV2, len(marks))
	for _, mark := range marks {
		byEvent[mark.AnswerEventID] = &MyAgreementV2{AgreedAt: mark.AgreedAt, Change: mark.Change, ThroughToken: mark.ThroughToken}
	}
	reader := h.Kit.Trees(ctx, texttrees.Wanted(r))
	rows := make([]displaymodel.MyAnswerRow, len(said))
	for index, one := range said {
		fillMyAnswer(&rows[index], one, reader)
	}
	reader.Resolve()
	items := make([]MyAnswerItemV2, len(rows))
	for index, row := range rows {
		var waiting *string
		if row.WaitingOnPerson != "" {
			waiting = &row.WaitingOnPerson
		}
		switch myAnswerArms[row.Kind].(type) {
		case MyAnswerV2:
			items[index].arm = MyAnswerV2{
				MyAnswerAsk: row.MyAnswerAsk, Answer: *row.Answer, Current: row.Current, NamedDocument: row.NamedDocument,
				EventID: *row.EventID, ThroughToken: row.ThroughToken, Agreement: byEvent[*row.EventID], WaitingOnPerson: waiting,
			}
		case MyReplyV2:
			items[index].arm = MyReplyV2{
				MyAnswerAsk: row.MyAnswerAsk, Current: row.Current, Reply: *row.Reply, NamedDocument: row.NamedDocument, WaitingOnPerson: waiting,
			}
		default:
			h.Kit.Refuse(w, r, fmt.Errorf("the answers read gave a row of kind %q, which names no answer history item", row.Kind))
			return
		}
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(items, total, query.PageQuery))
}

func (h *Routes) myAnswers(r *http.Request, person model.Actor, page asks.Page, filters ownhistory.Filters) (displaymodel.MyAnswersResponse, error) {
	said, total, err := h.Asks.Reads.SaidByUnchecked(r.Context(), person, filters, page)
	if err != nil {
		return displaymodel.MyAnswersResponse{}, err
	}
	reader := h.Kit.Trees(r.Context(), texttrees.Wanted(r))
	response := displaymodel.MyAnswersResponse{Rows: make([]displaymodel.MyAnswerRow, len(said)), Total: total, Limit: page.Limit, Offset: page.Offset}
	for index, one := range said {
		fillMyAnswer(&response.Rows[index], one, reader)
	}
	reader.Resolve()
	return response, nil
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
