package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type cliBinding struct{ Path string }

type routeRow struct {
	Method   string
	Pattern  string
	Handler  http.HandlerFunc
	Versions routeVersions
	CLI      []cliBinding
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

// The going catalogue binds a and b; c is covered by its command, and a GET with a command, d's,
// plans no step.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/plant/a", Handler: s.handleA, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/plant/b", Handler: s.handleB, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/plant/c", Handler: s.handleC, Versions: onlyV2, CLI: []cliBinding{{Path: "plant c"}}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/plant/d", Handler: s.handleA, Versions: onlyV2, CLI: []cliBinding{{Path: "plant d"}}}
})
