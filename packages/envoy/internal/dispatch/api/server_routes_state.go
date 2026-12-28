package api

import "net/http"

type serverRouteState struct {
	resultsRefusal   string
	deploysRefusal   string
	approveRefusal   string
	readOnlyRefusal  string
	publisherRefusal string
	routeIndex       []routeIndexEntry
	routeIndexV2     []routeIndexV2Entry
	openAPI          servedOpenAPI
	capabilityRoutes []apiRoute
	going            GoingCatalogue
	goingV2          GoingCatalogue
	referenceReads   *http.ServeMux
	routeRegistries  routeRegistries
}
