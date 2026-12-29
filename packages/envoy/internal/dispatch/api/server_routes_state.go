package api

import "net/http"

type serverRouteState struct {
	resultsRefusal  string
	deploysRefusal  string
	approveRefusal  string
	brokerRoutes    map[string]bool
	routeIndex      []routeIndexEntry
	routeIndexV2    []routeIndexV2Entry
	openAPI         servedOpenAPI
	going           GoingCatalogue
	goingV2         GoingCatalogue
	referenceReads  *http.ServeMux
	routeRegistries routeRegistries
}
