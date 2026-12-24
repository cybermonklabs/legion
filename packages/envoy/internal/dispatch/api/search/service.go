package search

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Dependencies struct {
	Store                 *store.Store
	EmbedderIdentity      func() string
	RequireAuthenticated  apiroute.RequireAuthenticated
	CallerViewer          func(*http.Request) (model.Viewer, error)
	WriteHandlerError     apiroute.WriteHandlerError
	WriteError            func(http.ResponseWriter, *http.Request, apicode.Code, string)
	Errorf                apiroute.Errorf
	WriteJSON             apiroute.WriteJSON
	OpenedHitInput        func(*http.Request) SearchOpenedHitInput
	Begin                 func(context.Context) (pgx.Tx, error)
}

type Service struct {
	deps Dependencies
}

func New(deps Dependencies) Service { return Service{deps: deps} }
