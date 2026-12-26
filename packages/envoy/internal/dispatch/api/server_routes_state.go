package api

import (
	"net/http"
	"sync/atomic"
)

type serverRouteState struct {
	resultsRefusal string
	deploysRefusal string
	approveRefusal string
	routeIndex     []routeIndexEntry
	routeIndexV2   []routeIndexV2Entry
	openAPI        servedOpenAPI
	going          GoingCatalogue
	goingV2        GoingCatalogue
	replayRouter   atomic.Pointer[statementsReplayRouter]
	referenceReads *http.ServeMux
}
