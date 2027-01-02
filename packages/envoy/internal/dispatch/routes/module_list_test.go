package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

func init() { routes.MountModules = app.MountAPI }
