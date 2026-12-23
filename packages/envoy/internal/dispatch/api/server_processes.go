package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

type serverProcess struct {
	ID              string `json:"id"`
	Commit          string `json:"commit"`
	SchemaVersion   int    `json:"schema_version"`
	SchemaCreatable int    `json:"schema_creatable"`
}

type serverProcessesQuery struct {
	pageQuery
}

func (s *server) listServerProcesses(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	live, err := processes.Live(r.Context(), s.deps.Store.Pool)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := make([]serverProcess, len(live))
	for index, process := range live {
		items[index] = serverProcess{
			ID:              process.ID,
			Commit:          process.Commit,
			SchemaVersion:   process.SchemaVersion,
			SchemaCreatable: process.SchemaCreatable,
		}
	}
	WriteJSON(w, http.StatusOK, pageOf(items, v2Query[serverProcessesQuery](r).pageQuery))
}
