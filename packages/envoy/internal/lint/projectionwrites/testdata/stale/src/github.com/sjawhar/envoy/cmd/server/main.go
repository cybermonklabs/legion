// Command server is a root that holds api.
package main

import "github.com/sjawhar/envoy/internal/dispatch/api"

func main() { api.Serve() } // allowed: a root whose stale entries are in another package's files
