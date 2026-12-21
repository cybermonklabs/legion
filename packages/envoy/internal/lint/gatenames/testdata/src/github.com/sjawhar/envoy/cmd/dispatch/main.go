// Command dispatch serves api's routes behind its own check.
package main

import "github.com/sjawhar/envoy/internal/dispatch/api"

func refuseContentSniffing() bool { return api.Serve() }

func main() {
	_ = refuseContentSniffing()
}
