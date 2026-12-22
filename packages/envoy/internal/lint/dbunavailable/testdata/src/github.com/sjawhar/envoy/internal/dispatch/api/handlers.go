package api

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var errDatabaseUnavailable = errors.New("database unavailable")

func errorf(code apicode.Code, message string) error { return errors.New(code.Name() + message) }

func handler() error {
	return errorf(apicode.DatabaseUnavailable, "x") // want `^dbunavailable: handler names apicode\.DatabaseUnavailable, which only writeDatabaseUnavailable and apiRoute\.layerRefusalCodes name: return errDatabaseUnavailable from a store helper, and leave the answer to the layer \(answerStoreMissing\)$`
}

func writesItsName() string {
	return apicode.DatabaseUnavailable.Name() // want `^dbunavailable: writesItsName names apicode\.DatabaseUnavailable`
}

var layerCode = apicode.DatabaseUnavailable // want `^dbunavailable: a declaration outside any function names apicode\.DatabaseUnavailable`

type otherRoute struct{}

func (route otherRoute) layerRefusalCodes() []apicode.Code {
	return []apicode.Code{apicode.DatabaseUnavailable} // want `^dbunavailable: otherRoute\.layerRefusalCodes names apicode\.DatabaseUnavailable`
}

func storeHelper() error { return errDatabaseUnavailable }

func internalError() error { return errorf(apicode.InternalError, "x") }

func shadows() int {
	DatabaseUnavailable := 1
	return DatabaseUnavailable
}
