// Command dispatch is the server: it links package api and package clock.
package main

import (
	"context"

	_ "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/clock"
)

func main() {
	_ = clock.Within(context.Background(), nil)
}
