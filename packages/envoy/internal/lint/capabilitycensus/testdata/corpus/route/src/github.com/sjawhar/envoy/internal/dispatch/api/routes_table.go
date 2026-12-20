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
	return routeRow{Method: http.MethodPost, Pattern: "/route/plain", Handler: s.handlePlain, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/route/unnamed", Handler: s.handleUnnamed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/route/named", Handler: s.handleNamed, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_route_plain":   {{Method: http.MethodPost, Pattern: "/api/v2/route/plain"}},
	"dispatch_route_unnamed": {{Method: http.MethodPost, Pattern: "/api/v2/route/unnamed"}},
	"dispatch_route_named":   {{Method: http.MethodPost, Pattern: "/api/v2/route/named"}},
}
