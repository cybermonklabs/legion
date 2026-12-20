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
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/held", Handler: s.handleHeld, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/stamped", Handler: s.handleStamped, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/marked", Handler: s.handleMarked, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/sealed", Handler: s.handleSealed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/locked", Handler: s.handleLocked, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_atcall_held":    {{Method: http.MethodPost, Pattern: "/api/v2/atcall/held"}},
	"dispatch_atcall_stamped": {{Method: http.MethodPost, Pattern: "/api/v2/atcall/stamped"}},
	"dispatch_atcall_marked":  {{Method: http.MethodPost, Pattern: "/api/v2/atcall/marked"}},
	"dispatch_atcall_sealed":  {{Method: http.MethodPost, Pattern: "/api/v2/atcall/sealed"}},
	"dispatch_atcall_locked":  {{Method: http.MethodPost, Pattern: "/api/v2/atcall/locked"}},
}
