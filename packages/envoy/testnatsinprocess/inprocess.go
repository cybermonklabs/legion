// Package testnatsinprocess is a public re-export of internal/testnats's in-process NATS server,
// and, under the odatrace tag that packages/envoy/scripts/forced-order.sh builds with, of its
// hold points (hooks.go), so a module outside github.com/sjawhar/envoy (packages/daemon's NATS
// test rig, packages/daemon/internal/testnats) runs on the server, and holds it at the points,
// Envoy's tests do: Go's internal-package rule keeps that module from importing
// internal/testnats itself. internal/testnats stays the one place the server and the hooks are
// made.
package testnatsinprocess

import (
	"testing"

	internal "github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// Server is internal/testnats.Server: a nats-server running in the test process, reached through
// a relay that keeps its URL across a Stop and a Start. Its Connz is the server's own listing of
// its open client connections, read with no HTTP request, and its Log is everything it logged.
type Server = internal.Server

// NkeyUser is internal/testnats.NkeyUser: an nkey user's public key and its permissions block.
type NkeyUser = internal.NkeyUser

// Start is internal/testnats.Start: a NATS server with JetStream, shut down when the test ends,
// with its client URL.
func Start(t testing.TB) (*Server, string) {
	t.Helper()
	return internal.Start(t)
}

// StartUnbound is internal/testnats.StartUnbound: a NATS server with JetStream that outlives t,
// shut down when its caller runs stop, for a pool of servers that a TestMain shuts down.
func StartUnbound(t testing.TB) (server *Server, stop func() error) {
	t.Helper()
	return internal.StartUnbound(t)
}

// StartNkeyUsers is internal/testnats.StartNkeyUsers: a NATS server with JetStream that admits
// users alone, each held to its permissions, shut down when the test ends, with its client URL.
func StartNkeyUsers(t testing.TB, users ...NkeyUser) (*Server, string) {
	t.Helper()
	return internal.StartNkeyUsers(t, users...)
}

// StartAnnouncing is internal/testnats.StartAnnouncing: a NATS server with JetStream whose
// clients read version as the server's own in every INFO it sends them, shut down when the test
// ends, with its client URL. The server is the linked release, for a test whose subject is only
// the version a server reports.
func StartAnnouncing(t testing.TB, version string) (*Server, string) {
	t.Helper()
	return internal.StartAnnouncing(t, version)
}

// ServerVersion is internal/testnats.ServerVersion: the version of the nats-server this test
// binary links, v2.15.1, or the release packages/envoy/scripts/forced-order.sh built the binary
// against (-server).
func ServerVersion() string { return internal.ServerVersion() }

// ServerAt is internal/testnats.ServerAt: the server of this process whose URL is uri, or nil.
func ServerAt(uri string) *Server {
	return internal.ServerAt(uri)
}
