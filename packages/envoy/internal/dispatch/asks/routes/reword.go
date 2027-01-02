package routes

import (
	"context"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// EditAskChange is the change an edit of an ask makes to its words. A field that is nil stays.
type EditAskChange struct {
	Question         *string            `json:"question" description:"New wording. When authored_question is supplied, question carries the rendered text for older servers."`
	AuthoredQuestion *string            `json:"authored_question,omitempty" description:"New authored wording when question carries the rendered text for older servers."`
	Ref              *string            `json:"ref,omitempty" description:"Omit to keep the attached reference, send a Dispatch reference to replace it, or send an empty string to clear it. For a block-backed ask, edit the document."`
	Pictures         *[]AskPictureInput `json:"pictures,omitempty" description:"Omit to keep the ask's pictures. Send images uploaded before the edit, each named by its artifact version reference, to make them the ask's pictures, in order, after its wording and its reference; an empty list removes them. A picture the wording already shows is not shown again. Without question, the wording is the current one without its pictures. For a block-backed ask, edit the document."`
	Options          *[]model.AskOption `json:"options"`
	Multiple         *bool              `json:"multiple"`
	Urgency          *string            `json:"urgency" closedset:"urgency"`
	Actor            *model.Actor       `json:"actor"`
}

func (input EditAskChange) empty() bool {
	return input.Question == nil && input.AuthoredQuestion == nil && input.Ref == nil && input.Pictures == nil &&
		input.Options == nil && input.Multiple == nil && input.Urgency == nil
}

// EditAskInput is what a change of an ask's words gives: the change, and for an ask a document's
// block holds, the document's count of deletes the change was made at.
type EditAskInput struct {
	EditAskChange
	DeleteCount *int64 `json:"delete_count" minimum:"0" description:"For an ask held in a document's block, the document's count of deletes (the delete_count its text read answers) the reword was made at; absent is 0. A reword is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything."`
}

// EditAskV2Input rewords an ask, or hands it to another person.
type EditAskV2Input struct {
	EditAskInput
	AskedOf       *string            `json:"asked_of"`
	WordsRevision *string            `json:"words_revision" description:"The revision of the ask's words that the reword was made over, as the conversation tree read's words_revision or the answer of the last reword gave it. A reword that names another one than the ask has now is refused 409 NODE_CHANGED and stores nothing; one that names none is written over whatever the ask holds. A hand-on takes none."`
	Uploads       []AskPictureUpload `json:"uploads,omitempty" description:"Images to upload before the edit, for a dry run (the query dry_run=true): each one more picture after pictures, in order; without pictures, the uploads alone are the ask's pictures from now on. Dispatch gives each upload the address its upload would get once the earlier ones are stored. A write that names any upload here is 400 INVALID_ASK."`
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
	ask, ok := h.reword(w, r, input, nil, nil)
	if !ok {
		return
	}
	h.Kit.Answer(w, http.StatusOK, h.shaped(r, ask))
}

// dryRunEdit goes through the steps of EditV2 in its order, and stops before each write. The count
// of deletes and the revision of the words that the edit was made over are the write's to check as
// it writes, so a dry run does not check them.
func (h *Routes) dryRunEdit(r *http.Request, id string, input EditAskV2Input) error {
	edit := EditAskV2Input{EditAskInput: EditAskInput{EditAskChange: input.EditAskChange}, AskedOf: input.AskedOf, WordsRevision: input.WordsRevision}
	if len(input.Uploads) > 0 && edit.Pictures == nil {
		edit.Pictures = &[]AskPictureInput{}
	}
	if err := RefuseTwoEdits(edit); err != nil {
		return err
	}
	if edit.AskedOf != nil {
		return h.dryRunHandOn(r, id, *edit.AskedOf)
	}
	if err := RefuseEmptyEdit(edit.EditAskInput); err != nil {
		return err
	}
	// The writer is the PATCH's (writerOrPerson), without its charge: the dry run writes nothing.
	who, _, err := h.Kit.WriterOrPerson(r, edit.Actor)
	if err != nil {
		return err
	}
	if _, err := EditOf(edit.EditAskInput); err != nil {
		return err
	}
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return err
	}
	editor := asking.Editor{Who: who, HoldsPerson: caller.Credential.Holds(model.ScopePerson)}
	if caller.Credential.IsPerson() {
		person, err := h.Kit.Person(r)
		if err != nil {
			return err
		}
		person.Credential = nil
		acting, _, err := apiform.ActingSession(r.Context(), person, edit.Actor, h.Kit.MayNameSession)
		if err != nil {
			return err
		}
		editor.AsPerson = &acting
	}
	return h.Kit.PreflightReword(r.Context(), id, edit.EditAskInput, editor, input.Uploads)
}

