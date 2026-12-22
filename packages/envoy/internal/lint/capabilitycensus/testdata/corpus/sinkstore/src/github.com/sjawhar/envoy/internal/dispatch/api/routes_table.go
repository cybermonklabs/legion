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
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/stored-field", Handler: s.handleStoredField, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/package-var", Handler: s.handlePackageVar, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/slice-element", Handler: s.handleSliceElement, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/out-param", Handler: s.handleOutParam, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/any-field", Handler: s.handleAnyField, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/code-field", Handler: s.handleCodeField, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/helper-field", Handler: s.handleHelperField, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/captured", Handler: s.handleCaptured, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/channel", Handler: s.handleChannel, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/recovered", Handler: s.handleRecovered, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/followed", Handler: s.handleFollowed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/pointer-error", Handler: s.handlePointerError, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/stringer", Handler: s.handleStringer, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/wrap-w", Handler: s.handleWrapW, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/wrap-v", Handler: s.handleWrapV, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/range", Handler: s.handleRange, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/decode", Handler: s.handleDecode, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/retry", Handler: s.handleRetry, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/retry-fallback", Handler: s.handleRetryFallback, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/retry-relay", Handler: s.handleRetryRelay, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/retry-context", Handler: s.handleRetryContext, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/spread", Handler: s.handleSpread, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/kept", Handler: s.handleKept, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/kept-pinned", Handler: s.handleKeptPinned, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/group-wait", Handler: s.handleGroupWait, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/any-field-decode", Handler: s.handleAnyFieldDecode, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/field-unmarshaler", Handler: s.handleFieldUnmarshaler, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/marked-claim", Handler: s.handleMarkedClaim, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/claim-envelope", Handler: s.handleClaimEnvelope, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/stamped", Handler: s.handleStamped, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/format", Handler: s.handleFormat, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/plain-errorf", Handler: s.handlePlainErrorf, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/printed-sentinel", Handler: s.handlePrintedSentinel, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/indexed-wrap", Handler: s.handleIndexedWrap, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/bad-index-wrap", Handler: s.handleBadIndexWrap, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/stale-mark", Handler: s.handleStaleMark, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sinkstore/context-err", Handler: s.handleContextErr, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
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
