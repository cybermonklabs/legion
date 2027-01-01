package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	notDeletableRefusal = apicode.Refusal{Condition: apicode.DocumentNotDeletable, Code: apicode.ArtifactNotDeletable}
)
