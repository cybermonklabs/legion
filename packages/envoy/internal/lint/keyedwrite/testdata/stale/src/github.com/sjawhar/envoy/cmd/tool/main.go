// Command tool is a root that holds api and the test helper horizontest.
package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
)

func main() {
	api.Deliver(nil)
	_ = horizontest.Dialed("postgres://")
}
