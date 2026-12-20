// Package api declares its routes, its identifier boundaries, its lone-CR refusal helpers and its
// project check's resolvers as the Dispatch server's package does.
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

type writeScope string

const (
	scopeProject writeScope = "project"
	scopeSession writeScope = "session"
)

type projectPath int

const (
	projectPathNone projectPath = iota
	projectPathProject
	projectPathItem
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
	Scope        writeScope
	ProjectOf    projectPath
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return row != nil }
