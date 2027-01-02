// routes_shapes.go declares the query parameters of this package's routes.
// How a route states its shape is in core's routes_shapes.go.
package search

import wiresearch "github.com/sjawhar/envoy/dispatchwire/search"

type searchRouteQuery = wiresearch.SearchQuery

type searchResultsRouteQuery = wiresearch.HistoricalSearchQuery
