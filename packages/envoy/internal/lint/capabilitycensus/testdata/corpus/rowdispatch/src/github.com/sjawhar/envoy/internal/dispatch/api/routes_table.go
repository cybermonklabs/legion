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
	return routeRow{Method: http.MethodPost, Pattern: "/rowdispatch/database-row", Handler: s.handleDatabaseRow, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/rowdispatch/collected-titles", Handler: s.handleCollectedTitles, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_rowdispatch_database_row":     {{Method: http.MethodPost, Pattern: "/api/v2/rowdispatch/database-row"}},
	"dispatch_rowdispatch_collected_titles": {{Method: http.MethodPost, Pattern: "/api/v2/rowdispatch/collected-titles"}},
}
