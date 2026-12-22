package api

import (
	codes "github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func renamedHandler() error {
	return errorf(codes.DatabaseUnavailable, "x") // want `^dbunavailable: renamedHandler names apicode\.DatabaseUnavailable`
}
