//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-1
//envoyboundary:allow handle bus.Client.Connection dispatch://INFRA-1
package delivery

import (
	transport "github.com/sjawhar/envoy/internal/bus"
	_ "github.com/sjawhar/envoy/internal/bus/sub" // want "cannot import github.com/sjawhar/envoy/internal/bus/sub"
	"github.com/sjawhar/envoy/internal/pgtrace"
)

type client = transport.Client

func useTransport(c *client) {
	_ = c.Connection()
	pgtrace.Observe()
	_ = c.JS() // want "raw bus.Client.JS"
}

type local struct{ Conn int }

var _ = local{}.Conn
