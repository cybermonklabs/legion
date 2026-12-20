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
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/forms", Handler: s.handleForms, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/callbacks", Handler: s.handleCallbacks, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/results", Handler: s.handleResults, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/helpers", Handler: s.handleHelpers, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/held-atcall", Handler: s.handleHeldAtCall, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/dropped-atcall", Handler: s.handleDroppedAtCall, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/defers", Handler: s.handleDefers, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/contexts", Handler: s.handleContexts, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/shared", Handler: s.handleShared, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/flows", Handler: s.handleFlows, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/judgecarry/notice", Handler: s.handleNotice, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_judgecarry_forms":          {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/forms"}},
	"dispatch_judgecarry_callbacks":      {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/callbacks"}},
	"dispatch_judgecarry_results":        {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/results"}},
	"dispatch_judgecarry_helpers":        {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/helpers"}},
	"dispatch_judgecarry_held_atcall":    {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/held-atcall"}},
	"dispatch_judgecarry_dropped_atcall": {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/dropped-atcall"}},
	"dispatch_judgecarry_defers":         {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/defers"}},
	"dispatch_judgecarry_contexts":       {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/contexts"}},
	"dispatch_judgecarry_shared":         {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/shared"}},
	"dispatch_judgecarry_flows":          {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/flows"}},
	"dispatch_judgecarry_notice":         {{Method: http.MethodPost, Pattern: "/api/v2/judgecarry/notice"}},
}
