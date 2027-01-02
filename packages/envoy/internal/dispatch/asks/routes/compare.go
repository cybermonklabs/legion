package routes

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type comparisonKit interface {
	MayOpen(r *http.Request, input CreateAskInput) error
	ViewerNow(r *http.Request) (now model.Viewer, refusal, err error)
	PostContext() context.Context
}

// compare is the dry run of a create: it checks the ask and the image uploads it plans as the create
// and the uploads would, and only an ask that passes every check is compared with the answered ones,
// so a refused ask leaves no record of a comparison.
func (h *Routes) compare(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskV2Input) {
	verdict, err := h.verdict(r, owner, input, h.Clock.Now())
	accesslog.NoteComparison(r.Context(), verdict.Waited.Attrs())
	if errors.Is(err, compare.ErrStopped) {
		err = apicode.Refuse(apicode.ShuttingDown, "the server is shutting down")
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, verdict)
}

func (h *Routes) verdict(r *http.Request, owner Owner, input CreateAskV2Input, started time.Time) (compare.Verdict, error) {
	opening, err := h.plannedOpening(r, owner, input)
	if err != nil {
		return compare.Verdict{}, err
	}
	if err := h.Kit.MayOpen(r, opening); err != nil {
		return compare.Verdict{}, h.unreadRefused(r.Context(), opening.AskedOf, err)
	}
	ask, actor, err := h.newAsk(r, owner, opening)
	if err != nil {
		return compare.Verdict{}, err
	}
	// The checks that opening makes and MayOpen leaves out: the anchor as the document reads it, and
	// the people the question names.
	if err := h.Kit.PreflightOpen(r.Context(), ask, actor); err != nil {
		return compare.Verdict{}, h.unreadRefused(r.Context(), opening.AskedOf, err)
	}
	id, valid := access.CanonicalID(opening.Comparison)
	if !valid {
		id = uuid.NewString()
	}
	caller, err := h.Kit.Caller(r)
	if err != nil {
		return compare.Verdict{}, err
	}
	viewer, err := h.Kit.Viewer(r.Context(), caller.Actor)
	if err != nil {
		return compare.Verdict{}, err
	}
	return h.Asks.Compare(r.Context(), h.Kit.PostContext(), id, started, ask, actor, viewer, func(ctx context.Context) (now model.Viewer, refusal, err error) {
		return h.Kit.ViewerNow(r.WithContext(ctx))
	})
}
