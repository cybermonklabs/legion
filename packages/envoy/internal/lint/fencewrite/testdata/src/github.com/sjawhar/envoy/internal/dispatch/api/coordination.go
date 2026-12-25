package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func (s *server) postCoordination(w http.ResponseWriter, r *http.Request) {
	hold := duty.TryHold(context.Background(), s.pool)
	hold.Renew(context.Background())
	hold.Release(context.Background())
	hold.Lapse(context.Background())
	hold.SetToken(r.Context())
	_ = s.pool.Exec(r.Context(), "insert into going_requests (id) values ('business-write')")
}
