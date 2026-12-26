package delivery

import (
	_ "github.com/sjawhar/envoy/fixtureenv"
	b "github.com/sjawhar/envoy/internal/bus"
	_ "github.com/sjawhar/envoy/internal/githubrepo/githubrepotest"
	_ "github.com/sjawhar/envoy/testport"
	_ "github.com/sjawhar/envoy/testtmp"
)

var _ = (*b.Client).JS
