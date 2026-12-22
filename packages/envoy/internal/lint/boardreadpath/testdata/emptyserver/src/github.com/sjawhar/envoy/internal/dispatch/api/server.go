// Package api declares a server with no field, so the rule reads nothing the process keeps
// between requests.
package api

type server struct{} // want `^boardreadpath: package api declares no type server struct with a field, so the rule reads nothing the process keeps between requests$`
