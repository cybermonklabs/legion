package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

func writeError(code apicode.Code, message string) {}

func writeDatabaseUnavailable(retry bool) { // want `^dbunavailable: writeDatabaseUnavailable names apicode\.DatabaseUnavailable 2 times, want once$`
	if retry {
		writeError(apicode.DatabaseUnavailable, "database unavailable, retry")
		return
	}
	writeError(apicode.DatabaseUnavailable, "database unavailable")
}

type apiRoute struct{}

func (route apiRoute) layerRefusalCodes() []apicode.Code { // want `^dbunavailable: apiRoute\.layerRefusalCodes names apicode\.DatabaseUnavailable 0 times, want once$`
	return nil
}
