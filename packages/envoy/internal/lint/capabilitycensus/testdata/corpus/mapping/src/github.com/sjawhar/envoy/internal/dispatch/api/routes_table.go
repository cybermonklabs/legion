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

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/optional-title", Handler: s.handleOptionalTitle, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/title-equal", Handler: s.handleTitleEqual, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/title-unless", Handler: s.handleTitleUnless, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/locked-title", Handler: s.handleLockedTitle, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/collected", Handler: s.handleCollected, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/batch-title", Handler: s.handleBatchTitle, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/collected-titles", Handler: s.handleCollectedTitles, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/judged-batch-title", Handler: s.handleJudgedBatchTitle, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/batch-title-or-not", Handler: s.handleBatchTitleOrNot, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/tx-func", Handler: s.handleTxFunc, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/tx-func-exec", Handler: s.handleTxFuncExec, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/now", Handler: s.handleNow, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/series", Handler: s.handleSeries, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/row-count", Handler: s.handleRowCount, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/never", Handler: s.handleNever, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/clock", Handler: s.handleClock, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/pending-state", Handler: s.handlePendingState, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/series-sum", Handler: s.handleSeriesSum, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/locked-count", Handler: s.handleLockedCount, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/title-past-equality", Handler: s.handleTitlePastEquality, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/title-then-owner", Handler: s.handleTitleThenOwner, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/insert-row-key", Handler: s.handleInsertRowKey, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/count-series", Handler: s.handleCountSeries, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/one-row-pinned", Handler: s.handleOneRowPinned, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/one-row-edited", Handler: s.handleOneRowEdited, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/comment-artifact", Handler: s.handleCommentArtifact, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/comment-artifact-title", Handler: s.handleCommentArtifactTitle, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/handed-rank", Handler: s.handleHandedRank, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mapping/handed-rank-of", Handler: s.handleHandedRankOf, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_mapping_admitted":               {{Method: http.MethodPost, Pattern: "/api/v2/mapping/admitted"}},
	"dispatch_mapping_third_helper":           {{Method: http.MethodPost, Pattern: "/api/v2/mapping/third-helper"}},
	"dispatch_mapping_interface_helper":       {{Method: http.MethodPost, Pattern: "/api/v2/mapping/interface-helper"}},
	"dispatch_mapping_branch_unreadable":      {{Method: http.MethodPost, Pattern: "/api/v2/mapping/branch-unreadable"}},
	"dispatch_mapping_out_of_module_unnamed":  {{Method: http.MethodPost, Pattern: "/api/v2/mapping/out-of-module-unnamed"}},
	"dispatch_mapping_out_of_module_named":    {{Method: http.MethodPost, Pattern: "/api/v2/mapping/out-of-module-named"}},
	"dispatch_mapping_inline_23505":           {{Method: http.MethodPost, Pattern: "/api/v2/mapping/inline-23505"}},
	"dispatch_mapping_unnamed_constraint":     {{Method: http.MethodPost, Pattern: "/api/v2/mapping/unnamed-constraint"}},
	"dispatch_mapping_named_constraint":       {{Method: http.MethodPost, Pattern: "/api/v2/mapping/named-constraint"}},
	"dispatch_mapping_sentinel_alias":         {{Method: http.MethodPost, Pattern: "/api/v2/mapping/sentinel-alias"}},
	"dispatch_mapping_body_row":               {{Method: http.MethodPost, Pattern: "/api/v2/mapping/body-row"}},
	"dispatch_mapping_judged_row":             {{Method: http.MethodPost, Pattern: "/api/v2/mapping/judged-row"}},
	"dispatch_mapping_optional_title":         {{Method: http.MethodPost, Pattern: "/api/v2/mapping/optional-title"}},
	"dispatch_mapping_title_equal":            {{Method: http.MethodPost, Pattern: "/api/v2/mapping/title-equal"}},
	"dispatch_mapping_title_unless":           {{Method: http.MethodPost, Pattern: "/api/v2/mapping/title-unless"}},
	"dispatch_mapping_locked_title":           {{Method: http.MethodPost, Pattern: "/api/v2/mapping/locked-title"}},
	"dispatch_mapping_collected":              {{Method: http.MethodPost, Pattern: "/api/v2/mapping/collected"}},
	"dispatch_mapping_batch_title":            {{Method: http.MethodPost, Pattern: "/api/v2/mapping/batch-title"}},
	"dispatch_mapping_collected_titles":       {{Method: http.MethodPost, Pattern: "/api/v2/mapping/collected-titles"}},
	"dispatch_mapping_judged_batch_title":     {{Method: http.MethodPost, Pattern: "/api/v2/mapping/judged-batch-title"}},
	"dispatch_mapping_batch_title_or_not":     {{Method: http.MethodPost, Pattern: "/api/v2/mapping/batch-title-or-not"}},
	"dispatch_mapping_tx_func":                {{Method: http.MethodPost, Pattern: "/api/v2/mapping/tx-func"}},
	"dispatch_mapping_tx_func_exec":           {{Method: http.MethodPost, Pattern: "/api/v2/mapping/tx-func-exec"}},
	"dispatch_mapping_now":                    {{Method: http.MethodPost, Pattern: "/api/v2/mapping/now"}},
	"dispatch_mapping_series":                 {{Method: http.MethodPost, Pattern: "/api/v2/mapping/series"}},
	"dispatch_mapping_row_count":              {{Method: http.MethodPost, Pattern: "/api/v2/mapping/row-count"}},
	"dispatch_mapping_never":                  {{Method: http.MethodPost, Pattern: "/api/v2/mapping/never"}},
	"dispatch_mapping_clock":                  {{Method: http.MethodPost, Pattern: "/api/v2/mapping/clock"}},
	"dispatch_mapping_pending_state":          {{Method: http.MethodPost, Pattern: "/api/v2/mapping/pending-state"}},
	"dispatch_mapping_series_sum":             {{Method: http.MethodPost, Pattern: "/api/v2/mapping/series-sum"}},
	"dispatch_mapping_locked_count":           {{Method: http.MethodPost, Pattern: "/api/v2/mapping/locked-count"}},
	"dispatch_mapping_title_past_equality":    {{Method: http.MethodPost, Pattern: "/api/v2/mapping/title-past-equality"}},
	"dispatch_mapping_title_then_owner":       {{Method: http.MethodPost, Pattern: "/api/v2/mapping/title-then-owner"}},
	"dispatch_mapping_insert_row_key":         {{Method: http.MethodPost, Pattern: "/api/v2/mapping/insert-row-key"}},
	"dispatch_mapping_count_series":           {{Method: http.MethodPost, Pattern: "/api/v2/mapping/count-series"}},
	"dispatch_mapping_one_row_pinned":         {{Method: http.MethodPost, Pattern: "/api/v2/mapping/one-row-pinned"}},
	"dispatch_mapping_one_row_edited":         {{Method: http.MethodPost, Pattern: "/api/v2/mapping/one-row-edited"}},
	"dispatch_mapping_comment_artifact":       {{Method: http.MethodPost, Pattern: "/api/v2/mapping/comment-artifact"}},
	"dispatch_mapping_comment_artifact_title": {{Method: http.MethodPost, Pattern: "/api/v2/mapping/comment-artifact-title"}},
	"dispatch_mapping_handed_rank":            {{Method: http.MethodPost, Pattern: "/api/v2/mapping/handed-rank"}},
	"dispatch_mapping_handed_rank_of":         {{Method: http.MethodPost, Pattern: "/api/v2/mapping/handed-rank-of"}},
}
