// Package api declares its routes, its identifier boundaries and its lone-CR refusal helpers as
// the Dispatch server's package does.
package api

import "net/http"

type server struct{}

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
	bodyStateUnion
	bodyKindUnion
)

type requestBody struct {
	Kind bodyKind
	Type any
	Arms map[string]any
}

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeDecl struct {
	Method   string
	Pattern  string
	Handler  func(*server, http.ResponseWriter, *http.Request)
	TestHook bool
}

type routeRow struct {
	Method       string
	Pattern      string
	Handler      http.HandlerFunc
	Versions     routeVersions
	OfINFRA979   bool
	Body         requestBody
	NoRequestKey bool
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return row != nil }
