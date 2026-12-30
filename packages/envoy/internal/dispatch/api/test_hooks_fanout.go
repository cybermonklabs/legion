package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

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
