package api

import "net/http"

type serverRouteState struct {
	resultsRefusal  string
	deploysRefusal  string
	approveRefusal  string
	routeIndex      []routeIndexEntry
	routeIndexV2    []routeIndexV2Entry
	openAPI         servedOpenAPI
	going           GoingCatalogue
	goingV2         GoingCatalogue
	referenceReads  *http.ServeMux
	routeRegistries routeRegistries
	// operations are the composed operations of modules, by method and pattern.
	operations map[string]apiRoute
}
