package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sinkstore_stored_field":      {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/stored-field"}},
	"dispatch_sinkstore_package_var":       {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/package-var"}},
	"dispatch_sinkstore_slice_element":     {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/slice-element"}},
	"dispatch_sinkstore_out_param":         {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/out-param"}},
	"dispatch_sinkstore_any_field":         {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/any-field"}},
	"dispatch_sinkstore_code_field":        {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/code-field"}},
	"dispatch_sinkstore_helper_field":      {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/helper-field"}},
	"dispatch_sinkstore_captured":          {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/captured"}},
	"dispatch_sinkstore_channel":           {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/channel"}},
	"dispatch_sinkstore_recovered":         {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/recovered"}},
	"dispatch_sinkstore_followed":          {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/followed"}},
	"dispatch_sinkstore_pointer_error":     {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/pointer-error"}},
	"dispatch_sinkstore_stringer":          {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/stringer"}},
	"dispatch_sinkstore_wrap_w":            {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/wrap-w"}},
	"dispatch_sinkstore_wrap_v":            {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/wrap-v"}},
	"dispatch_sinkstore_range":             {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/range"}},
	"dispatch_sinkstore_decode":            {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/decode"}},
	"dispatch_sinkstore_retry":             {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/retry"}},
	"dispatch_sinkstore_retry_fallback":    {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/retry-fallback"}},
	"dispatch_sinkstore_retry_relay":       {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/retry-relay"}},
	"dispatch_sinkstore_retry_context":     {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/retry-context"}},
	"dispatch_sinkstore_spread":            {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/spread"}},
	"dispatch_sinkstore_kept":              {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/kept"}},
	"dispatch_sinkstore_kept_pinned":       {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/kept-pinned"}},
	"dispatch_sinkstore_group_wait":        {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/group-wait"}},
	"dispatch_sinkstore_any_field_decode":  {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/any-field-decode"}},
	"dispatch_sinkstore_field_unmarshaler": {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/field-unmarshaler"}},
	"dispatch_sinkstore_marked_claim":      {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/marked-claim"}},
	"dispatch_sinkstore_claim_envelope":    {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/claim-envelope"}},
	"dispatch_sinkstore_stamped":           {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/stamped"}},
	"dispatch_sinkstore_format":            {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/format"}},
	"dispatch_sinkstore_plain_errorf":      {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/plain-errorf"}},
	"dispatch_sinkstore_printed_sentinel":  {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/printed-sentinel"}},
	"dispatch_sinkstore_indexed_wrap":      {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/indexed-wrap"}},
	"dispatch_sinkstore_bad_index_wrap":    {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/bad-index-wrap"}},
	"dispatch_sinkstore_stale_mark":        {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/stale-mark"}},
	"dispatch_sinkstore_context_err":       {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/context-err"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
