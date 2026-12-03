package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type server struct {
	documents docs.API
	service   *docs.Service
}

// refuseSpecWriter is the check of a spec's writer.
func refuseSpecWriter() error { return nil }

// writeUnchecked writes a document in a function literal it hands a call, and checks no writer.
func (s *server) writeUnchecked(w http.ResponseWriter, r *http.Request) {
	s.inTransaction(func() error { return s.documents.ApplyOps("spec") })
}

// writeThroughDocs writes through a plain function of docs.
func (s *server) writeThroughDocs(w http.ResponseWriter, r *http.Request) {
	_ = docs.WriteText(s.documents, "spec")
}

// writeChecked checks its writer under a condition, then writes.
func (s *server) writeChecked(w http.ResponseWriter, r *http.Request) {
	if s.checkWriter() != nil { // allowed: the path calls the check, under a condition the route's own tests hold
		return
	}
	s.writeUnchecked(w, r)
}

func (s *server) checkWriter() error { return refuseSpecWriter() }

func (s *server) inTransaction(write func() error) { _ = write() }

func (s *server) read(w http.ResponseWriter, r *http.Request) {} // allowed: a route that writes no document

// getRouteIndexV2 holds the plant of the deleted rule: GET /api/v2's handler rebuilds a document
// through the service itself.
func (s *server) getRouteIndexV2(w http.ResponseWriter, r *http.Request) {
	_ = s.service.RebuildDocument("spec")
}

// publish calls a method of docs, which the walk does not enter.
func (s *server) publish(w http.ResponseWriter, r *http.Request) {
	_ = s.service.Publish("spec")
}
