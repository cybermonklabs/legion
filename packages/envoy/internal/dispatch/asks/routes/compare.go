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

func (h *Routes) compare(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput) {
	accesslog.NoteDryRun(r.Context())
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

func (h *Routes) verdict(r *http.Request, owner Owner, input CreateAskInput, started time.Time) (compare.Verdict, error) {
	if err := h.Kit.MayOpen(r, input); err != nil {
		return compare.Verdict{}, err
	}
	ask, actor, err := h.newAsk(r, owner, input)
	if err != nil {
		return compare.Verdict{}, err
	}
	id, valid := access.CanonicalID(input.Comparison)
	if !valid {
		id = uuid.NewString()
	}
	return h.Asks.Compare(r.Context(), h.Kit.PostContext(), id, started, ask, actor, func(ctx context.Context) (model.Viewer, error) {
		caller, err := h.Kit.Caller(r)
		if err != nil {
			return model.Viewer{}, err
		}
		return h.Kit.Viewer(ctx, caller.Actor)
	})
}
