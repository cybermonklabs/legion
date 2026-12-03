package api

import (
	"net/http"
	"testing"
)

// A route a test file declares, whose handler reads the raw query, is no route of the table, and
// its handler no function of the program: a test file adds nothing to either.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/probe", Handler: s.probe}
})

func (s *server) probe(w http.ResponseWriter, r *http.Request) {
	_ = r.URL.Query() // allowed: a test file adds nothing to the program
}

func TestProbe(t *testing.T) {}
