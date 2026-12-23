package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_writes_steps":    {{Method: http.MethodPost, Pattern: "/api/v2/writes/steps"}},
	"dispatch_writes_comments": {{Method: http.MethodPost, Pattern: "/api/v2/writes/comments"}},
	"dispatch_writes_drafts":   {{Method: http.MethodPost, Pattern: "/api/v2/writes/drafts"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
