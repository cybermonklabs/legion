// Command tool is a root that holds api, specresults and the test helper horizontest.
package main

import (
	"context"

	_ "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

func main() {
	_ = horizontest.Dialed("postgres://")
	_ = specresults.Insert(context.Background(), nil, "r-1")
}
