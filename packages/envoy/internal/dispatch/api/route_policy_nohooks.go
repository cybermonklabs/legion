//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func violationReport() func(apirefusal.Violation) { return nil }
