package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_inert_forms":      {{Method: http.MethodPost, Pattern: "/api/v2/inert/forms"}},
	"dispatch_inert_late":       {{Method: http.MethodPost, Pattern: "/api/v2/inert/late"}},
	"dispatch_inert_installs":   {{Method: http.MethodPost, Pattern: "/api/v2/inert/installs"}},
	"dispatch_inert_plain":      {{Method: http.MethodPost, Pattern: "/api/v2/inert/plain"}},
	"dispatch_inert_audited":    {{Method: http.MethodPost, Pattern: "/api/v2/inert/audited"}},
	"dispatch_inert_admitted":   {{Method: http.MethodPost, Pattern: "/api/v2/inert/admitted"}},
	"dispatch_inert_authorized": {{Method: http.MethodPost, Pattern: "/api/v2/inert/authorized"}},
	"dispatch_inert_unread":     {{Method: http.MethodPost, Pattern: "/api/v2/inert/unread"}},
	"dispatch_inert_reassigned": {{Method: http.MethodPost, Pattern: "/api/v2/inert/reassigned"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
