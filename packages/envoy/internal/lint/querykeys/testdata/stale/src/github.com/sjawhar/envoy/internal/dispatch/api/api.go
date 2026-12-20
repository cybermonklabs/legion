// Package api has lost artifacts.go, so its pinned read is gone. // want +1 `^querykeys: querykeys\.ReadsThroughAHelper pins 1 reads "artifacts\.go: FormValue\(field\)", and the walk finds 0: a read it now resolves, or one that is gone, leaves its entry naming nothing, so drop it$`
package api

import "net/http"

type server struct{}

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
