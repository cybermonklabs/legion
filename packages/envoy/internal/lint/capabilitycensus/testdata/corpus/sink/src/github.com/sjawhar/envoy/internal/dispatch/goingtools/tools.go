package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_sink_status":   {{Method: http.MethodPost, Pattern: "/api/v2/sink/status"}},
	"dispatch_sink_artifact": {{Method: http.MethodPost, Pattern: "/api/v2/sink/artifact"}},
	"dispatch_sink_relay":    {{Method: http.MethodPost, Pattern: "/api/v2/sink/relay"}},
	"dispatch_sink_wrapped":  {{Method: http.MethodPost, Pattern: "/api/v2/sink/wrapped"}},
	"dispatch_sink_upload":   {{Method: http.MethodPost, Pattern: "/api/v2/sink/upload"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
