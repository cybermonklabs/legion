//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"net/http"
)

func (*server) mountConflictHook(core.Deps) {}

func (*server) traceWriteAttempts(*http.Request) *core.WriteAttemptTraces { return nil }
