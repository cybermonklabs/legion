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
	return routeRow{Method: http.MethodPost, Pattern: "/unread/func-from-map", Handler: s.handleFuncFromMap, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/interface-method", Handler: s.handleInterfaceMethod, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/three-helpers", Handler: s.handleThreeHelpers, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/method-value", Handler: s.handleMethodValue, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/generic-instantiation", Handler: s.handleGenericInstantiation, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/type-param-method", Handler: s.handleTypeParamMethod, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/wait-group", Handler: s.handleWaitGroup, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/goroutine-channel", Handler: s.handleGoroutineChannel, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/judge-unfollowed", Handler: s.handleJudgeUnfollowed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/channel-func", Handler: s.handleChannelFunc, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/applied", Handler: s.handleApplied, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/param-named", Handler: s.handleParamNamed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/param-unnamed", Handler: s.handleParamUnnamed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/param-variable", Handler: s.handleParamVariable, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/is-method", Handler: s.handleIsMethod, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/stored-variable", Handler: s.handleStoredVariable, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/test-seam", Handler: s.handleTestSeam, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/deps-unnamed", Handler: s.handleDepsUnnamed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/deps-named", Handler: s.handleDepsNamed, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread/interface-unlisted", Handler: s.handleInterfaceUnlisted, Versions: onlyV2}
})

type goingToolRoute struct {
	Method, Pattern string
}

var goingToolRoutesV2 = map[string][]goingToolRoute{
	"dispatch_unread_func_from_map":         {{Method: http.MethodPost, Pattern: "/api/v2/unread/func-from-map"}},
	"dispatch_unread_interface_method":      {{Method: http.MethodPost, Pattern: "/api/v2/unread/interface-method"}},
	"dispatch_unread_three_helpers":         {{Method: http.MethodPost, Pattern: "/api/v2/unread/three-helpers"}},
	"dispatch_unread_method_value":          {{Method: http.MethodPost, Pattern: "/api/v2/unread/method-value"}},
	"dispatch_unread_generic_instantiation": {{Method: http.MethodPost, Pattern: "/api/v2/unread/generic-instantiation"}},
	"dispatch_unread_type_param_method":     {{Method: http.MethodPost, Pattern: "/api/v2/unread/type-param-method"}},
	"dispatch_unread_wait_group":            {{Method: http.MethodPost, Pattern: "/api/v2/unread/wait-group"}},
	"dispatch_unread_goroutine_channel":     {{Method: http.MethodPost, Pattern: "/api/v2/unread/goroutine-channel"}},
	"dispatch_unread_judge_unfollowed":      {{Method: http.MethodPost, Pattern: "/api/v2/unread/judge-unfollowed"}},
	"dispatch_unread_channel_func":          {{Method: http.MethodPost, Pattern: "/api/v2/unread/channel-func"}},
	"dispatch_unread_applied":               {{Method: http.MethodPost, Pattern: "/api/v2/unread/applied"}},
	"dispatch_unread_param_named":           {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-named"}},
	"dispatch_unread_param_unnamed":         {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-unnamed"}},
	"dispatch_unread_param_variable":        {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-variable"}},
	"dispatch_unread_is_method":             {{Method: http.MethodPost, Pattern: "/api/v2/unread/is-method"}},
	"dispatch_unread_stored_variable":       {{Method: http.MethodPost, Pattern: "/api/v2/unread/stored-variable"}},
	"dispatch_unread_test_seam":             {{Method: http.MethodPost, Pattern: "/api/v2/unread/test-seam"}},
	"dispatch_unread_deps_unnamed":          {{Method: http.MethodPost, Pattern: "/api/v2/unread/deps-unnamed"}},
	"dispatch_unread_deps_named":            {{Method: http.MethodPost, Pattern: "/api/v2/unread/deps-named"}},
	"dispatch_unread_interface_unlisted":    {{Method: http.MethodPost, Pattern: "/api/v2/unread/interface-unlisted"}},
}
