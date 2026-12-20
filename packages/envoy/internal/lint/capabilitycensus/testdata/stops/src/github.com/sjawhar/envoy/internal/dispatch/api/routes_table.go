package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

type routeRow struct {
	Method   string
	Pattern  string
	Handler  http.HandlerFunc
	Versions routeVersions
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/stops/a", Handler: s.handleA, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/stops/b", Handler: s.handleB, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_a": {{Method: http.MethodPost, Pattern: "/api/v2/stops/a"}},
	"dispatch_b": {{Method: http.MethodPost, Pattern: "/api/v2/stops/b"}},
}
