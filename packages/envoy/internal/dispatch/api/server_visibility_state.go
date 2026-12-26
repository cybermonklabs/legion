package api

import (
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

type serverVisibilityState struct {
	revisions     *access.ServedRevisions
	closingGauges atomic.Pointer[closingGaugesRead]
}
