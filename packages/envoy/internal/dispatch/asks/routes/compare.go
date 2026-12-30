package routes

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// CompareAskInput is a question that a session is about to ask.
type CompareAskInput struct {
	ID string `json:"id" required:"true" description:"The comparison's id, a UUID that the caller makes. A start repeated with it starts nothing again."`
	AskInput
}

// StartComparison starts the comparison of a question with those that a person already answered. It
// refuses what the create of the question would refuse.
func (h *Routes) StartComparison(w http.ResponseWriter, r *http.Request, owner Owner, input CompareAskInput) {
	started, err := h.startComparison(r, owner, input)
	if err != nil {
		h.Kit.Refuse(w, r, comparisonRefusal(err))
		return
	}
	h.Kit.Answer(w, http.StatusCreated, started)
}

func (h *Routes) startComparison(r *http.Request, owner Owner, input CompareAskInput) (compare.Started, error) {
	if err := h.Kit.MayOpen(r, input.AskInput); err != nil {
		return compare.Started{}, err
	}
	id, valid := access.CanonicalID(input.ID)
	if !valid {
		return compare.Started{}, apicode.Refuse(apicode.InvalidAsk, "the id of a comparison must be a UUID")
	}
	ask, actor, err := h.newAsk(r, owner, input.AskInput)
	if err != nil {
		return compare.Started{}, err
	}
	if actor.Kind != "session" {
		return compare.Started{}, apicode.Refuse(apicode.SessionRequired, "a comparison belongs to the session that starts it: name yours in actor")
	}
	viewer, err := h.viewer(r)
	if err != nil {
		return compare.Started{}, err
	}
	return h.Asks.Compare(r.Context(), id, ask, actor, viewer, h.Kit.InBackground)
}

// ReadComparison answers how the comparison with the id stands, to the session that started it.
func (h *Routes) ReadComparison(w http.ResponseWriter, r *http.Request) {
	reading, err := h.readComparison(r)
	if err != nil {
		h.Kit.Refuse(w, r, comparisonRefusal(err))
		return
	}
	h.Kit.Answer(w, http.StatusOK, reading)
}

func (h *Routes) readComparison(r *http.Request) (compare.Reading, error) {
	session, err := h.Kit.ReadingSession(r)
	if err != nil {
		return compare.Reading{}, err
	}
	viewer, err := h.viewer(r)
	if err != nil {
		return compare.Reading{}, err
	}
	return h.Asks.Comparison(r.Context(), r.PathValue("id"), session, viewer)
}

func (h *Routes) compared(r *http.Request, input CreateAskInput) (asking.Compared, error) {
	compared := asking.Compared{ID: input.Comparison, Force: input.Force, Unread: input.Unread}
	if !compared.Named() {
		return compared, nil
	}
	var err error
	compared.Viewer, err = h.viewer(r)
	return compared, err
}

func (h *Routes) viewer(r *http.Request) (model.Viewer, error) {
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return model.Viewer{}, err
	}
	return h.Kit.Viewer(r.Context(), caller.Actor)
}

func comparisonRefusal(err error) error {
	if errors.Is(err, compare.ErrNotFound) {
		return apicode.Refuse(apicode.AskComparisonNotFound, "the session started no comparison with this id")
	}
	return err
}
