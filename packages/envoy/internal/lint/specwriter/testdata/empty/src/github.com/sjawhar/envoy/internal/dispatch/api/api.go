// Package api declares no route, so the rule would pass by seeing nothing.
package api

import "net/http"

type server struct{}

func refuseSpecWriter() error { return nil }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }
