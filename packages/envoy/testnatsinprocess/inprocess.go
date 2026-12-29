package testnatsinprocess

import (
	"testing"

	internal "github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type Server = internal.Server

type NkeyUser = internal.NkeyUser

func Start(t testing.TB) (*Server, string) {
	t.Helper()
	return internal.Start(t)
}

func StartUnbound(t testing.TB) (server *Server, stop func() error) {
	t.Helper()
	return internal.StartUnbound(t)
}

func StartNkeyUsers(t testing.TB, users ...NkeyUser) (*Server, string) {
	t.Helper()
	return internal.StartNkeyUsers(t, users...)
}

func StartAnnouncing(t testing.TB, version string) (*Server, string) {
	t.Helper()
	return internal.StartAnnouncing(t, version)
}

func ServerVersion() string { return internal.ServerVersion() }

func ServerAt(uri string) *Server {
	return internal.ServerAt(uri)
}
