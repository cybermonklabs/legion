//go:build odatrace

package testnatsinprocess

import (
	"testing"

	internal "github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type (
	Point = internal.Point
	Event = internal.Event
	Match = internal.Match
	Hooks = internal.Hooks
	Hold  = internal.Hold
)

const (
	WritePreIO     = internal.WritePreIO
	WritePreRename = internal.WritePreRename
	StoreCreate    = internal.StoreCreate
	APIWorker      = internal.APIWorker
	ClientPublish  = internal.ClientPublish
	ServerShutdown = internal.ServerShutdown
	ServerDown     = internal.ServerDown
)

func Hook(t testing.TB) *Hooks {
	t.Helper()
	return internal.Hook(t)
}

func OnServer(s *Server) Match { return internal.OnServer(s) }

func Consumer(name string) Match { return internal.Consumer(name) }

func Stream(name string) Match { return internal.Stream(name) }

func Subject(subject string) Match { return internal.Subject(subject) }

func InAccount(name string) Match { return internal.InAccount(name) }

func ClientNamed(name string) Match { return internal.ClientNamed(name) }

func After(mark int) Match { return internal.After(mark) }

func Where(what string, ok func(Event) bool) Match { return internal.Where(what, ok) }
