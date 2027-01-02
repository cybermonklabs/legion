//go:build testhooks

package app

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// MountForTest is MountAPI, answering the server it mounted.
func MountForTest(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	if target := os.Getenv("TEST_TARGET"); target != "//packages/envoy/internal/dispatch/api/tests/sight:session_answers_writers_test" &&
		target != "//packages/envoy/internal/dispatch/api/tests/sight:session_answers_attempts_test" {
		return Build(modules, deps).MountForTest(mux, lifetime)
	}
	mountStarted := time.Now()
	started := mountStarted
	composition := Build(modules, deps)
	built := time.Since(started)
	started = time.Now()
	var served *api.ServerForTest
	var registered time.Duration
	composition.mount(mux, lifetime, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		started := time.Now()
		served = api.RegisterForTest(mux, lifetime, deps)
		registered = time.Since(started)
		return api.ServerBackgroundForTest(served)
	})
	mountEnded := time.Now()
	mounted := mountEnded.Sub(started)
	fmt.Fprintf(os.Stderr, "answer-mount-stages database=%s build_ns=%d register_ns=%d mount_ns=%d\n",
		deps.Store.Pool.Config().ConnConfig.Database, built.Nanoseconds(), registered.Nanoseconds(), mounted.Nanoseconds())
	fmt.Fprintf(os.Stderr, "answer-mount-window database=%s start_unix_ns=%d elapsed_ns=%d\n",
		deps.Store.Pool.Config().ConnConfig.Database, mountStarted.UnixNano(), mountEnded.Sub(mountStarted).Nanoseconds())
	return served
}

// MountForTest is Mount, answering the registered server, whose own state a test rig reads.
func (c Composition) MountForTest(mux api.RouteMux, lifetime context.Context) *api.ServerForTest {
	var served *api.ServerForTest
	c.mount(mux, lifetime, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		served = api.RegisterForTest(mux, lifetime, deps)
		return api.ServerBackgroundForTest(served)
	})
	return served
}
