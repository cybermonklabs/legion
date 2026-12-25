package api

import "net/http"

// routeLayer is one layer a route's handler runs inside: whether it applies to a route, the
// wrapper routeLayers puts around the handler, and the judge judgeStep runs in its place.
type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, string) error
}

// routeLayerTable is built by a call, not written as a literal.
var routeLayerTable = layerRows()

func layerRows() []routeLayer { return nil }
