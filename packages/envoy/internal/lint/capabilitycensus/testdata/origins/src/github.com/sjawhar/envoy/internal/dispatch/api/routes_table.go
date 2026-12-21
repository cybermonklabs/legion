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
	return routeRow{Method: http.MethodPost, Pattern: "/origins/conversion", Handler: s.handleConversion, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/spread", Handler: s.handleSpread, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/spread-summary", Handler: s.handleSpreadSummary, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/as-local", Handler: s.handleAsLocal, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/literal", Handler: s.handleLiteral, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/literal-summary", Handler: s.handleLiteralSummary, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/too-large", Handler: s.handleTooLarge, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/conflict", Handler: s.handleConflict, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/reply", Handler: s.handleReply, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/origins/open-field", Handler: s.handleOpenField, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_origins_conversion":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/conversion"}},
	"dispatch_origins_spread":          {{Method: http.MethodPost, Pattern: "/api/v2/origins/spread"}},
	"dispatch_origins_spread_summary":  {{Method: http.MethodPost, Pattern: "/api/v2/origins/spread-summary"}},
	"dispatch_origins_as_local":        {{Method: http.MethodPost, Pattern: "/api/v2/origins/as-local"}},
	"dispatch_origins_literal":         {{Method: http.MethodPost, Pattern: "/api/v2/origins/literal"}},
	"dispatch_origins_literal_summary": {{Method: http.MethodPost, Pattern: "/api/v2/origins/literal-summary"}},
	"dispatch_origins_too_large":       {{Method: http.MethodPost, Pattern: "/api/v2/origins/too-large"}},
	"dispatch_origins_conflict":        {{Method: http.MethodPost, Pattern: "/api/v2/origins/conflict"}},
	"dispatch_origins_reply":           {{Method: http.MethodPost, Pattern: "/api/v2/origins/reply"}},
	"dispatch_origins_open_field":      {{Method: http.MethodPost, Pattern: "/api/v2/origins/open-field"}},
}
