//go:build !testhooks

package scratchhandlers

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

func hookForms(routing.Hooks) []Form { return nil }
