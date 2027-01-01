package usecases

import (
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func AsOfCallerRows(name string) bool {
	return name == apiaccess.AsOfCallerRow || name == requestkit.AsOfCallerV2Row
}

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
