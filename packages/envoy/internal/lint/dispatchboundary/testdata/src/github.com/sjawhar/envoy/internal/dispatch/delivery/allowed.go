//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-1
//envoyboundary:allow handle bus.Client.Connection dispatch://INFRA-1
package delivery

import (
	transport "github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/bus/sub" // want "cannot import github.com/sjawhar/envoy/internal/bus/sub"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/githubrepo"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/githubrepo/githubrepotest" // want "cannot import github.com/sjawhar/envoy/internal/githubrepo/githubrepotest"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/statetoken"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/statetoken/sub" // want "cannot import github.com/sjawhar/envoy/internal/statetoken/sub"
)

type client = transport.Client

func useTransport(c *client) {
	_ = c.Connection()
	_ = c.JS() // want "raw bus.Client.JS"
}

type local struct{ Conn int }

var _ = local{}.Conn
