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
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/wrapped-row", Handler: s.handleWrappedRow, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/wrapped-noted", Handler: s.handleWrappedNoted, Versions: onlyV2}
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

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/titler", Handler: s.handleTitler, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/flusher", Handler: s.handleFlusher, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/returned-step", Handler: s.handleReturnedStep, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/receiver-step", Handler: s.handleReceiverStep, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/captured-step", Handler: s.handleCapturedStep, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/captured-here", Handler: s.handleCapturedHere, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/stored-step", Handler: s.handleStoredStep, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/queued-step", Handler: s.handleQueuedStep, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/open-step", Handler: s.handleOpenStep, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/kind-step", Handler: s.handleKindStep, Versions: onlyV2}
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
	"dispatch_forwards_wrapped_row":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/wrapped-row"}},
	"dispatch_forwards_wrapped_noted":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/wrapped-noted"}},
	"dispatch_forwards_method_row":       {{Method: http.MethodPost, Pattern: "/api/v2/forwards/method-row"}},
	"dispatch_forwards_two_paths":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/two-paths"}},
	"dispatch_forwards_two_paths_pinned": {{Method: http.MethodPost, Pattern: "/api/v2/forwards/two-paths-pinned"}},
	"dispatch_forwards_titler":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/titler"}},
	"dispatch_forwards_flusher":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/flusher"}},
	"dispatch_forwards_returned_step":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/returned-step"}},
	"dispatch_forwards_receiver_step":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/receiver-step"}},
	"dispatch_forwards_captured_step":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/captured-step"}},
	"dispatch_forwards_captured_here":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/captured-here"}},
	"dispatch_forwards_stored_step":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/stored-step"}},
	"dispatch_forwards_queued_step":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/queued-step"}},
	"dispatch_forwards_open_step":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/open-step"}},
	"dispatch_forwards_kind_step":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/kind-step"}},
	"dispatch_forwards_stepper":          {{Method: http.MethodPost, Pattern: "/api/v2/forwards/stepper"}},
	"dispatch_forwards_captured_own":     {{Method: http.MethodPost, Pattern: "/api/v2/forwards/captured-own"}},
	"dispatch_forwards_captured_other":   {{Method: http.MethodPost, Pattern: "/api/v2/forwards/captured-other"}},
	"dispatch_forwards_captured_local":   {{Method: http.MethodPost, Pattern: "/api/v2/forwards/captured-local"}},
	"dispatch_forwards_later_own":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/later-own"}},
	"dispatch_forwards_later_other":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/later-other"}},
	"dispatch_forwards_later_startup":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/later-startup"}},
	"dispatch_forwards_closers_own":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/closers-own"}},
	"dispatch_forwards_closers_other":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/closers-other"}},
	"dispatch_forwards_stopped_literal":  {{Method: http.MethodPost, Pattern: "/api/v2/forwards/stopped-literal"}},
	"dispatch_forwards_generic_read":     {{Method: http.MethodPost, Pattern: "/api/v2/forwards/generic-read"}},
	"dispatch_forwards_generic_collect":  {{Method: http.MethodPost, Pattern: "/api/v2/forwards/generic-collect"}},
	"dispatch_forwards_table_step":       {{Method: http.MethodPost, Pattern: "/api/v2/forwards/table-step"}},
	"dispatch_forwards_switched_read":    {{Method: http.MethodPost, Pattern: "/api/v2/forwards/switched-read"}},
	"dispatch_forwards_deploy_read":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/deploy-read"}},
	"dispatch_forwards_child_parent":     {{Method: http.MethodPost, Pattern: "/api/v2/forwards/child-parent"}},
	"dispatch_forwards_cancel":           {{Method: http.MethodPost, Pattern: "/api/v2/forwards/cancel"}},
	"dispatch_forwards_hooks_add":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/hooks-add"}},
	"dispatch_forwards_hooks_run":        {{Method: http.MethodPost, Pattern: "/api/v2/forwards/hooks-run"}},
	"dispatch_forwards_later_both":       {{Method: http.MethodPost, Pattern: "/api/v2/forwards/later-both"}},
	"dispatch_forwards_steps_other":      {{Method: http.MethodPost, Pattern: "/api/v2/forwards/steps-other"}},
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/stepper", Handler: s.handleStepper, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/captured-own", Handler: s.handleCapturedOwn, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/captured-other", Handler: s.handleCapturedOther, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/captured-local", Handler: s.handleCapturedLocal, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/later-own", Handler: s.handleLaterOwn, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/later-other", Handler: s.handleLaterOther, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/later-startup", Handler: s.handleLaterStartup, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/closers-own", Handler: s.handleClosersOwn, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/closers-other", Handler: s.handleClosersOther, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/stopped-literal", Handler: s.handleStoppedLiteral, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/generic-read", Handler: s.handleGenericRead, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/generic-collect", Handler: s.handleGenericCollect, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/table-step", Handler: s.handleTableStep, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/switched-read", Handler: s.handleSwitchedRead, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/deploy-read", Handler: s.handleDeployRead, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/child-parent", Handler: s.handleChildParent, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/forwards/chime", Handler: s.getChime, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/cancel", Handler: s.handleCancel, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/hooks-add", Handler: s.handleHooksAdd, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/hooks-run", Handler: s.handleHooksRun, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/later-both", Handler: s.handleLaterBoth, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/steps-other", Handler: s.handleStepsOther, Versions: onlyV2}
})
