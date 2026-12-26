// Package api reads query keys in its handlers, each named by its route's parameters or not.
package api

import "net/http"

type server struct{}

type routeShape struct {
	Status    int
	Request   any
	Multipart bool
	Params    any
}

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
	bodyUpload
)

type requestBody struct {
	Kind bodyKind
	Type any
}

type routeDecl struct {
	Method   string
	Pattern  string
	Handler  func(*server, http.ResponseWriter, *http.Request)
	Recovery func(*server) recoveryRoute
	Shape    routeShape
}

type routeRow struct {
	Method   string
	Pattern  string
	Handler  http.HandlerFunc
	Recovery recoveryRoute
	Query    any
	Body     requestBody
	Shape    routeShape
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

type issueListQuery struct {
	Status string `query:"status"`
	Limit  int    `query:"limit,omitempty"`
	Hidden string `query:"-"`
}

type peopleQuery struct {
	Offset int    `query:"offset"`
	Name   string `query:"name"`
	Role   string `query:"role"`
}

type uploadInput struct {
	Actor        string `json:"actor"`
	Precondition string `json:"precondition,omitempty"`
}

type deliveryQuery struct {
	Kind  string `query:"kind"`
	State string `query:"state"`
	Color string `query:"color"`
	From  string `query:"from"`
}

type commentQuery struct {
	Thread string `query:"thread"`
}

// anyQuery holds a query struct as an interface, whose own type the reader cannot tell.
var anyQuery any = peopleQuery{}
