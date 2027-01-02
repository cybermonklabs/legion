package routes

import (
	"context"
	"net/http"
	"strconv"

	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// EditAskInput is what a change of an ask's words gives. A field that is nil stays.
type EditAskInput struct {
	Question    *string            `json:"question"`
	Options     *[]model.AskOption `json:"options"`
	Multiple    *bool              `json:"multiple"`
	Urgency     *string            `json:"urgency" closedset:"urgency"`
	Actor       *model.Actor       `json:"actor"`
	DeleteCount *int64             `json:"delete_count" minimum:"0" description:"For an ask held in a document's block, the document's count of deletes (the delete_count its text read answers) the reword was made at; absent is 0. A reword is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything."`
}

func (input EditAskInput) empty() bool {
	return input.Question == nil && input.Options == nil && input.Multiple == nil && input.Urgency == nil
}

func refuseTwoEdits(input askops.EditAskV2Input) error {
	handsOn, closes := input.AskedOf != nil, input.State != nil
	switch {
	case closes && (handsOn || input.Rewords()):
		return apicode.Refuse(apicode.InvalidAsk, "a PATCH of an ask that closes it (state) neither rewords it nor hands it on (asked_of); send them as separate requests")
	case closes && (input.WordsRevision != nil || input.DeleteCount != nil):
		return apicode.Refuse(apicode.InvalidAsk, "words_revision and delete_count go with a reword: a close (state) changes no words")
	case closes && *input.State != "resolved" && *input.State != "retracted":
		return apicode.RefuseInput("state", apicode.InvalidResolution, "state must be resolved or retracted, not %s", strconv.Quote(*input.State))
	case !closes && input.Reason != nil:
		return apicode.Refuse(apicode.InvalidAsk, "reason goes with state: it says why the ask is closed")
	case handsOn && input.Rewords():
		return apicode.Refuse(apicode.InvalidAsk, "a PATCH of an ask rewords it or hands it on (asked_of), not both; send them as two requests")
	case handsOn && input.WordsRevision != nil:
		return apicode.Refuse(apicode.InvalidAsk, "words_revision goes with a reword: a hand-on (asked_of) changes no words")
	}
	return nil
}

// Edit rewords an ask on /api/v1.
func (h *Routes) Edit(w http.ResponseWriter, r *http.Request) {
	var input EditAskInput
	if !h.decode(w, r, &input) {
		return
	}
	ask, err := h.reword(r, input, nil, nil)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, h.shaped(r, ask))
}

// EditV2 rewords an ask, hands it on or closes it, on /api/v2.
func (h *Routes) EditV2(r *http.Request, input askops.EditAskV2Input) (displaymodel.AskEditV2, error) {
	id, err := h.readableAsk(r)
	if err != nil {
		return displaymodel.AskEditV2{}, err
	}
	written := h.NewWritten(r)
	if err := refuseTwoEdits(input); err != nil {
		return displaymodel.AskEditV2{}, err
	}
	switch {
	case input.State != nil:
		var ask asks.Ask
		if ask, err = h.Asks.Reads.AskUnchecked(r.Context(), id); err == nil {
			err = h.putResolution(r, ask, ResolveAskStateInput{State: *input.State, Reason: textOf(input.Reason), Actor: input.Actor}, written)
		}
	case input.AskedOf != nil:
		var person model.Actor
		if person, err = h.Kit.Person(r); err == nil {
			err = h.handTo(r, person, id, *input.AskedOf, written.ReadBack)
		}
	default:
		_, err = h.reword(r, EditAskInput{
			Question: input.Question, Options: input.Options, Multiple: input.Multiple, Urgency: input.Urgency,
			Actor: input.Actor, DeleteCount: input.DeleteCount,
		}, input.WordsRevision, written.ReadBack)
	}
	if err != nil {
		return displaymodel.AskEditV2{}, err
	}
	row, err := written.Row(r)
	if err != nil {
		return displaymodel.AskEditV2{}, err
	}
	return displaymodel.AskEditV2{AskWriteV2: row, WordsRevision: strconv.Itoa(row.Revision)}, nil
}

