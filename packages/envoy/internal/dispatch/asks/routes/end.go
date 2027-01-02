package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// AnswerAskInput is a person's answer to an ask.
type AnswerAskInput struct {
	Selected         []string        `json:"selected"`
	Text             *string         `json:"text"`
	ExpectedEditedAt json.RawMessage `json:"expected_edited_at" required:"true"`
	ExpectedAnswerAt json.RawMessage `json:"expected_answer_at"`
	Actor            *model.Actor    `json:"actor"`
}

// Answer answers an ask on /api/v1.
func (h *Routes) Answer(w http.ResponseWriter, r *http.Request) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	var input AnswerAskInput
	if !h.decode(w, r, &input) {
		return
	}
	answered := &outcome{routes: h, w: w, r: r, status: http.StatusOK, shape: func(_ context.Context, _ pgx.Tx, _ *asks.Reads, written asking.Written) (any, error) {
		return displaymodel.AskMentionResponse{ShapedAsk: h.shaped(r, written.Ask), People: written.People}, nil
	}}
	if h.answer(w, r, person, id, input, answered.handOver) {
		answered.send()
	}
}

func (h *Routes) answer(w http.ResponseWriter, r *http.Request, person model.Actor, id string, input AnswerAskInput, last asking.LastStep) bool {
	if h.refusePersonPod(w, r, ToAnswer) {
		return false
	}
	person, ok := h.actingSession(w, r, person, input.Actor)
	if !ok {
		return false
	}
	answer, err := AnswerOf(input)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return false
	}
	answer.ApproveOnly = caller.Credential.ApproveOnly
	if !h.mayRead(w, r) {
		return false
	}
	written, err := h.Asks.Answer(r.Context(), id, answer, person, last)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	h.Kit.Wrote(r.Context(), id, nil, written.CommittedAt, written.Events...)
	return true
}

// AnswerOf is the answer that a request gives, or why its form is refused. Whether it is ApproveOnly is
// the credential's to say.
func AnswerOf(input AnswerAskInput) (asking.Answer, error) {
	answer := asking.Answer{Selected: input.Selected}
	if input.Text != nil {
		answer.Text = new(pmdoc.LineFeeds(*input.Text))
		if length := text.Units16(*answer.Text); length > contracts.DispatchEventBodyMax {
			return asking.Answer{}, apiform.CapExceeded("text", length, contracts.DispatchEventBodyMax)
		}
	}
	var provided bool
	var err error
	if answer.EditedAt, provided, err = precondition("expected_edited_at", input.ExpectedEditedAt); err != nil {
		return asking.Answer{}, err
	}
	if !provided {
		return asking.Answer{}, apicode.RefuseInput("expected_edited_at", apicode.AskRevisionRequired, "expected_edited_at is required")
	}
	if answer.Replaces, err = replacedAnswer(input.ExpectedAnswerAt); err != nil {
		return asking.Answer{}, err
	}
	return answer, nil
}

func precondition(field string, raw json.RawMessage) (value *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, apicode.Refuse(apicode.InvalidAnswer, "%s must be an RFC3339 timestamp or null", field)
		}
		return &text, nil
	})
}

func replacedAnswer(raw json.RawMessage) (*time.Time, error) {
	text, _, err := precondition("expected_answer_at", raw)
	if err != nil || text == nil {
		return nil, err
	}
	at, err := time.Parse(time.RFC3339Nano, *text)
	if err != nil {
		return nil, apicode.Refuse(apicode.InvalidAnswer, "expected_answer_at must be an RFC3339 timestamp or null")
	}
	return &at, nil
}

