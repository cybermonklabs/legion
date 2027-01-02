package routes

import (
	"context"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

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

// EditAskV2Input rewords an ask, or hands it to another person.
type EditAskV2Input struct {
	EditAskInput
	AskedOf       *string `json:"asked_of"`
	WordsRevision *string `json:"words_revision" description:"The revision of the ask's words that the reword was made over, as the conversation tree read's words_revision or the answer of the last reword gave it. A reword that names another one than the ask has now is refused 409 NODE_CHANGED and stores nothing; one that names none is written over whatever the ask holds. A hand-on takes none."`
}

// RefuseTwoEdits refuses a request that both rewords an ask and hands it on, and one that hands it
// on over a revision of its words.
func RefuseTwoEdits(input EditAskV2Input) error {
	switch {
	case input.AskedOf == nil:
		return nil
	case !input.empty():
		return apicode.Refuse(apicode.InvalidAsk, "a PATCH of an ask rewords it or hands it on (asked_of), not both; send them as two requests")
	case input.WordsRevision != nil:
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
	edited := h.shapedOutcome(w, r)
	if h.reword(w, r, input, nil, edited.handOver) {
		edited.send()
	}
}

// EditV2 rewords an ask or hands it on, on /api/v2.
func (h *Routes) EditV2(w http.ResponseWriter, r *http.Request, input EditAskV2Input) {
	id, ok := h.readableAsk(w, r)
	if !ok {
		return
	}
	if err := RefuseTwoEdits(input); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	var position model.AnchorPosition
	ask, err := h.Asks.Reads.AskUnchecked(r.Context(), id)
	if err == nil {
		position, err = h.Asks.PositionOf(r.Context(), ask.Anchor, "", false)
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	edited := &outcome{routes: h, w: w, r: r, status: http.StatusOK, shape: func(ctx context.Context, _ pgx.Tx, reads *asks.Reads, written asking.Written) (any, error) {
		written.Position = position
		row, err := h.WrittenV2(ctx, r, reads, written)
		return displaymodel.AskEditV2{AskWriteV2: row, WordsRevision: strconv.Itoa(row.Revision)}, err
	}}
	switch {
	case input.AskedOf != nil:
		person, ok := h.personWithCredential(w, r)
		if !ok {
			return
		}
		if !h.handTo(w, r, person, id, *input.AskedOf, edited.handOver) {
			return
		}
	default:
		if !h.reword(w, r, input.EditAskInput, input.WordsRevision, edited.handOver) {
			return
		}
	}
	edited.send()
}

func (h *Routes) reword(w http.ResponseWriter, r *http.Request, input EditAskInput, wordsRevision *string, last asking.LastStep) bool {
	if err := RefuseEmptyEdit(input); err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	editor := asking.Editor{}
	var ok bool
	if editor.Who, _, ok = h.writerOrPerson(w, r, input.Actor); !ok {
		return false
	}
	id, ok := h.askID(w, r)
	if !ok {
		return false
	}
	edit, err := EditOf(input)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	edit.WordsRevision = wordsRevision
	caller, ok := h.caller(w, r)
	if !ok {
		return false
	}
	editor.HoldsPerson = caller.Credential.Holds(model.ScopePerson)
	if caller.Credential.IsPerson() {
		person, ok := h.personWithAgent(w, r, input.Actor)
		if !ok {
			return false
		}
		editor.AsPerson = &person
	}
	if !h.mayRead(w, r) {
		return false
	}
	reworded, err := h.Asks.Reword(r.Context(), id, edit, editor, last)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	ask, previous := reworded.Ask, reworded.Previous
	h.Kit.Wrote(r.Context(), ask.ID, texttrees.AskWrittenTexts(
		texttrees.AskWrittenTexts(nil, ask.Question, ask.Options), previous.Question, previous.Options), reworded.CommittedAt, reworded.Events...)
	return true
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
	handed := &outcome{routes: h, w: w, r: r, status: http.StatusOK, shape: func(ctx context.Context, _ pgx.Tx, reads *asks.Reads, written asking.Written) (any, error) {
		ask, err := reads.AskUnchecked(ctx, written.Ask.ID)
		return h.shaped(r, ask), err
	}}
	if h.handTo(w, r, person, id, input.AskedOf, handed.handOver) {
		handed.send()
	}
}

func (h *Routes) handTo(w http.ResponseWriter, r *http.Request, person model.Actor, id, named string, last asking.LastStep) bool {
	if h.refusePersonPod(w, r, ToHandOn) {
		return false
	}
	if err := RefuseNobodyAsked(named); err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	login, err := h.Kit.MayBeAsked(r.Context(), named, func() (string, error) { return h.Asks.Reads.ProjectUnchecked(r.Context(), id) })
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	if !h.mayRead(w, r) {
		return false
	}
	written, err := h.Asks.HandTo(r.Context(), id, login, person, last)
	if err != nil {
		h.Kit.Refuse(w, r, h.unreadRefused(r.Context(), &named, err))
		return false
	}
	h.Kit.Wrote(r.Context(), id, nil, written.CommittedAt, written.Events...)
	return true
}

// RefuseNobodyAsked refuses to hand an ask to a person whom the request does not name.
func RefuseNobodyAsked(named string) error {
	if named == "" {
		return apicode.Refuse(apicode.InvalidAsk, "asked_of must be a person's email")
	}
	return nil
}
