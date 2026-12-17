package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// serverRouteState holds route declarations and the catalogs derived from them at registration.
type serverRouteState struct {
	// resultsRefusal and approveRefusal are the messages of every 403 RESULTS_ONLY_TOKEN and 403
	// APPROVE_ONLY_TOKEN the limited-token gate answers (resultsOnlyRefusal,
	// approveOnlyRefusalFor), one text for each list on every route that gives it, built by register
	// from the mounted rows, the approve stamps among them, before any route's handler is.
	resultsRefusal string
	approveRefusal string
	// routeIndex and routeIndexV2 are the routes GET /api/v1 and GET /api/v2 list: each version's
	// own, rendered once at mount (register).
	routeIndex   []routeIndexEntry
	routeIndexV2 []routeIndexV2Entry
	openAPI      servedOpenAPI
	// going is the action catalogue GET /api/v1/going/catalogue serves, and goingV2 the one GET
	// /api/v2/going-actions serves: the dispatch tools that write, each held to the rows of its
	// own version of the table this server mounts (going_catalogue.go).
	going   GoingCatalogue
	goingV2 GoingCatalogue
	// referenceReads holds the single reads GET /api/v2/reference-reads answers, each behind the
	// layers of its own route (referenceReadsMux, reference_reads.go), built by register from the
	// table it mounts; nil on a server a test builds without register.
	referenceReads *http.ServeMux
	// sessionProjects remembers each session, project and token list recordSessionProject wrote
	// to agent_sessions, so a session's later requests on one token write nothing; made by
	// register, nil on a server a test builds without it, which writes on every request.
	sessionProjects *bytelru.Cache[string, string]
}
