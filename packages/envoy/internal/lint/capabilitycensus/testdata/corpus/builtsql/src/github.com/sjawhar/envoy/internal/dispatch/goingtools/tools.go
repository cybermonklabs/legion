package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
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

func WritesV2() map[string][]Route { return writeRoutesV2 }
