// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package search

type searchRouteQuery struct {
	Q       string `query:"q"`
	Project string `query:"project"`
	Limit   int    `query:"limit"`
	Offset  int    `query:"offset"`
}

type searchResultsRouteQuery struct {
	Q             string   `query:"q"`
	Project       string   `query:"project"`
	NumberProject string   `query:"number_project"`
	Status        string   `query:"status"`
	Author        string   `query:"author"`
	UpdatedSince  string   `query:"updated_since"`
	KeywordsOnly  bool     `query:"keywords_only"`
	Limit         int      `query:"limit"`
	Offset        int      `query:"offset"`
	Kind          []string `query:"kind" enum:"issue,document,comment,ask,message"`
	AsOf          string   `query:"as_of"`
}
