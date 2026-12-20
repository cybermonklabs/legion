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

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_sinkstore_stored_field":  {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/stored-field"}},
	"dispatch_sinkstore_package_var":   {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/package-var"}},
	"dispatch_sinkstore_slice_element": {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/slice-element"}},
	"dispatch_sinkstore_out_param":     {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/out-param"}},
	"dispatch_sinkstore_any_field":     {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/any-field"}},
	"dispatch_sinkstore_code_field":    {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/code-field"}},
	"dispatch_sinkstore_helper_field":  {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/helper-field"}},
	"dispatch_sinkstore_captured":      {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/captured"}},
	"dispatch_sinkstore_channel":       {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/channel"}},
	"dispatch_sinkstore_recovered":     {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/recovered"}},
	"dispatch_sinkstore_followed":      {{Method: http.MethodPost, Pattern: "/api/v2/sinkstore/followed"}},
}
