package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

type server struct {
	*core.Server
	openAPI         ServedOpenAPI
	openAPIInternal ServedOpenAPI
}
