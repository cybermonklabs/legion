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
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type comparisonKit interface {
	MayOpen(ctx context.Context, sender Sender, owner asking.Owner, input CreateAskInput) error
	ViewerNow(r *http.Request) (now model.Viewer, refusal, err error)
	PostContext() context.Context
}

// ViewerNow asks, once the model of a comparison has answered, whether its caller's credential still stands,
// and reads afresh what they may see. refusal is what the request answers where the credential has ended, or
// where the caller no longer sees the ask's issue or document.
type ViewerNow func(ctx context.Context) (now model.Viewer, refusal, err error)

func (h *Routes) compare(w http.ResponseWriter, r *http.Request, owner Owner, input CreateAskInput) {
	started := h.Clock.Now()
	sender, session, err := h.sender(r, input.Actor)
	if err == nil {
		err = h.MayOpen(r.Context(), sender, owner, input)
	}
	if err == nil {
		err = h.Kit.ChargeWriter(r, session, input.Actor)
	}
	var verdict compare.Verdict
	if err == nil {
		verdict, err = h.Compare(r.Context(), sender, owner, input, started, func(ctx context.Context) (model.Viewer, error, error) {
			return h.Kit.ViewerNow(r.WithContext(ctx))
		})
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusOK, verdict)
}

// MayOpen refuses, before its comparison, an ask that Open would refuse.
func (h *Routes) MayOpen(ctx context.Context, sender Sender, owner Owner, input CreateAskInput) error {
	if err := h.Kit.MayOpen(ctx, sender, owner.Owner, input); err != nil {
		return h.unreadRefused(ctx, input.AskedOf, err)
	}
	return nil
}

// Compare compares the question of input with those that a person already answered, and opens nothing.
// started is when the request began.
func (h *Routes) Compare(ctx context.Context, sender Sender, owner Owner, input CreateAskInput, started time.Time, viewerNow ViewerNow) (compare.Verdict, error) {
	verdict, err := h.verdict(ctx, sender, owner, input, started, viewerNow)
	accesslog.NoteComparison(ctx, verdict.Waited.Attrs())
	if errors.Is(err, compare.ErrStopped) {
		err = apicode.Refuse(apicode.ShuttingDown, "the server is shutting down")
	}
	return verdict, err
}

func (h *Routes) verdict(ctx context.Context, sender Sender, owner Owner, input CreateAskInput, started time.Time, viewerNow ViewerNow) (compare.Verdict, error) {
	ask, err := h.newAsk(ctx, sender, owner, input)
	if err != nil {
		return compare.Verdict{}, err
	}
	id, valid := access.CanonicalID(input.Comparison)
	if !valid {
		id = uuid.NewString()
	}
	viewer, err := h.Kit.Viewer(ctx, sender.Caller)
	if err != nil {
		return compare.Verdict{}, err
	}
	return h.Asks.Compare(ctx, h.Kit.PostContext(), id, started, ask, sender.Writer, viewer, viewerNow)
}
