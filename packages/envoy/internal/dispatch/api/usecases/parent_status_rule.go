package usecases

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func parentStatusRuleWriter() core.IssueWriter {
	return core.IssueWriter{Actor: core.ParentStatusRuleActor}
}
