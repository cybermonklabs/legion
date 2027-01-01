//go:build !testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (*server) mountConflictHook(core.Deps) {}

func (*server) traceWriteAttempts(*http.Request) *core.WriteAttemptTraces { return nil }
