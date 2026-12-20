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
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/pinned", Handler: s.handleBuiltPinned, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/edited", Handler: s.handleBuiltEdited, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/const", Handler: s.handleBuiltConst, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/filter-request", Handler: s.handleFilterRequest, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/filter-callers", Handler: s.handleFilterCallers, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/limit-request", Handler: s.handleLimitRequest, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/limit-one", Handler: s.handleLimitOne, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/limit-argument", Handler: s.handleLimitArgument, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/count-where", Handler: s.handleCountWhere, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/builtsql/count-where-of", Handler: s.handleCountWhereOf, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_builtsql_pinned":         {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/pinned"}},
	"dispatch_builtsql_edited":         {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/edited"}},
	"dispatch_builtsql_const":          {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/const"}},
	"dispatch_builtsql_filter_request": {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/filter-request"}},
	"dispatch_builtsql_filter_callers": {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/filter-callers"}},
	"dispatch_builtsql_limit_request":  {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/limit-request"}},
	"dispatch_builtsql_limit_one":      {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/limit-one"}},
	"dispatch_builtsql_limit_argument": {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/limit-argument"}},
	"dispatch_builtsql_count_where":    {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/count-where"}},
	"dispatch_builtsql_count_where_of": {{Method: http.MethodPost, Pattern: "/api/v2/builtsql/count-where-of"}},
}
