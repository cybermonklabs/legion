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
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/tested", Handler: s.handleTested, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/answered", Handler: s.handleAnswered, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/cut", Handler: s.handleCut, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/uncut", Handler: s.handleUncut, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/retired", Handler: s.handleRetired, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/schema", Handler: s.handleSchema, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/run", Handler: s.handleRun, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/validate", Handler: s.handleValidate, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/claim", Handler: s.handleClaim, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/reclaim", Handler: s.handleReclaim, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/pinned", Handler: s.handlePinned, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/stale", Handler: s.handleStale, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/indexed", Handler: s.handleIndexed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/titled", Handler: s.handleTitled, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/handed", Handler: s.handleHanded, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/keyed", Handler: s.handleKeyed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/keyed-twice", Handler: s.handleKeyedTwice, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/built", Handler: s.handleBuilt, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/limited", Handler: s.handleLimited, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/reread", Handler: s.handleReread, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/reread-unjudged", Handler: s.handleRereadUnjudged, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/reread-dropped", Handler: s.handleRereadDropped, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/reread-update", Handler: s.handleRereadUpdate, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/updated", Handler: s.handleUpdated, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/built-row", Handler: s.handleBuiltRow, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/built-other", Handler: s.handleBuiltOther, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/upsert", Handler: s.handleUpsert, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/upsert-stale", Handler: s.handleUpsertStale, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/step-read", Handler: s.handleStepRead, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/step-other", Handler: s.handleStepOther, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/encoded", Handler: s.handleEncoded, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/decoded", Handler: s.handleDecoded, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/handed-title", Handler: s.handleHandedTitle, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/spread-row", Handler: s.handleSpreadRow, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/spread-noted", Handler: s.handleSpreadNoted, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/method-row", Handler: s.handleMethodRow, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/two-paths", Handler: s.handleTwoPaths, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/two-paths-pinned", Handler: s.handleTwoPathsPinned, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_forwards_tested":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/tested"}},
	"dispatch_forwards_answered":         {{Method: http.MethodPost, Pattern: "/api/v2/forwards/answered"}},
	"dispatch_forwards_cut":              {{Method: http.MethodPost, Pattern: "/api/v2/forwards/cut"}},
	"dispatch_forwards_uncut":            {{Method: http.MethodPost, Pattern: "/api/v2/forwards/uncut"}},
	"dispatch_forwards_retired":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/retired"}},
	"dispatch_forwards_schema":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/schema"}},
	"dispatch_forwards_run":              {{Method: http.MethodPost, Pattern: "/api/v2/forwards/run"}},
	"dispatch_forwards_validate":         {{Method: http.MethodPost, Pattern: "/api/v2/forwards/validate"}},
	"dispatch_forwards_claim":            {{Method: http.MethodPost, Pattern: "/api/v2/forwards/claim"}},
	"dispatch_forwards_reclaim":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/reclaim"}},
	"dispatch_forwards_pinned":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/pinned"}},
	"dispatch_forwards_stale":            {{Method: http.MethodPost, Pattern: "/api/v2/forwards/stale"}},
	"dispatch_forwards_indexed":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/indexed"}},
	"dispatch_forwards_titled":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/titled"}},
	"dispatch_forwards_handed":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/handed"}},
	"dispatch_forwards_keyed":            {{Method: http.MethodPost, Pattern: "/api/v2/forwards/keyed"}},
	"dispatch_forwards_keyed_twice":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/keyed-twice"}},
	"dispatch_forwards_built":            {{Method: http.MethodPost, Pattern: "/api/v2/forwards/built"}},
	"dispatch_forwards_limited":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/limited"}},
	"dispatch_forwards_reread":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/reread"}},
	"dispatch_forwards_reread_unjudged":  {{Method: http.MethodPost, Pattern: "/api/v2/forwards/reread-unjudged"}},
	"dispatch_forwards_reread_dropped":   {{Method: http.MethodPost, Pattern: "/api/v2/forwards/reread-dropped"}},
	"dispatch_forwards_reread_update":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/reread-update"}},
	"dispatch_forwards_updated":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/updated"}},
	"dispatch_forwards_built_row":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/built-row"}},
	"dispatch_forwards_built_other":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/built-other"}},
	"dispatch_forwards_upsert":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/upsert"}},
	"dispatch_forwards_upsert_stale":     {{Method: http.MethodPost, Pattern: "/api/v2/forwards/upsert-stale"}},
	"dispatch_forwards_step_read":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/step-read"}},
	"dispatch_forwards_step_other":       {{Method: http.MethodPost, Pattern: "/api/v2/forwards/step-other"}},
	"dispatch_forwards_encoded":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/encoded"}},
	"dispatch_forwards_decoded":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/decoded"}},
	"dispatch_forwards_handed_title":     {{Method: http.MethodPost, Pattern: "/api/v2/forwards/handed-title"}},
	"dispatch_forwards_spread_row":       {{Method: http.MethodPost, Pattern: "/api/v2/forwards/spread-row"}},
	"dispatch_forwards_spread_noted":     {{Method: http.MethodPost, Pattern: "/api/v2/forwards/spread-noted"}},
	"dispatch_forwards_method_row":       {{Method: http.MethodPost, Pattern: "/api/v2/forwards/method-row"}},
	"dispatch_forwards_two_paths":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/two-paths"}},
	"dispatch_forwards_two_paths_pinned": {{Method: http.MethodPost, Pattern: "/api/v2/forwards/two-paths-pinned"}},
}
