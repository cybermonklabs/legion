//go:build unix

// Command hubprocess serves the hub of a testnats.HubProcess, which says why it is a build of its
// own: one nats-server in a process of its own, on the address, the configuration and the store
// that the directory TESTNATS_HUB_PROCESS_DIR holds (testnats.ServeHub). A test starts it through
// testnats.StartCalloutHubProcess.
//
// It is a test fixture, not a product. It lives under internal/testnats so nothing outside this
// module can import it.
package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/testnats"
)

func main() {
	if err := testnats.ServeHub(); err != nil {
		fmt.Fprintln(os.Stderr, "hubprocess:", err)
		os.Exit(1)
	}
}
