// Package api declares its routes as the Dispatch server's package does: a route file per route,
// each holding one declareRoute or one declareRow.
package api

import "net/http"

type server struct{}

// callerRule is who may call a route, which the router's caller gate holds before the handler.
type callerRule struct {
	Kind    callerKind
	Refusal string
	Record  string
}

type callerKind int

const (
	callerUndeclared callerKind = iota
	callerSignedIn
	callerPerson
)

// sightClass is what a caller that does not see a row the route reads reaches.
type sightClass int

const (
	sightUndeclared sightClass = iota
	sightPath
)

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

type routeDecl struct {
	Method      string
	Pattern     string
	Sight       sightClass
	Description string
	Handler     func(*server, http.ResponseWriter, *http.Request)
	Caller      callerRule
	TestHook    bool
	Shape       routeShape
}

type routeRow struct {
	Method      string
	Pattern     string
	Caller      callerRule
	Sight       sightClass
	Description string
	Handler     http.HandlerFunc
	Versions    routeVersions
	OfINFRA979  bool
	Query       any
	Body        requestBody
	Shape       routeShape
	// NoRequestKey keeps register from keying the row.
	NoRequestKey bool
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
