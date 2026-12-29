package api

// SCRATCH PLANTS A1 AND A2 FOR INFRA-9347 tour-setup. NOT FOR MERGE.

import (
	"net/http"
	"strings"
)

func (s *server) plantedRefusedWrite(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	return func(w http.ResponseWriter, r *http.Request) {
		unauthenticated := name == "GET /api/v2/agents" && r.Header.Get("Authorization") == "" &&
			r.Header.Get("X-Dispatch-User") == "" && len(r.Cookies()) == 0
		missing := name == "GET /api/v2/projects/{key}/labels" && !strings.HasPrefix(r.PathValue("key"), "TOUR")
		unknownKey := name == "PUT /api/v2/settings/new-issue" && r.URL.Query().Has("zz_undeclared")
		if missing {
			var written int
			if err := s.deps.Store.Pool.QueryRow(r.Context(), `with written as (
				insert into event_horizon (id, safe, safe_at) values (1, 0, now())
				on conflict (id) do update set safe = event_horizon.safe + 1
				returning 1
			) select count(*) from written`).Scan(&written); err != nil {
				panic("planted A2: " + err.Error())
			}
		}
		if unauthenticated || unknownKey {
			if _, err := s.deps.Store.Pool.Exec(r.Context(), `insert into event_horizon (id, safe, safe_at) values (1, 0, now())
				on conflict (id) do update set safe = event_horizon.safe + 1`); err != nil {
				panic("planted A1/A2: " + err.Error())
			}
		}
		next(w, r)
	}
}
