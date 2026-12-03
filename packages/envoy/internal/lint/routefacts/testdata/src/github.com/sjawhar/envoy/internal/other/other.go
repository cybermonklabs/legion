// Package other declares route keys of its own, which a key of package api may name.
package other

import "net/http"

// Route names the /api/v2 index.
const Route = "DELETE /api/v2"

// VarRoute is a variable, whose text package sqltext's fact carries.
var VarRoute = "POST " + "/api/v2/things" // allowed: no fact of its own, sqltext's text is the key's

// MethodRoute is a variable written from net/http's method constant, which package sqltext reads
// no text of, so its own fact carries its text as a key reads it.
var MethodRoute = http.MethodPut + " /api/v2/things/{id}" // want MethodRoute:`^"PUT /api/v2/things/\{id\}"$`

// methodRoute is unexported, so no other package can name it.
var methodRoute = http.MethodGet + " /api/v2/hidden" // allowed: no fact, no other package can name it
