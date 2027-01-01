//go:build !testhooks

package apirefusal

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// PolicyHooks is empty: in the production build only the log hears of a violation.
type PolicyHooks struct{}

func (PolicyHooks) aroundUndeclaredLog(_ *http.Request, _ string, _ Scope, _ apicode.Code, log func()) func() {
	return log
}

func (PolicyHooks) afterUnsentBody(*http.Request, string, Scope, apicode.Code, string) {}
