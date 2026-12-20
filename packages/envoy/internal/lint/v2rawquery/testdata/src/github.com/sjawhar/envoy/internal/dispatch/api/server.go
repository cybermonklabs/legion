package api

import "net/http"

type server struct {
	decoder *v2Decoder
}

type v2Decoder struct{}

// readQuery is the decoder, which the rows' census lists as a reader.
func (d *v2Decoder) readQuery(r *http.Request) string {
	return r.URL.RawQuery // allowed: the census lists the decoder as a reader
}

// listIssues is a /api/v1 handler.
func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {
	_ = r.URL.Query().Get("status") // allowed: a /api/v1 handler reads the raw query
	shared(r)
	w.WriteHeader(http.StatusOK)
}

// setClock is a test hook's handler.
func (s *server) setClock(w http.ResponseWriter, r *http.Request) {
	_ = r.FormValue("at") // allowed: a test hook's handler is no /api/v2 handler
}

// listMarks is the handler of a row of the INFRA-979 tree.
func (s *server) listMarks(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm() // allowed: a row of the INFRA-979 tree is no route the rules of /api/v2 bind
}

// getRouteIndexV2 is GET /api/v2's handler.
func (s *server) getRouteIndexV2(w http.ResponseWriter, r *http.Request) {
	_ = s.decoder.readQuery(r)
	_ = pageSize(r)
	s.each(func() { _ = r.Form })
	w.WriteHeader(http.StatusOK)
}

// listUsersV2 holds the plant: a /api/v2 handler that reads the raw query.
func (s *server) listUsersV2(w http.ResponseWriter, r *http.Request) {
	_ = r.URL.Query().Get("x")
	shared(r)
}

func pageSize(r *http.Request) string { return r.FormValue("page") }

func (s *server) each(visit func()) { visit() }

// shared is reached by a /api/v1 handler and by a /api/v2 one.
func shared(r *http.Request) { _ = r.URL.RawQuery }

// stray is reached by no handler.
func stray(r *http.Request) string { return r.URL.Query().Get("q") }

// successorWriter is a writer only a /api/v1 chain builds.
type successorWriter struct {
	http.ResponseWriter
	request *http.Request
}

func (w *successorWriter) WriteHeader(status int) {
	_ = w.request.URL.Query() // allowed: the walk from a /api/v2 handler does not enter a writer only a /api/v1 chain builds
	w.ResponseWriter.WriteHeader(status)
}

// linkSuccessor wraps a /api/v1 route's chain in the writer.
func linkSuccessor(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(&successorWriter{ResponseWriter: w, request: r}, r)
	}
}
