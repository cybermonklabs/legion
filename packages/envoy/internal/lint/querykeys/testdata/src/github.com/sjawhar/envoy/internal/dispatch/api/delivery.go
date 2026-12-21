package api

import (
	"net/http"
	"net/url"
)

// deliveryFacets and deliveryColorFacets are the facets the delivery read takes.
var (
	deliveryFacets      = []string{"kind", "state"}  // allowed: each named by its route's query struct
	deliveryColorFacets = []string{"color", "shade"} // want `^querykeys: delivery\.go reads the query key "shade"`
)

// listDelivery serves GET /api/v2/delivery.
func (s *server) listDelivery(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	for _, facet := range deliveryFacets {
		_ = query[facet]
	}
	for _, facet := range deliveryColorFacets {
		_ = query.Has(facet)
	}
	for _, side := range [2]string{"from", "to"} { // want `^querykeys: delivery\.go reads the query key "to"`
		_ = query.Get(side)
	}
	readFacet(query, "kind")
}

// readFacet reads a facet its caller names.
func readFacet(query url.Values, name string) {
	_ = query.Get(name) // allowed: querykeys.ReadsThroughAHelper pins it
	_ = query.Has(name) // allowed: querykeys.ReadsThroughAHelper pins it
}
