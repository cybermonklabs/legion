package delivery

import (
	b "github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	_ "github.com/cybermonklabs/legion/packages/envoy/internal/githubrepo/githubrepotest"
)

var _ = (*b.Client).JS
