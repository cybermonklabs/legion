//go:build testhooks

package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

func (s *server) startTestHooks(lifetime context.Context) {
	if s.Deps.TestHooks.Enabled && s.Deps.Store != nil {
		s.Hooks.Fanout = startTestHookFanout(s, lifetime)
	}
}

func (s *server) waitTestHooks() {
	if s.Hooks.Fanout != nil {
		s.Hooks.Fanout.Wait()
	}
}

func startTestHookFanout(s *server, lifetime context.Context) *core.TestHookFanout {
	fanout := &core.TestHookFanout{
		Server:   s.Server,
		Lifetime: lifetime,
		Partial:  map[string]*core.TestHookParts{},
		Waiting:  map[string]*core.TestHookWait{},
	}
	listener := &pglisten.Listener{
		Owner:    "dispatch",
		Dial:     fanout.Dial,
		Channels: []string{core.TestHooksChannel, core.TestHookAcksChannel, processes.DeregisteredChannel},
		OnNotify: fanout.OnNotify,
	}
	fanout.Running.Add(1)
	go func() { defer fanout.Running.Done(); listener.Run(lifetime) }()
	return fanout
}
