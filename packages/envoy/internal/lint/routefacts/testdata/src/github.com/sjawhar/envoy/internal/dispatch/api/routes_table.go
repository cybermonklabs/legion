// Package api holds tables, some of them keyed by an /api/v2 route.
package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/other"
)

// asksRoute is a constant written from net/http's method constant.
const asksRoute = http.MethodGet + " /api/v2/asks"

// meRoute is a variable of the package written the same way.
var meRoute = http.MethodGet + " /api/v2/me/marks"

// The control of the deleted test: a table keyed by three /api/v2 routes, each spelled another
// way, beside an /api/v1 route.
var classes = map[string]int{
	"GET /api/v2/me": 1, // want `^routefacts: a key of a table outside the route files names the /api/v2 route "GET /api/v2/me": move the fact into a field of its route's row, in its row file$`
	asksRoute:        2, // want `^routefacts: a key of a table outside the route files names the /api/v2 route "GET /api/v2/asks"`
	http.MethodPatch + " /api/v2/issues/{key}": 3, // want `^routefacts: a key of a table outside the route files names the /api/v2 route "PATCH /api/v2/issues/\{key\}"`
	"GET /api/v1/asks":                         4, // allowed: an /api/v1 route
}

// More spellings: a variable of the package, a constant and two variables of another package of
// the module, one written from net/http's method constant, and the routes no /api/v2 key names.
var spellings = map[string]bool{
	meRoute:                           true, // want `^routefacts: a key of a table outside the route files names the /api/v2 route "GET /api/v2/me/marks"`
	other.Route:                       true, // want `^routefacts: a key of a table outside the route files names the /api/v2 route "DELETE /api/v2"`
	other.VarRoute:                    true, // want `^routefacts: a key of a table outside the route files names the /api/v2 route "POST /api/v2/things"`
	other.MethodRoute:                 true, // want `^routefacts: a key of a table outside the route files names the /api/v2 route "PUT /api/v2/things/\{id\}"`
	"GET /api/v2x":                    true, // allowed: no /api/v2 path
	"OPTIONS /api/v2/me":              true, // allowed: no method a route of the table takes
	fmt.Sprint("GET") + " /api/v2/me": true, // allowed: a key built at run time reads as the literals within it, after a space
}

func getRouteIndex() {}

// The plant: a table after getRouteIndex keyed by an /api/v2 route.
var _ = map[string]int{"GET /api/v2/me": 1} // want `^routefacts: a key of a table outside the route files names the /api/v2 route "GET /api/v2/me"`

type row struct {
	Pattern string
}

// A field's key is no route, whatever the value it is given.
var _ = row{Pattern: "GET /api/v2/me"} // allowed: a struct field's name, not a key read by its value
