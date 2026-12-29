package api

import "net/http"

type serverRouteState struct {
	resultsRefusal  string
	deploysRefusal  string
	approveRefusal  string
	routeIndex      []routeIndexEntry
	routeIndexV2    []routeIndexV2Entry
	openAPI         servedOpenAPI
	openAPIV2Handler http.HandlerFunc
	referenceReads  *http.ServeMux
	routeRegistries routeRegistries
}
