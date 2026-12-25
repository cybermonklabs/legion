package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_unread_func_from_map":          {{Method: http.MethodPost, Pattern: "/api/v2/unread/func-from-map"}},
	"dispatch_unread_interface_method":       {{Method: http.MethodPost, Pattern: "/api/v2/unread/interface-method"}},
	"dispatch_unread_three_helpers":          {{Method: http.MethodPost, Pattern: "/api/v2/unread/three-helpers"}},
	"dispatch_unread_method_value":           {{Method: http.MethodPost, Pattern: "/api/v2/unread/method-value"}},
	"dispatch_unread_generic_instantiation":  {{Method: http.MethodPost, Pattern: "/api/v2/unread/generic-instantiation"}},
	"dispatch_unread_type_param_method":      {{Method: http.MethodPost, Pattern: "/api/v2/unread/type-param-method"}},
	"dispatch_unread_wait_group":             {{Method: http.MethodPost, Pattern: "/api/v2/unread/wait-group"}},
	"dispatch_unread_goroutine_channel":      {{Method: http.MethodPost, Pattern: "/api/v2/unread/goroutine-channel"}},
	"dispatch_unread_judge_unfollowed":       {{Method: http.MethodPost, Pattern: "/api/v2/unread/judge-unfollowed"}},
	"dispatch_unread_channel_func":           {{Method: http.MethodPost, Pattern: "/api/v2/unread/channel-func"}},
	"dispatch_unread_applied":                {{Method: http.MethodPost, Pattern: "/api/v2/unread/applied"}},
	"dispatch_unread_param_named":            {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-named"}},
	"dispatch_unread_param_unnamed":          {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-unnamed"}},
	"dispatch_unread_param_variable":         {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-variable"}},
	"dispatch_unread_param_local_literal":    {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-local-literal"}},
	"dispatch_unread_param_returned_closure": {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-returned-closure"}},
	"dispatch_unread_param_returned_named":   {{Method: http.MethodPost, Pattern: "/api/v2/unread/param-returned-named"}},
	"dispatch_unread_is_method":              {{Method: http.MethodPost, Pattern: "/api/v2/unread/is-method"}},
	"dispatch_unread_stored_variable":        {{Method: http.MethodPost, Pattern: "/api/v2/unread/stored-variable"}},
	"dispatch_unread_test_seam":              {{Method: http.MethodPost, Pattern: "/api/v2/unread/test-seam"}},
	"dispatch_unread_deps_unnamed":           {{Method: http.MethodPost, Pattern: "/api/v2/unread/deps-unnamed"}},
	"dispatch_unread_deps_named":             {{Method: http.MethodPost, Pattern: "/api/v2/unread/deps-named"}},
	"dispatch_unread_interface_unlisted":     {{Method: http.MethodPost, Pattern: "/api/v2/unread/interface-unlisted"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
