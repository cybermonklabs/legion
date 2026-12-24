package api

import "net/http"

type serverRouteState struct {
	resultsRefusal string
	approveRefusal string
	routeIndex     []routeIndexEntry
	routeIndexV2   []routeIndexV2Entry
	openAPI        servedOpenAPI
	going          GoingCatalogue
	goingV2        GoingCatalogue
	referenceReads *http.ServeMux
	// routeRegistries is the registries the server builds its table from: zero, which reads the
	// package's own, on every server but one a test builds with a changed declaration
	// (withRouteRegistry).
	routeRegistries routeRegistries
}
