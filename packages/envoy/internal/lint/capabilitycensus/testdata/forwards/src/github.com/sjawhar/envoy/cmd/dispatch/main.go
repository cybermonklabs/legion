// Command dispatch stands in for the Dispatch server in the forwards module of the census's
// tests: it links package api and package served, which package api's program does not hold.
package main

import (
	_ "github.com/sjawhar/envoy/internal/dispatch/api"
	_ "github.com/sjawhar/envoy/internal/dispatch/served"
)

func main() {}
