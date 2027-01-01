//go:build !testhooks

package api

import (
	"context"
)

func (s *server) startTestHooks(context.Context) {}

func (s *server) testHookKinds() []countedWork { return nil }