func (h *Routes) dryRunHandOn(r *http.Request, id, named string) error {
	if _, err := h.Kit.Person(r); err != nil {
		return err
	}
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return err
	}
	if err := RefusePersonPod(caller.Credential, ToHandOn); err != nil {
		return err
	}
	if err := RefuseNobodyAsked(named); err != nil {
		return err
	}
	login, err := h.Kit.MayBeAsked(r.Context(), named, func() (string, error) { return h.Asks.Reads.ProjectUnchecked(r.Context(), id) })
	if err != nil {
		return err
	}
	return h.unreadRefused(r.Context(), &named, h.Kit.PreflightHandOn(r.Context(), id, login))
}

// EditV2 rewords an ask or hands it on, on /api/v2. With the query dry_run=true it checks the edit
// and the image uploads it plans as the write and the uploads would, answers 204 when every check
// passes, and stores nothing.
func (h *Routes) EditV2(w http.ResponseWriter, r *http.Request, input EditAskV2Input, query AskWriteQuery) {
	id, ok := h.readableAsk(w, r)
	if !ok {
		return
	}
	if query.DryRun {
		if err := h.dryRunEdit(r, id, input); err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := refuseUploadsToWrite(input.Uploads); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	written := h.NewWritten(r)
	if err := RefuseTwoEdits(input); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	switch {
	case input.AskedOf != nil:
		person, ok := h.personWithCredential(w, r)
		if !ok {
			return
		}
		if !h.handTo(w, r, person, id, *input.AskedOf, written.ReadBack) {
			return
		}
	default:
		if _, ok := h.reword(w, r, input.EditAskInput, input.WordsRevision, written.ReadBack); !ok {
			return
		}
	}
	row, err := written.Row(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, displaymodel.AskEditV2{AskWriteV2: row, WordsRevision: strconv.Itoa(row.Revision)})
}

func (h *Routes) reword(w http.ResponseWriter, r *http.Request, input EditAskInput, wordsRevision *string, read asking.ReadBack) (asks.Ask, bool) {
	if err := RefuseEmptyEdit(input); err != nil {
		h.Kit.Refuse(w, r, err)
		return asks.Ask{}, false
	}
	editor := asking.Editor{}
	var ok bool
	if editor.Who, _, ok = h.writerOrPerson(w, r, input.Actor); !ok {
		return asks.Ask{}, false
	}
	id, ok := h.askID(w, r)
	if !ok {
		return asks.Ask{}, false
	}
	edit, err := EditOf(input)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return asks.Ask{}, false
	}
	edit.WordsRevision = wordsRevision
	caller, ok := h.caller(w, r)
	if !ok {
		return asks.Ask{}, false
	}
	editor.HoldsPerson = caller.Credential.Holds(model.ScopePerson)
	if caller.Credential.IsPerson() {
		person, ok := h.personWithAgent(w, r, input.Actor)
		if !ok {
			return asks.Ask{}, false
		}
		editor.AsPerson = &person
	}
	if !h.mayRead(w, r) {
		return asks.Ask{}, false
	}
	reworded, err := h.Asks.Reword(r.Context(), id, edit, editor, read)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return asks.Ask{}, false
	}
	ask, previous := reworded.Ask, reworded.Previous
	h.Kit.Wrote(r.Context(), ask.ID, texttrees.AskWrittenTexts(
		texttrees.AskWrittenTexts(nil, ask.Question, ask.Options), previous.Question, previous.Options), reworded.CommittedAt, reworded.Events...)
	return ask, true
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
	if input.Ref != nil {
		if err := refuseAskRef(*input.Ref); err != nil {
			return asking.Edit{}, err
		}
		edit.Ref = input.Ref
	}
	question := input.Question
	if input.AuthoredQuestion != nil {
		question = input.AuthoredQuestion
	}
	if question != nil {
		edit.Question = new(pmdoc.LineFeeds(*question))
		if err := asking.RefuseEmptyQuestion(*edit.Question); err != nil {
			return asking.Edit{}, err
		}
	}
	if input.Pictures != nil {
		lines, err := askPictureLines(*input.Pictures)
		if err != nil {
			return asking.Edit{}, err
		}
		edit.Pictures = &lines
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
	if !h.handTo(w, r, person, id, input.AskedOf, readInto(&handed)) {
		return
	}
	h.Kit.Answer(w, http.StatusOK, h.shaped(r, handed))
}

func (h *Routes) handTo(w http.ResponseWriter, r *http.Request, person model.Actor, id, named string, read asking.ReadBack) bool {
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
	written, err := h.Asks.HandTo(r.Context(), id, login, person, read)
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

func readInto(ask *asks.Ask) asking.ReadBack {
	return func(ctx context.Context, written *asks.Reads, id string) (err error) {
		*ask, err = written.AskUnchecked(ctx, id)
		return err
	}
}
