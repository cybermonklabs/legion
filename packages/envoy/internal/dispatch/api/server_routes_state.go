package api

import "net/http"

type serverRouteState struct {
	resultsRefusal   string
	deploysRefusal   string
	approveRefusal   string
	routeIndex       []routeIndexEntry
	routeIndexV2     []routeIndexV2Entry
	openAPI          servedOpenAPI
	going            GoingCatalogue
	goingV2          GoingCatalogue
	referenceReads   *http.ServeMux
	publicVisibility http.Handler
}
