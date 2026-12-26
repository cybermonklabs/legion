//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-1
//envoyboundary:allow handle bus.Client.Connection dispatch://INFRA-1
package delivery

import (
	_ "github.com/sjawhar/envoy/fixtureenv" // want "cannot import github.com/sjawhar/envoy/fixtureenv"
	transport "github.com/sjawhar/envoy/internal/bus"
	_ "github.com/sjawhar/envoy/internal/bus/sub" // want "cannot import github.com/sjawhar/envoy/internal/bus/sub"
	_ "github.com/sjawhar/envoy/internal/githubrepo"
	_ "github.com/sjawhar/envoy/internal/githubrepo/githubrepotest" // want "cannot import github.com/sjawhar/envoy/internal/githubrepo/githubrepotest"
	_ "github.com/sjawhar/envoy/internal/statetoken"
	_ "github.com/sjawhar/envoy/internal/statetoken/sub" // want "cannot import github.com/sjawhar/envoy/internal/statetoken/sub"
	_ "github.com/sjawhar/envoy/testport"                // want "cannot import github.com/sjawhar/envoy/testport"
	_ "github.com/sjawhar/envoy/testtmp"                 // want "cannot import github.com/sjawhar/envoy/testtmp"
)

type client = transport.Client

func useTransport(c *client) {
	_ = c.Connection()
	_ = c.JS() // want "raw bus.Client.JS"
}

type local struct{ Conn int }

var _ = local{}.Conn
