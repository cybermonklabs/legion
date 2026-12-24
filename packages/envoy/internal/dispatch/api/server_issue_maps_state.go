package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/issuemap"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type serverIssueMapsState struct {
	issueMap *issuemap.Service
}

var _ = declareRow(func(s *server) routeRow {
	return bindDomainRow(issuemap.Route(s.issueMap.Get))
})

func (s *server) newIssueMap(walkLimit int) *issuemap.Service {
	var pool *store.Pool
	if s.deps.Store != nil {
		pool = s.deps.Store.Pool
	}
	return issuemap.New(issuemap.Deps{
		Pool:                 pool,
		WalkLimit:            walkLimit,
		RequireAuthenticated: s.requireAuthenticated,
		WriteHandlerError:    s.writeHandlerError,
		WriteJSON:            WriteJSON,
		RefusalPair:          refusalPair,
		Errorf: func(code apicode.Code, format string, args ...any) error {
			return errorf(code, format, args...)
		},
		ResolveClaim: func(key string, actor []byte, at *time.Time) (*model.IssueClaim, error) {
			claim := claimScan{actor: actor, at: at}
			return claim.resolve(key)
		},
	})
}
