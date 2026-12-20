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
	return routeRow{Method: http.MethodPost, Pattern: "/sink/status", Handler: s.handleStatus, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sink/artifact", Handler: s.handleArtifact, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sink/relay", Handler: s.handleRelay, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sink/wrapped", Handler: s.handleWrapped, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sink/upload", Handler: s.handleUpload, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_sink_status":   {{Method: http.MethodPost, Pattern: "/api/v2/sink/status"}},
	"dispatch_sink_artifact": {{Method: http.MethodPost, Pattern: "/api/v2/sink/artifact"}},
	"dispatch_sink_relay":    {{Method: http.MethodPost, Pattern: "/api/v2/sink/relay"}},
	"dispatch_sink_wrapped":  {{Method: http.MethodPost, Pattern: "/api/v2/sink/wrapped"}},
	"dispatch_sink_upload":   {{Method: http.MethodPost, Pattern: "/api/v2/sink/upload"}},
}
