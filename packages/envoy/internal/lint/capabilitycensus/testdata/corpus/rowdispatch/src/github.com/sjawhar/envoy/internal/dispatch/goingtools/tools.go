package goingtools

import "net/http"

type Route struct {
	Method, Pattern string
}

var writeRoutesV2 = map[string][]Route{
	"dispatch_rowdispatch_database_row":     {{Method: http.MethodPost, Pattern: "/api/v2/rowdispatch/database-row"}},
	"dispatch_rowdispatch_collected_titles": {{Method: http.MethodPost, Pattern: "/api/v2/rowdispatch/collected-titles"}},
}

func WritesV2() map[string][]Route { return writeRoutesV2 }
