//go:build !testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writeAttemptTraces struct{}

func (*server) mountConflictHook(core.Deps) {}

func (*server) traceWriteAttempts(*http.Request) writeAttemptTraces { return writeAttemptTraces{} }

func (writeAttemptTraces) Start(int, *store.Attempt) {}

func (writeAttemptTraces) End(int, *store.Attempt) (struck bool) { return false }

func (writeAttemptTraces) Recovered(*store.Attempt) {}
