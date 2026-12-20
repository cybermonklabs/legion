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
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/admitted", Handler: s.handleAdmitted, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/third-helper", Handler: s.handleThirdHelper, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/interface-helper", Handler: s.handleInterfaceHelper, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/branch-unreadable", Handler: s.handleBranchUnreadable, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/out-of-module-unnamed", Handler: s.handleOutOfModuleUnnamed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/out-of-module-named", Handler: s.handleOutOfModuleNamed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/inline-23505", Handler: s.handleInline23505, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/unnamed-constraint", Handler: s.handleUnnamedConstraint, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/named-constraint", Handler: s.handleNamedConstraint, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/sentinel-alias", Handler: s.handleSentinelAlias, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/body-row", Handler: s.handleBodyRow, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/judged-row", Handler: s.handleJudgedRow, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_mapping_admitted":              {{Method: http.MethodPost, Pattern: "/api/v2/mapping/admitted"}},
	"dispatch_mapping_third_helper":          {{Method: http.MethodPost, Pattern: "/api/v2/mapping/third-helper"}},
	"dispatch_mapping_interface_helper":      {{Method: http.MethodPost, Pattern: "/api/v2/mapping/interface-helper"}},
	"dispatch_mapping_branch_unreadable":     {{Method: http.MethodPost, Pattern: "/api/v2/mapping/branch-unreadable"}},
	"dispatch_mapping_out_of_module_unnamed": {{Method: http.MethodPost, Pattern: "/api/v2/mapping/out-of-module-unnamed"}},
	"dispatch_mapping_out_of_module_named":   {{Method: http.MethodPost, Pattern: "/api/v2/mapping/out-of-module-named"}},
	"dispatch_mapping_inline_23505":          {{Method: http.MethodPost, Pattern: "/api/v2/mapping/inline-23505"}},
	"dispatch_mapping_unnamed_constraint":    {{Method: http.MethodPost, Pattern: "/api/v2/mapping/unnamed-constraint"}},
	"dispatch_mapping_named_constraint":      {{Method: http.MethodPost, Pattern: "/api/v2/mapping/named-constraint"}},
	"dispatch_mapping_sentinel_alias":        {{Method: http.MethodPost, Pattern: "/api/v2/mapping/sentinel-alias"}},
	"dispatch_mapping_body_row":              {{Method: http.MethodPost, Pattern: "/api/v2/mapping/body-row"}},
	"dispatch_mapping_judged_row":            {{Method: http.MethodPost, Pattern: "/api/v2/mapping/judged-row"}},
}
