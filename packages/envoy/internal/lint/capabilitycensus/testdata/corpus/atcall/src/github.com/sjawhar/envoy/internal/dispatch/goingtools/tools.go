package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_atcall_held":               {{Method: http.MethodPost, Pattern: "/api/v2/atcall/held"}},
	"dispatch_atcall_stamped":            {{Method: http.MethodPost, Pattern: "/api/v2/atcall/stamped"}},
	"dispatch_atcall_marked":             {{Method: http.MethodPost, Pattern: "/api/v2/atcall/marked"}},
	"dispatch_atcall_sealed":             {{Method: http.MethodPost, Pattern: "/api/v2/atcall/sealed"}},
	"dispatch_atcall_locked":             {{Method: http.MethodPost, Pattern: "/api/v2/atcall/locked"}},
	"dispatch_atcall_noted":              {{Method: http.MethodPost, Pattern: "/api/v2/atcall/noted"}},
	"dispatch_atcall_branched":           {{Method: http.MethodPost, Pattern: "/api/v2/atcall/branched"}},
	"dispatch_atcall_reopened":           {{Method: http.MethodPost, Pattern: "/api/v2/atcall/reopened"}},
	"dispatch_atcall_archived":           {{Method: http.MethodPost, Pattern: "/api/v2/atcall/archived"}},
	"dispatch_atcall_transit_held":       {{Method: http.MethodPost, Pattern: "/api/v2/atcall/transit-held"}},
	"dispatch_atcall_transit_wrong":      {{Method: http.MethodPost, Pattern: "/api/v2/atcall/transit-wrong"}},
	"dispatch_atcall_transit_every":      {{Method: http.MethodPost, Pattern: "/api/v2/atcall/transit-every"}},
	"dispatch_atcall_transit_saved":      {{Method: http.MethodPost, Pattern: "/api/v2/atcall/transit-saved"}},
	"dispatch_atcall_transit_retargeted": {{Method: http.MethodPost, Pattern: "/api/v2/atcall/transit-retargeted"}},
	"dispatch_atcall_transit_fallback":   {{Method: http.MethodPost, Pattern: "/api/v2/atcall/transit-fallback"}},
	"dispatch_atcall_nil_paired":         {{Method: http.MethodPost, Pattern: "/api/v2/atcall/nil-paired"}},
	"dispatch_atcall_two_unpaired":       {{Method: http.MethodPost, Pattern: "/api/v2/atcall/two-unpaired"}},
	"dispatch_atcall_transit_embedded":   {{Method: http.MethodPost, Pattern: "/api/v2/atcall/transit-embedded"}},
	"dispatch_atcall_changed_body":       {{Method: http.MethodPost, Pattern: "/api/v2/atcall/changed-body"}},
	"dispatch_atcall_bound_answer":       {{Method: http.MethodPost, Pattern: "/api/v2/atcall/bound-answer"}},
	"dispatch_atcall_third_judge":        {{Method: http.MethodPost, Pattern: "/api/v2/atcall/third-judge"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
