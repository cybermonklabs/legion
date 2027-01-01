package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type server struct {
	*core.Server
	openAPI         ServedOpenAPI
	openAPIInternal ServedOpenAPI

	consumersOnce sync.Once
}
