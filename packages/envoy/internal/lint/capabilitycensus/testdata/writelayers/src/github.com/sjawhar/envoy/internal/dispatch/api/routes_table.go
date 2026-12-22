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
	Read     readEntry
}

// asOfKind is how a row answers a read at a past time: asOfGate runs a row of asOfAnswers alone at
// a cut.
type asOfKind int

const (
	asOfUnset asOfKind = iota
	asOfAnswers
	asOfNoHistory
)

type readEntry struct {
	AsOf asOfKind
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/writes/steps", Handler: s.handleSteps, Versions: onlyV2}
})

// The capability route's row holds no history, so no cut reaches its context.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/me/capability-checks", Handler: s.postCapabilityCheck, Versions: onlyV2, Read: readEntry{AsOf: asOfNoHistory}}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_writes_steps": {{Method: http.MethodPost, Pattern: "/api/v2/writes/steps"}},
}
