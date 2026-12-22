// Package routes is another package than api, which the rule judges alone.
package routes

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

func answer() apicode.Code { return apicode.DatabaseUnavailable }
