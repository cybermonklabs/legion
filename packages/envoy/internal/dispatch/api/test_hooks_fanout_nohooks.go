//go:build !testhooks

package api

import "context"

// startTestHooks does nothing: the production build has no test hooks to carry to other processes.
func (s *server) startTestHooks(context.Context) {}

// waitTestHooks does nothing: the production build starts no test hooks' listener to wait for.
func (s *server) waitTestHooks() {}
