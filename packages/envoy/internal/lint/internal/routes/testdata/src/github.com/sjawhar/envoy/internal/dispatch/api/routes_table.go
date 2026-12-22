// Package api declares its routes as the Dispatch server's package does: a route file per route,
// each holding one declareRoute or one declareRow.
package api

import "net/http"

type server struct{}

type routeScopeSet []string

const scopePerson = "person"

var v2PersonScope = routeScopeSet{scopePerson}

type routeShape struct {
	Status    int
	Response  any
	Request   any
	Multipart bool
	Params    any
}

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
	bodyUpload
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
	scopeProject    writeScope = "project"
	scopeDeployment writeScope = "deployment"
)

type keyedReplay func(w http.ResponseWriter, r *http.Request, stored []byte)

type routeDecl struct {
	Method      string
	Pattern     string
	Description string
	Handler     func(*server, http.ResponseWriter, *http.Request)
	TestHook    bool
	OAuthScopes routeScopeSet
	Shape       routeShape
	WriteClass  writeScope
}

type routeRow struct {
	Method      string
	Pattern     string
	Description string
	Handler     http.HandlerFunc
	Versions    routeVersions
	OfINFRA979  bool
	OAuthScopes routeScopeSet
	Query       any
	Body        requestBody
	Shape       routeShape
	// NoRequestKey keeps register from keying the row.
	NoRequestKey bool
	Scope        writeScope
	Replay       keyedReplay
	RaisesFence  bool
	Novel        bool // want `^\Qprobe: unknown declaration: routeRow's field Novel is one the route reader neither reads nor names in routes.Unmodelled\E`
}

var routeRegistry []routeDecl

func declareRoute(route routeDecl) routeDecl {
	routeRegistry = append(routeRegistry, route)
	return route
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

// declared is a declaration held in a variable, which a call then declares.
var declared = routeDecl{Method: http.MethodGet, Pattern: "/api/v1/held", Handler: (*server).listUsers}

var _ = declareRoute(declared) // want `^\Qprobe: unknown declaration: a declaration whose argument the reader cannot read; the reader knows a route as\E`

// register declares a route when it runs, which is no declaration the reader knows.
func register() {
	declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/late", Handler: (*server).listUsers}) // want `^\Qprobe: unknown declaration: a call of declareRoute that is no package-level variable's value\E`
}
