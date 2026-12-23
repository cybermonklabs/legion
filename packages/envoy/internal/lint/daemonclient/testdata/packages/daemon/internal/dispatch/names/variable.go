package names

import h "net/http"

// http is a client of net/http in a variable named like the package, which send.go, a file that
// imports no net/http, sends through.
var http = h.DefaultClient
