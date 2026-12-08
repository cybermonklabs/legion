//go:build !linux

package pgcluster

import "os/exec"

// startServer starts the isolated postgres. A parent-death signal is Linux-only;
// elsewhere a test binary killed without cleanup can leave its server running.
// Stop that exact process with SIGINT before removing its test data directory.
func startServer(server *exec.Cmd) error {
	return server.Start()
}
