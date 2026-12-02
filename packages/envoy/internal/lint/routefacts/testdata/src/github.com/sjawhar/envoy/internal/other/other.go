// Package other declares route keys of its own, which a key of package api may name.
package other

// Route names the /api/v2 index.
const Route = "DELETE /api/v2"

// VarRoute is a variable, whose text its fact carries.
var VarRoute = "POST " + "/api/v2/things"
