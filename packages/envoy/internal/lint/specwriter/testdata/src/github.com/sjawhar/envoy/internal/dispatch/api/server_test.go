package api

import (
	"net/http"
	"testing"
)

// A route a test file declares, which writes a document and checks no writer, is no route of the
// table: a test file adds nothing to it.
var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/probes", Handler: (*server).probe}) // allowed: a test file adds nothing to the route table

func (s *server) probe(w http.ResponseWriter, r *http.Request) { _ = s.documents.ApplyOps("spec") }

func TestProbe(t *testing.T) {}
