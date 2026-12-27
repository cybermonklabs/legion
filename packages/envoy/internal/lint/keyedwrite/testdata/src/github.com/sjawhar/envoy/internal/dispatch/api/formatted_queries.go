package api

import (
	"fmt"
	"net/http"
)

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/formatted-queries", Handler: (*server).formattedQueries})

func (s *server) formattedQueries(w http.ResponseWriter, r *http.Request) {
	formatted := "with picked as (select 1) " + fmt.Sprintf("update %s set seen = true", r.Host)
	_ = s.pool.Exec(r.Context(), formatted)
}
