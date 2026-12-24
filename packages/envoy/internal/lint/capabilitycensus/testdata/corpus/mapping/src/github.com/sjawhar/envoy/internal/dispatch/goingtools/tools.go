package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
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
	"dispatch_mapping_querier_row":            {{Method: http.MethodPost, Pattern: "/api/v2/mapping/querier-row"}},
	"dispatch_mapping_judged_querier_row":     {{Method: http.MethodPost, Pattern: "/api/v2/mapping/judged-querier-row"}},
	"dispatch_mapping_row_querier_row":        {{Method: http.MethodPost, Pattern: "/api/v2/mapping/row-querier-row"}},
	"dispatch_mapping_shaped_querier_row":     {{Method: http.MethodPost, Pattern: "/api/v2/mapping/shaped-querier-row"}},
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

func WritesV2() map[string][]Route { return writeRoutesV2 }
