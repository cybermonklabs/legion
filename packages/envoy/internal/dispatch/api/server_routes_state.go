package api

// serverRouteState holds route declarations and the catalogs derived from them at registration.
type serverRouteState struct {
	// The limited-token gate uses resultsRefusal for a broker's results token, actionsTokenRefusal
	// for a CI job's GitHub Actions token, and approveRefusal for an approve-only token.
	// register builds them from the mounted rows before it builds the handlers.
	resultsRefusal      string
	actionsTokenRefusal string
	approveRefusal      string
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
}
