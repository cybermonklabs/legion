package main // want `eventtypes: eventtypes.Writers names planted.gone, set in internal/dispatch/api/api.go from internal/dispatch/api/api.go, which the rule no longer finds`

import (
	_ "github.com/sjawhar/envoy/internal/contracts"
	_ "github.com/sjawhar/envoy/internal/dispatch/api"
)

func main() {}
