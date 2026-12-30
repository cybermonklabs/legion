//go:build testhooks

package rest_test

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func relayUntilStopped(t *testing.T, deps core.Deps) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.System, Broker: deps.Events, Listen: deps.System.Pool.Listener,
			Intents: testserver.RelayOf(deps),
		}).Run(ctx)
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			testwait.Receive(t, "the relay-only outbox beside the test to stop once cancelled", stopped)
		})
	}
	testcleanup.Add(t, stop)
	return stop
}
