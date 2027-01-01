//go:build testhooks

package api

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

func (s *server) startTestHooks(lifetime context.Context) {
	if s.Deps.TestHooks.Enabled && s.Deps.Store != nil {
		s.Hooks.Fanout = startTestHookFanout(s, lifetime)
	}
}

func (s *server) testHookKinds() []countedWork {
	if s.Hooks.Fanout == nil {
		return nil
	}
	return []countedWork{{kind: "test_hooks", work: &s.Hooks.Fanout.Running}}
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
	fanout.Running.Go(func() { listener.Run(lifetime) })
	return fanout
}
