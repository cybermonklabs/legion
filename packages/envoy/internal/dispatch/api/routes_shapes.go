// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package api

import (
	"sort"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type inboxQuery struct {
	Project  string `query:"project"`
	Assignee string `query:"assignee"`
	AsOf     string `query:"as_of"`
}

type relatedChecksQuery struct {
	Project    string `query:"project"`
	SourceKind string `query:"source_kind"`
	From       string `query:"from"`
	To         string `query:"to"`
}

type issueAsksQuery struct {
	State            string `query:"state"`
	Thread           string `query:"thread" enum:"1"`
	Order            string `query:"order" enum:"activity"`
	Limit            int    `query:"limit"`
	Before           string `query:"before"`
	Author           string `query:"author"`
	Document         string `query:"document" description:"Limit to asks anchored to this document ID and to the sources of its copied asks on the same issue. Cannot be combined with a request for a page."`
	IncludeIssueOpen string `query:"include_issue_open" enum:"1" description:"With document and state=all, also return all open asks on the issue for the Needs you list."`
	// AS_OF_NOT_SERVED: a page of threads is answered at the present only (refuseThreadPageAtCut).
	AsOf string `query:"as_of"`
}

type openAsksQuery struct {
	AuthorSession string `query:"author_session"`
	Project       string `query:"project"`
	Since         string `query:"since"`
	AsOf          string `query:"as_of"`
}

func shapelessRoutes(routes []core.ApiRoute) []string {
	var shapeless []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		shape := route.Shape
		switch {
		case !route.Columns:
			if !shape.Stated() {
				shapeless = append(shapeless, name+": no shape (its declaration's Shape)")
			}
		case shape.Status == 0:
			shapeless = append(shapeless, name+": no shape (its Shape column names no success status)")
		case shape.Params != nil || shape.Request != nil || shape.Multipart || shape.OptionalRequest || shape.OpaqueRequest != "":
			shapeless = append(shapeless, name+": its Shape column declares a request; a routeRow declares it in its Query and Body columns")
		}
	}
	sort.Strings(shapeless)
	return shapeless
}
