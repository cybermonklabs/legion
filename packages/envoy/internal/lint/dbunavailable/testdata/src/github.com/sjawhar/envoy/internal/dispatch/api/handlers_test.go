package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

func probeHandler() error { return errorf(apicode.DatabaseUnavailable, "x") }