func (h *Routes) reword(r *http.Request, input EditAskInput, wordsRevision *string, read asking.ReadBack) (asks.Ask, error) {
	if err := RefuseEmptyEdit(input); err != nil {
		return asks.Ask{}, err
	}
	editor := asking.Editor{}
	var err error
	if editor.Who, _, err = h.writerOrPerson(r, input.Actor); err != nil {
		return asks.Ask{}, err
	}
	id, err := pathAskID(r)
	if err != nil {
		return asks.Ask{}, err
	}
	edit, err := EditOf(input)
	if err != nil {
		return asks.Ask{}, err
	}
	edit.WordsRevision = wordsRevision
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return asks.Ask{}, err
	}
	editor.HoldsPerson = caller.Credential.Holds(model.ScopePerson)
	if caller.Credential.IsPerson() {
		person, err := h.personWithAgent(r, input.Actor)
		if err != nil {
			return asks.Ask{}, err
		}
		editor.AsPerson = &person
	}
	if err := h.mayRead(r); err != nil {
		return asks.Ask{}, err
	}
	reworded, err := h.Asks.Reword(r.Context(), id, edit, editor, read)
	if err != nil {
		return asks.Ask{}, err
	}
	ask, previous := reworded.Ask, reworded.Previous
	h.Kit.Wrote(r.Context(), ask.ID, texttrees.AskWrittenTexts(
		texttrees.AskWrittenTexts(nil, ask.Question, ask.Options), previous.Question, previous.Options), reworded.CommittedAt, reworded.Events...)
	return ask, nil
}

// RefuseEmptyEdit refuses a rewording that gives no words.
func RefuseEmptyEdit(input EditAskInput) error {
	if input.empty() {
		return apicode.RefuseInput("question", apicode.InvalidAsk, "ask edit requires at least one field")
	}
	return nil
}

// EditOf is the edit that a request makes of an ask's words, or why their form is refused.
func EditOf(input EditAskInput) (asking.Edit, error) {
	edit := asking.Edit{Multiple: input.Multiple, Deletes: input.DeleteCount}
	if input.Question != nil {
		edit.Question = new(pmdoc.LineFeeds(*input.Question))
		if err := asking.RefuseEmptyQuestion(*edit.Question); err != nil {
			return asking.Edit{}, err
		}
	}
	if input.Options != nil {
		options := linedOptions(*input.Options)
		if err := refuseOptions(options); err != nil {
			return asking.Edit{}, err
		}
		edit.Options = &options
	}
	if input.Urgency != nil {
		named, err := askUrgency(*input.Urgency)
		if err != nil {
			return asking.Edit{}, err
		}
		edit.Urgency = &named
	}
	return edit, nil
}

// AskAskedOfInput names the person whom an ask is handed to.
type AskAskedOfInput struct {
	AskedOf string `json:"asked_of" required:"true"`
}

// PutAskedOf hands an ask to another person on /api/v1.
func (h *Routes) PutAskedOf(w http.ResponseWriter, r *http.Request) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	var input AskAskedOfInput
	if !h.decode(w, r, &input) {
		return
	}
	var handed asks.Ask
	if err := h.handTo(r, person, id, input.AskedOf, readInto(&handed)); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, h.shaped(r, handed))
}

func (h *Routes) handTo(r *http.Request, person model.Actor, id, named string, read asking.ReadBack) error {
	if err := h.refusePersonPod(r, ToHandOn); err != nil {
		return err
	}
	if err := RefuseNobodyAsked(named); err != nil {
		return err
	}
	login, err := h.Kit.MayBeAsked(r.Context(), named, func() (string, error) { return h.Asks.Reads.ProjectUnchecked(r.Context(), id) })
	if err != nil {
		return err
	}
	if err := h.mayRead(r); err != nil {
		return err
	}
	written, err := h.Asks.HandTo(r.Context(), id, login, person, read)
	if err != nil {
		return h.unreadRefused(r.Context(), &named, err)
	}
	h.Kit.Wrote(r.Context(), id, nil, written.CommittedAt, written.Events...)
	return nil
}

// RefuseNobodyAsked refuses to hand an ask to a person whom the request does not name.
func RefuseNobodyAsked(named string) error {
	if named == "" {
		return apicode.Refuse(apicode.InvalidAsk, "asked_of must be a person's email")
	}
	return nil
}

func readInto(ask *asks.Ask) asking.ReadBack {
	return func(ctx context.Context, written *asks.Reads, id string) (err error) {
		*ask, err = written.AskUnchecked(ctx, id)
		return err
	}
}
