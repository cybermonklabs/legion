//go:build testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const tourNewerContentVersion = "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