// ResolveAskInput closes an ask without an answer.
type ResolveAskInput struct {
	Kind   string       `json:"kind" required:"true"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

// Resolve closes an ask without an answer on /api/v1.
func (h *Routes) Resolve(w http.ResponseWriter, r *http.Request) {
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	var input ResolveAskInput
	if !h.decode(w, r, &input) {
		return
	}
	closer, ok := h.closer(w, r, input.Actor, func() (model.Actor, bool) {
		if !h.mayRead(w, r) {
			return model.Actor{}, false
		}
		ask, err := h.Asks.Reads.AskUnchecked(r.Context(), id)
		if err != nil {
			h.Kit.Refuse(w, r, err)
		}
		return ask.Author, err == nil
	})
	if !ok {
		return
	}
	resolved := h.shapedOutcome(w, r)
	if h.resolve(w, r, closer, id, input.Kind, input.Reason, resolved.handOver) {
		resolved.send()
	}
}

func (h *Routes) closer(w http.ResponseWriter, r *http.Request, supplied *model.Actor, author func() (model.Actor, bool)) (model.Actor, bool) {
	writer, session, ok := h.writerOrPerson(w, r, supplied)
	if !ok {
		return model.Actor{}, false
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	isPerson := caller.Credential.IsPerson()
	if CloserActsAsPerson(writer, isPerson, model.Actor{}) {
		asker, ok := author()
		if !ok {
			return model.Actor{}, false
		}
		if CloserActsAsPerson(writer, isPerson, asker) {
			return h.personWithAgent(w, r, supplied)
		}
	}
	if err := h.Kit.ChargeWriter(r, session, supplied); err != nil {
		h.Kit.Refuse(w, r, err)
		return model.Actor{}, false
	}
	return writer, true
}

// CloserActsAsPerson says that writer closes the ask of another as its person: isPerson says that its
// credential is that person's. With no asker it says whether who asked decides that.
func CloserActsAsPerson(writer model.Actor, isPerson bool, asker model.Actor) bool {
	return isPerson && writer.Kind == "session" && !asker.SameAs(writer)
}

func (h *Routes) resolve(w http.ResponseWriter, r *http.Request, closer model.Actor, id, kind, reason string, last asking.LastStep) bool {
	kind, reason, err := ResolutionOf(kind, reason)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return false
	}
	if !h.mayRead(w, r) {
		return false
	}
	written, err := h.Asks.Resolve(r.Context(), id, kind, reason, closer, caller.Credential.PersonPod, last)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	h.Kit.Wrote(r.Context(), id, nil, written.CommittedAt, written.Events...)
	return true
}

// ResolutionOf is the kind and the reason of a resolution as they are stored, or why a request may not give
// them.
func ResolutionOf(kind, reason string) (string, string, error) {
	kind = strings.TrimSpace(kind)
	reason = strings.TrimSpace(pmdoc.LineFeeds(reason))
	if kind != "retracted" && kind != "resolved" {
		return "", "", apicode.Refuse(apicode.InvalidResolution, `resolution kind must be "retracted" or "resolved", not %s`, strconv.Quote(kind))
	}
	if reason == "" {
		return "", "", apicode.Refuse(apicode.InvalidResolution, "resolution requires a kind and reason")
	}
	if length := text.Units16(reason); length > contracts.DispatchEventBodyMax {
		return "", "", apiform.CapExceeded("reason", length, contracts.DispatchEventBodyMax)
	}
	if strings.HasPrefix(reason, asks.SettlementRetractionReason) {
		return "", "", apicode.Refuse(apicode.InvalidResolution,
			"reason may not begin with %s, which marks a retraction the document's settlement wrote", strconv.Quote(asks.SettlementRetractionReason))
	}
	return kind, reason, nil
}

// DeclineAskInput closes an ask because the person asked does not want to decide it.
type DeclineAskInput struct {
	Note  *string      `json:"note"`
	Actor *model.Actor `json:"actor"`
}

// Decline declines an ask on /api/v1.
func (h *Routes) Decline(w http.ResponseWriter, r *http.Request) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	var input DeclineAskInput
	if !h.decode(w, r, &input) {
		return
	}
	declined := h.shapedOutcome(w, r)
	if h.decline(w, r, person, id, input, nil, declined.handOver) {
		declined.send()
	}
}

func (h *Routes) decline(
	w http.ResponseWriter, r *http.Request, person model.Actor, id string, input DeclineAskInput, expectedEditedAt json.RawMessage, last asking.LastStep,
) bool {
	if h.refusePersonPod(w, r, ToDecline) {
		return false
	}
	person, ok := h.actingSession(w, r, person, input.Actor)
	if !ok {
		return false
	}
	decline, err := DeclineOf(input.Note, expectedEditedAt)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	if !h.mayRead(w, r) {
		return false
	}
	written, err := h.Asks.Decline(r.Context(), id, decline, person, last)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	h.Kit.Wrote(r.Context(), id, nil, written.CommittedAt, written.Events...)
	return true
}

// DeclineOf is the decline that a request gives, or why its form is refused: its note as it is stored,
// and the version of the ask that expectedEditedAt names, where the request sends it.
func DeclineOf(sent *string, expectedEditedAt json.RawMessage) (asking.Decline, error) {
	note := strings.TrimSpace(pmdoc.LineFeeds(textOf(sent)))
	if length := text.Units16(note); length > contracts.DispatchEventBodyMax {
		return asking.Decline{}, apiform.CapExceeded("note", length, contracts.DispatchEventBodyMax)
	}
	editedAt, named, err := precondition("expected_edited_at", expectedEditedAt)
	if err != nil {
		return asking.Decline{}, err
	}
	decline := asking.Decline{Note: note}
	if named {
		decline.Read = &asking.Version{EditedAt: editedAt}
	}
	return decline, nil
}

type (
	// AnswerAskStateInput answers the ask.
	AnswerAskStateInput struct {
		State string `json:"state"`
		AnswerAskInput
	}
	// ResolveAskStateInput closes the ask without an answer.
	ResolveAskStateInput struct {
		State  string       `json:"state"`
		Reason string       `json:"reason" required:"true"`
		Actor  *model.Actor `json:"actor"`
	}
	// DeclineAskStateInput declines the ask. ExpectedEditedAt names the version of the ask that the
	// person read, as AnswerAskInput's does; a decline that sends none declines the version the ask holds.
	DeclineAskStateInput struct {
		State            string          `json:"state"`
		Reason           *string         `json:"reason"`
		ExpectedEditedAt json.RawMessage `json:"expected_edited_at"`
		Actor            *model.Actor    `json:"actor"`
	}
)

// PutStateV2 answers, closes or declines an ask on /api/v2, by the type of body. A body that says
// again what the ask holds already changes nothing.
func (h *Routes) PutStateV2(w http.ResponseWriter, r *http.Request, body any) {
	id, ok := h.readableAsk(w, r)
	if !ok {
		return
	}
	ask, err := h.Asks.Reads.AskUnchecked(r.Context(), id)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	position, err := h.Asks.PositionOf(r.Context(), ask.Anchor, "", false)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	put := h.outcomeV2(w, r, position)
	var unchanged bool
	switch body := body.(type) {
	case AnswerAskStateInput:
		unchanged, ok = h.putAnswer(w, r, ask, body, put.handOver)
	case ResolveAskStateInput:
		unchanged, ok = h.putResolution(w, r, ask, body, put.handOver)
	case DeclineAskStateInput:
		unchanged, ok = h.putDecline(w, r, ask, body, put.handOver)
	default:
		h.Kit.Refuse(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of an ask is", r.URL.Path, body))
		return
	}
	if !ok {
		return
	}
	if unchanged {
		if put.body, err = put.shape(r.Context(), nil, h.Asks.Reads, asking.Written{Ask: ask}); err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
	}
	put.send()
}

func (h *Routes) putAnswer(w http.ResponseWriter, r *http.Request, ask asks.Ask, body AnswerAskStateInput, last asking.LastStep) (unchanged, ok bool) {
	person, ok := h.personWithCredential(w, r)
	if !ok {
		return false, false
	}
	if ask.State == asks.StateAnswered && ask.Answer != nil {
		apiform.WarnActingSession(r.Context(), person, body.Actor)
		caller, ok := h.caller(w, r)
		if !ok || h.refusePersonPod(w, r, ToAnswer) {
			return false, false
		}
		repeats, err := RepeatsAnswer(ask, body, person, caller.Credential.ApproveOnly)
		if err != nil {
			h.Kit.Refuse(w, r, err)
			return false, false
		}
		if repeats {
			return true, h.chargeUnchanged(w, r, person, body.Actor)
		}
	}
	return false, h.answer(w, r, person, ask.ID, body.AnswerAskInput, last)
}

// RepeatsAnswer says that person sends in body the answer that the ask holds already. It refuses a
// person who may not answer the ask that is answered. approveOnly says that their credential answers
// approval requests alone.
func RepeatsAnswer(ask asks.Ask, body AnswerAskStateInput, person model.Actor, approveOnly bool) (bool, error) {
	held := ask.Answer
	if ask.State != asks.StateAnswered || held == nil {
		return false, nil
	}
	if err := asking.RefuseAnswerer(ask.Kind, person, approveOnly); err != nil {
		return false, err
	}
	sent, current := body, body
	if sent.Text != nil {
		sent.Text = new(pmdoc.LineFeeds(*sent.Text))
	}
	current.Selected, current.Text = held.Selected, held.Text
	return apiform.ChangesNothing(sent, current, apiform.SetBy(model.CanonicalLogin(held.User)), person.ID), nil
}

func (h *Routes) putResolution(w http.ResponseWriter, r *http.Request, ask asks.Ask, body ResolveAskStateInput, last asking.LastStep) (unchanged, ok bool) {
	closer, ok := h.closer(w, r, body.Actor, func() (model.Actor, bool) { return ask.Author, true })
	if !ok {
		return false, false
	}
	if ResolutionChangesNothing(ask, body, closer) {
		return true, true
	}
	return false, h.resolve(w, r, closer, ask.ID, body.State, body.Reason, last)
}

// ResolutionChangesNothing says that closer resolved the ask in the words of body already.
func ResolutionChangesNothing(ask asks.Ask, body ResolveAskStateInput, closer model.Actor) bool {
	held := ask.Resolution
	if ask.State != asks.StateResolved || held == nil || held.Kind != body.State {
		return false
	}
	sent, current := body, body
	sent.Reason, current.Reason = strings.TrimSpace(pmdoc.LineFeeds(sent.Reason)), pmdoc.LineFeeds(held.Reason)
	return apiform.ChangesNothing(sent, current, apiform.SetBy(apiform.IdentityOf(held.Actor)), apiform.IdentityOf(closer))
}

func (h *Routes) putDecline(w http.ResponseWriter, r *http.Request, ask asks.Ask, body DeclineAskStateInput, last asking.LastStep) (unchanged, ok bool) {
	person, ok := h.personWithCredential(w, r)
	if !ok {
		return false, false
	}
	if held := ask.Resolution; ask.State == asks.StateResolved && held != nil && held.Kind == model.AskResolutionDeclined {
		apiform.WarnActingSession(r.Context(), person, body.Actor)
		if h.refusePersonPod(w, r, ToDecline) {
			return false, false
		}
		if DeclineChangesNothing(ask, body, person) {
			return true, h.chargeUnchanged(w, r, person, body.Actor)
		}
	}
	return false, h.decline(w, r, person, ask.ID, DeclineAskInput{Note: body.Reason, Actor: body.Actor}, body.ExpectedEditedAt, last)
}

// DeclineChangesNothing says that person declined the ask with the note of body already.
func DeclineChangesNothing(ask asks.Ask, body DeclineAskStateInput, person model.Actor) bool {
	held := ask.Resolution
	if ask.State != asks.StateResolved || held == nil || held.Kind != model.AskResolutionDeclined {
		return false
	}
	sent, current := body, body
	sent.Reason = new(strings.TrimSpace(pmdoc.LineFeeds(textOf(body.Reason))))
	current.Reason = new(pmdoc.LineFeeds(held.Reason))
	return apiform.ChangesNothing(sent, current, apiform.SetBy(apiform.IdentityOf(held.Actor)), apiform.IdentityOf(person))
}
