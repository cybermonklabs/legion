package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func unstorableText(field, value string) *apicode.Refused {
	return core.UnstorableText("file", field, value)
}
