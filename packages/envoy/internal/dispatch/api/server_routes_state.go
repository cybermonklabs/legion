package api

import "net/http"

// serverRouteState holds route declarations and the catalogs derived from them at registration.
type serverRouteState struct {
	// resultsRefusal, approveRefusal and readOnlyRefusal are the messages of every 403
	// RESULTS_ONLY_TOKEN, APPROVE_ONLY_TOKEN and READ_ONLY_TOKEN the limited-token gate answers
	// (resultsOnlyRefusal, approveOnlyRefusalFor, readOnlyRefusalFor), one text for each on every
	// route that gives it, built by register from the mounted rows, the approve stamps among them,
	// before any route's handler is.
	resultsRefusal  string
	approveRefusal  string
	readOnlyRefusal string
	// routeIndex and routeIndexV2 are the routes GET /api/v1 and GET /api/v2 list: each version's
	// own, rendered once at mount (register).
	routeIndex   []routeIndexEntry
	routeIndexV2 []routeIndexV2Entry
	openAPI      servedOpenAPI
	// capabilityRoutes are the /api/v2 rows the server mounts, which a capability check plans a
	// call's steps from (planCapabilitySteps): the row a going binding takes and each row's
	// command bindings. They are kept apart from openAPI.routes, which load drops once it has
	// rendered the document.
	capabilityRoutes []apiRoute
	// going is the action catalogue GET /api/v1/going/catalogue serves, and goingV2 the one GET
	// /api/v2/going-actions serves: the dispatch tools that write, each held to the rows of its
	// own version of the table this server mounts (going_catalogue.go).
	going   GoingCatalogue
	goingV2 GoingCatalogue
	// referenceReads holds the single reads GET /api/v2/reference-reads answers, each behind the
	// layers of its own route (referenceReadsMux, reference_reads.go), built by register from the
	// table it mounts; nil on a server a test builds without register.
	referenceReads *http.ServeMux
}
