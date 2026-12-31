package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var RelatedCrossProjectDropReasons = []string{core.CrossProjectGraceEnded, core.CrossProjectSlotWait, core.CrossProjectReadFailed, core.CrossProjectNoConnection}
