package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_atcall_held":    {{Method: http.MethodPost, Pattern: "/api/v2/atcall/held"}},
	"dispatch_atcall_stamped": {{Method: http.MethodPost, Pattern: "/api/v2/atcall/stamped"}},
	"dispatch_atcall_marked":  {{Method: http.MethodPost, Pattern: "/api/v2/atcall/marked"}},
	"dispatch_atcall_sealed":  {{Method: http.MethodPost, Pattern: "/api/v2/atcall/sealed"}},
	"dispatch_atcall_locked":  {{Method: http.MethodPost, Pattern: "/api/v2/atcall/locked"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
