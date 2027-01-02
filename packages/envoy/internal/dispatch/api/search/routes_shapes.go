// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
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
	Count         string   `query:"count" enum:"capped,none"`
	Limit         int      `query:"limit"`
	Offset        int      `query:"offset"`
	Kind          []string `query:"kind" enum:"issue,document,comment,ask,message"`
	AsOf          string   `query:"as_of"`
}
