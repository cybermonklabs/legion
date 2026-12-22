package api

import (
	. "github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func dottedHandler() error {
	return errorf(DatabaseUnavailable, "x") // want `^dbunavailable: dottedHandler names apicode\.DatabaseUnavailable`
}
