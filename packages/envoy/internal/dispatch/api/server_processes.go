package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// server_processes.go serves the registry of live server processes (processes.Live) by the
// commit each process's binary was stamped with, so a check after a deploy can tell from the
// API alone whether every process that serves runs a build that holds a given commit.

// serverProcess is one live server process as GET /server-processes answers it: its instance id
// and the commit its binary was stamped with, "" for an unstamped build. It carries nothing else
// of the process's row: no signing key fingerprint and none of its fleet registrations.
type serverProcess struct {
	ID     string `json:"id"`
	Commit string `json:"commit"`
}

// serverProcessesQuery is GET /server-processes's query: a page of the live processes, which is
// read whole where the request names no limit.
type serverProcessesQuery struct {
	pageQuery
}

// listServerProcesses answers GET /server-processes: each live server process (processes.Live,
// judged on the database's clock), the earliest started first, by its id and its commit. It
// writes nothing.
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
		items[index] = serverProcess{ID: process.ID, Commit: process.Commit}
	}
	WriteJSON(w, http.StatusOK, pageOf(items, v2Query[serverProcessesQuery](r).pageQuery))
}
