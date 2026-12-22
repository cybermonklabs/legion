package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

func writeError(code apicode.Code, message string) {}

func writeDatabaseUnavailable() {
	writeError(apicode.DatabaseUnavailable, "database unavailable")
}

type apiRoute struct{}

func (route apiRoute) layerRefusalCodes() []apicode.Code {
	return []apicode.Code{apicode.InternalError, apicode.DatabaseUnavailable}
}
