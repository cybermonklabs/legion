package usecases

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func parentStatusRuleWriter() core.IssueWriter {
	return core.IssueWriter{Actor: core.ParentStatusRuleActor}
}
