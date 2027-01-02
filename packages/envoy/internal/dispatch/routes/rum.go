package routes

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const rumForwardPath = "/api/v2/rum/forward"

type RUMConfig struct {
	ApplicationID string  `json:"applicationId"`
	ClientToken   string  `json:"clientToken"`
	Site          string  `json:"site"`
	Env           string  `json:"env"`
	IntakeOrigin  url.URL `json:"-"`
}

func (r *router) forwardRUM(w http.ResponseWriter, req *http.Request) {
	if _, ok := r.login(w, req); !ok {
		return
	}
	batch, err := platform.ReadRUMBatch(req, r.ctx.apiDeps.RUMIntake)
	if err != nil {
		refuseRUM(w, req, err)
		return
	}
	ctx := context.WithoutCancel(req.Context())
	if _, ok := r.login(w, req.WithContext(ctx)); !ok {
		return
	}
	status, err := batch.Forward(ctx)
	if err != nil {
		refuseRUM(w, req, err)
		return
	}
	w.WriteHeader(status)
}

func refuseRUM(w http.ResponseWriter, req *http.Request, err error) {
	refused, ok := errors.AsType[*apicode.Refused](err)
	if !ok {
		refused = apicode.Refuse(apicode.RUMIntakeUnavailable, "could not reach RUM intake")
	}
	form := routing.FormOfPath(req)
	if refused.StatusOverride != 0 {
		apirefusal.WriteAt(w, req, form, refused.Code, refused.StatusOverride, refused.Message)
		return
	}
	apirefusal.Write(w, req, form, refused.Code, refused.Message)
}
